"""
Hyperparameter sweep for UltraGCN on the anigraph dataset.

Dataset characteristics: dense (0.5%), 930K users, 21K items, 98M interactions.

Stage 1 findings (27 trials):
  - Lambda 5.0, neg_weight 100, 64 negatives won (NDCG@20=0.1950)
  - All three best params were at grid boundaries
  - Trends point toward paper's regime: many negatives, low weight

Stage 2 — explore paper-regime hyperparameters:
  High negative counts (256-800) with low negative weight (1.5-15),
  higher lambda (5-20). Batch size auto-scales to fit VRAM.

Usage:
    python sweep_ultragcn.py --device rocm
    python sweep_ultragcn.py --device rocm --stage 2
    python sweep_ultragcn.py --device rocm --trials 0,3,5  # run specific trials
"""

import argparse
import csv
import itertools
import os
import re
import subprocess
import sys
from pathlib import Path

BEST_RE = re.compile(r"Best NDCG@\d+:\s*([0-9.]+)")
EPOCH_RE = re.compile(r"NDCG@\d+:\s*([0-9.]+)")

# VRAM budget for auto-scaling batch size (bytes).
# neg_items tensor dominates: batch_size * num_neg * embed_dim * 4 bytes
# plus overhead for embeddings, gradients, etc.  Target ~4 GB for neg tensor.
_MAX_BATCH_SIZE = 2048  # Paper uses 512-1024; cap at 2048 to keep gradients strong


def _auto_batch_size(num_negatives: int, embed_dim: int = 128) -> int:
    """Pick batch size respecting VRAM and paper-regime cap.

    The paper uses small batches (512-1024) with many negatives (500-1500).
    Large batches dilute gradients and stall learning.
    """
    # VRAM constraint: ~2 GB budget for neg tensor (forward + backward + overhead)
    neg_tensor_budget = 2 * 1024**3
    per_sample = num_negatives * embed_dim * 4
    vram_bs = int(neg_tensor_budget / per_sample)
    # Round down to nearest power of 2
    bs = 1
    while bs * 2 <= vram_bs:
        bs *= 2
    return max(min(bs, _MAX_BATCH_SIZE), 512)  # clamp to [512, 2048]


# ── Stage 1: original coarse search (kept for reference/reruns) ───────
STAGE1_GRID = {
    "ULTRAGCN_NEGATIVE_WEIGHT": [100.0, 300.0, 800.0],
    "NUM_NEGATIVES": [4, 16, 64],
    "ULTRAGCN_LAMBDA": [0.1, 1.0, 5.0],
}

STAGE1_FIXED = {
    "LEARNING_RATE": "1e-3",
    "EMBEDDING_DIM": "128",
}

# ── Stage 2: paper-regime exploration (corrected beta/omega/init/reg) ─
# Paper configs: Amazon neg=500/wt=500, Yelp neg=800/wt=300, Gowalla neg=1500/wt=300.
# All use batch 512-1024. Our auto-scaler now caps at 2048 to match.
STAGE2_GRID = {
    "NUM_NEGATIVES": [500, 800, 1500],
    "ULTRAGCN_LAMBDA": [5e-4, 1.0, 2.75],
    "ULTRAGCN_NEGATIVE_WEIGHT": [200, 300, 500],
}

STAGE2_FIXED = {
    "LEARNING_RATE": "1e-3",
    "EMBEDDING_DIM": "256",
}


def _build_grid_trials(grid: dict, fixed: dict):
    """Cartesian product of a grid with fixed overrides."""
    keys = sorted(grid.keys())
    trials = []
    for combo in itertools.product(*(grid[k] for k in keys)):
        trial = dict(zip(keys, combo))
        trial.update(fixed)
        trials.append(trial)
    return trials


def run_trial(trial_id: int, params: dict, args, sweep_dir: Path) -> dict:
    """Run a single training trial with the given hyperparameters."""
    env = os.environ.copy()
    # Pass hyperparameters via environment variables
    for key, val in params.items():
        env[key] = str(val)
    env["PYTHONUNBUFFERED"] = "1"

    # Auto-scale batch size based on num negatives
    num_neg = int(params.get("NUM_NEGATIVES", 64))
    embed_dim = int(params.get("EMBEDDING_DIM", 128))
    batch_size = _auto_batch_size(num_neg, embed_dim)
    env["BATCH_SIZE"] = str(batch_size)

    cmd = [
        sys.executable, "-u", "run_pipeline.py",
        "--skip-export",
        "--device", args.device,
        "--patience", str(args.patience),
    ]

    param_str = " ".join(f"{k}={v}" for k, v in sorted(params.items()))
    print(f"\n{'='*60}")
    print(f"Trial {trial_id}: {param_str}")
    print(f"  batch_size={batch_size} (auto-scaled for {num_neg} negatives)")
    print(f"{'='*60}", flush=True)

    log_path = sweep_dir / f"trial_{trial_id:03d}.log"
    stdout_chunks = []

    with log_path.open("w") as log_file:
        log_file.write(f"# {param_str}\n")
        log_file.write(f"# batch_size={batch_size}\n")
        proc = subprocess.Popen(
            cmd,
            cwd=Path(__file__).resolve().parent,
            env=env,
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            text=True,
            bufsize=1,
        )
        assert proc.stdout is not None
        for line in proc.stdout:
            stdout_chunks.append(line)
            print(line, end="", flush=True)
            log_file.write(line)
            log_file.flush()
        proc.wait()

    stdout_text = "".join(stdout_chunks)
    best_match = BEST_RE.search(stdout_text)

    # Also grab the last epoch NDCG as a sanity check
    all_ndcgs = EPOCH_RE.findall(stdout_text)
    last_ndcg = float(all_ndcgs[-1]) if all_ndcgs else None

    result = {
        "trial": trial_id,
        "returncode": proc.returncode,
        "best_ndcg": float(best_match.group(1)) if best_match else last_ndcg,
        "batch_size": batch_size,
        "log_path": str(log_path),
    }
    result.update(params)
    return result


def main():
    parser = argparse.ArgumentParser(description="UltraGCN hyperparameter sweep")
    parser.add_argument("--device", choices=["auto", "cpu", "cuda", "rocm"], default="auto")
    parser.add_argument("--patience", type=int, default=8,
                        help="Early stopping patience per trial (default: 8)")
    parser.add_argument("--stage", type=int, choices=[1, 2], default=2,
                        help="Sweep stage: 1=original coarse grid, 2=paper-regime (default: 2)")
    parser.add_argument("--trials", type=str, default=None,
                        help="Comma-separated trial indices to run (e.g. '0,3,5')")
    args = parser.parse_args()

    sweep_dir = Path(__file__).resolve().parent / "output" / "sweeps" / f"stage{args.stage}"
    sweep_dir.mkdir(parents=True, exist_ok=True)

    if args.stage == 1:
        all_trials = _build_grid_trials(STAGE1_GRID, STAGE1_FIXED)
    else:
        all_trials = _build_grid_trials(STAGE2_GRID, STAGE2_FIXED)

    # Filter to specific trials if requested
    if args.trials:
        indices = [int(x) for x in args.trials.split(",")]
        selected = [(i, all_trials[i]) for i in indices if i < len(all_trials)]
    else:
        selected = list(enumerate(all_trials))

    print(f"\nSweep stage {args.stage}: {len(selected)}/{len(all_trials)} trials")
    print(f"Patience: {args.patience}")
    for i, params in selected:
        num_neg = int(params.get("NUM_NEGATIVES", 64))
        bs = _auto_batch_size(num_neg, int(params.get("EMBEDDING_DIM", 128)))
        print(f"  [{i}] {params}  (batch_size={bs})")

    results = []
    csv_path = sweep_dir / "results.csv"
    fieldnames = None

    for trial_id, params in selected:
        result = run_trial(trial_id, params, args, sweep_dir)
        results.append(result)

        # Write CSV incrementally so partial results survive crashes
        if fieldnames is None:
            fieldnames = list(result.keys())
        with csv_path.open("w", newline="") as f:
            writer = csv.DictWriter(f, fieldnames=fieldnames)
            writer.writeheader()
            writer.writerows(results)

        if result["returncode"] != 0:
            print(f"\nTrial {trial_id} FAILED (code {result['returncode']})", file=sys.stderr)
        else:
            print(f"\nTrial {trial_id} -> best_ndcg={result['best_ndcg']}")

        # Running leaderboard
        successful = [r for r in results if r["returncode"] == 0 and r.get("best_ndcg")]
        if successful:
            best = max(successful, key=lambda r: float(r["best_ndcg"]))
            print(f"  Best so far: Trial {best['trial']} -> NDCG={best['best_ndcg']}")

    if results:
        successful = [r for r in results if r["returncode"] == 0 and r.get("best_ndcg")]
        if successful:
            best = max(successful, key=lambda r: float(r["best_ndcg"]))
            print(f"\n{'='*60}")
            print(f"BEST: Trial {best['trial']} -> NDCG={best['best_ndcg']}")
            print(f"  Params: { {k: v for k, v in best.items() if k not in ('trial','returncode','best_ndcg','batch_size','log_path')} }")
            print(f"{'='*60}")

        print(f"Results: {csv_path}")


if __name__ == "__main__":
    main()
