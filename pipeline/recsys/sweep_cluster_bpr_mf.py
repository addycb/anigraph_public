import argparse
import csv
import itertools
import os
import re
import subprocess
import sys
from pathlib import Path


EPOCH_NDCG_RE = re.compile(r"NDCG@20=([0-9.]+)")
RESTORED_RE = re.compile(r"Restored best model from epoch (\d+) \(NDCG@20=([0-9.]+)\)")

DEFAULT_GRID = {
    "lr": [2e-5, 5e-5],
    "num_negatives": [4, 16],
    "gamma": [3e-4, 1e-3],
    "lam": [0.0, 0.5],
    "batch_size": [16634],
}


def _build_trials(grid: dict) -> list[dict]:
    keys = ["lr", "num_negatives", "gamma", "lam", "batch_size"]
    trials = []
    for combo in itertools.product(*(grid[key] for key in keys)):
        trials.append(dict(zip(keys, combo)))
    return trials


def _parse_float_list(raw: str, cast):
    return [cast(part) for part in raw.split(",") if part]


def _run_trial(trial_id: int, params: dict, args, sweep_dir: Path) -> dict:
    cmd = [
        sys.executable,
        "-u",
        "cluster_bpr_mf.py",
        "--device",
        args.device,
        "--epochs",
        str(args.epochs),
        "--patience",
        str(args.patience),
        "--lr",
        str(params["lr"]),
        "--num-negatives",
        str(params["num_negatives"]),
        "--gamma",
        str(params["gamma"]),
        "--lam",
        str(params["lam"]),
        "--batch-size",
        str(params["batch_size"]),
    ]
    if args.profile:
        cmd.append("--profile")

    print(f"\n{'=' * 60}")
    print(
        f"Trial {trial_id}: "
        f"lr={params['lr']} num_negatives={params['num_negatives']} "
        f"gamma={params['gamma']} lam={params['lam']} "
        f"batch_size={params['batch_size']}"
    )
    print(f"{'=' * 60}", flush=True)

    log_path = sweep_dir / f"trial_{trial_id:03d}.log"
    stdout_chunks = []

    with log_path.open("w") as log_file:
        proc = subprocess.Popen(
            cmd,
            cwd=Path(__file__).resolve().parent,
            env={**os.environ, "PYTHONUNBUFFERED": "1"},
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
    restored_match = RESTORED_RE.search(stdout_text)
    epoch_matches = [float(v) for v in EPOCH_NDCG_RE.findall(stdout_text)]
    best_ndcg = float(restored_match.group(2)) if restored_match else (max(epoch_matches) if epoch_matches else None)
    best_epoch = int(restored_match.group(1)) if restored_match else None
    last_ndcg = epoch_matches[-1] if epoch_matches else None

    return {
        "trial": trial_id,
        "returncode": proc.returncode,
        "best_ndcg": best_ndcg,
        "best_epoch": best_epoch,
        "last_ndcg": last_ndcg,
        "log_path": str(log_path),
        **params,
    }


def main():
    parser = argparse.ArgumentParser(
        description="Sweep cluster_bpr_mf.py hyperparameters around the stable regime."
    )
    parser.add_argument("--device", choices=["auto", "cpu", "cuda", "rocm"], default="auto")
    parser.add_argument("--epochs", type=int, default=6,
                        help="Max epochs per trial (default: 6)")
    parser.add_argument("--patience", type=int, default=1,
                        help="Early stopping patience per trial (default: 1)")
    parser.add_argument("--trials", type=str, default=None,
                        help="Comma-separated trial indices to run (e.g. '0,3,5')")
    parser.add_argument("--profile", action="store_true",
                        help="Pass --profile through to cluster_bpr_mf.py")
    parser.add_argument("--lr-values", type=str, default="2e-5,5e-5",
                        help="Comma-separated learning rates")
    parser.add_argument("--num-negatives-values", type=str, default="4,16",
                        help="Comma-separated negative counts")
    parser.add_argument("--gamma-values", type=str, default="3e-4,1e-3",
                        help="Comma-separated gamma values")
    parser.add_argument("--lam-values", type=str, default="0.0,0.5",
                        help="Comma-separated lambda values")
    parser.add_argument("--batch-size-values", type=str, default="16634",
                        help="Comma-separated batch sizes")
    args = parser.parse_args()

    grid = {
        "lr": _parse_float_list(args.lr_values, float),
        "num_negatives": _parse_float_list(args.num_negatives_values, int),
        "gamma": _parse_float_list(args.gamma_values, float),
        "lam": _parse_float_list(args.lam_values, float),
        "batch_size": _parse_float_list(args.batch_size_values, int),
    }
    all_trials = _build_trials(grid)

    if args.trials:
        indices = [int(x) for x in args.trials.split(",")]
        selected = [(i, all_trials[i]) for i in indices if i < len(all_trials)]
    else:
        selected = list(enumerate(all_trials))

    sweep_dir = Path(__file__).resolve().parent / "output" / "sweeps" / "cluster_bpr_mf"
    sweep_dir.mkdir(parents=True, exist_ok=True)

    print(f"Sweep: {len(selected)}/{len(all_trials)} trials")
    print(f"epochs={args.epochs} patience={args.patience} device={args.device}")
    for trial_id, params in selected:
        print(f"  [{trial_id}] {params}")

    results = []
    csv_path = sweep_dir / "results.csv"

    for trial_id, params in selected:
        result = _run_trial(trial_id, params, args, sweep_dir)
        results.append(result)

        with csv_path.open("w", newline="") as f:
            writer = csv.DictWriter(
                f,
                fieldnames=[
                    "trial", "returncode", "best_ndcg", "best_epoch", "last_ndcg",
                    "lr", "num_negatives", "gamma", "lam", "batch_size", "log_path",
                ],
            )
            writer.writeheader()
            writer.writerows(results)

        if result["returncode"] != 0:
            print(
                f"Trial {trial_id} failed with code {result['returncode']}. "
                f"See {result['log_path']}",
                file=sys.stderr,
                flush=True,
            )
        else:
            print(
                f"Trial {trial_id} -> best_ndcg={result['best_ndcg']} "
                f"best_epoch={result['best_epoch']}",
                flush=True,
            )

        successful = [r for r in results if r["returncode"] == 0 and r["best_ndcg"] is not None]
        if successful:
            best = max(successful, key=lambda r: r["best_ndcg"])
            print(
                f"  Best so far: Trial {best['trial']} -> "
                f"NDCG={best['best_ndcg']} params="
                f"lr={best['lr']} num_negatives={best['num_negatives']} "
                f"gamma={best['gamma']} lam={best['lam']} batch_size={best['batch_size']}",
                flush=True,
            )

    successful = [r for r in results if r["returncode"] == 0 and r["best_ndcg"] is not None]
    if successful:
        best = max(successful, key=lambda r: r["best_ndcg"])
        print(f"\n{'=' * 60}")
        print(
            f"BEST: Trial {best['trial']} -> NDCG={best['best_ndcg']} "
            f"at epoch {best['best_epoch']}"
        )
        print(
            f"Params: lr={best['lr']} num_negatives={best['num_negatives']} "
            f"gamma={best['gamma']} lam={best['lam']} batch_size={best['batch_size']}"
        )
        print(f"Results: {csv_path}")
        print(f"{'=' * 60}")


if __name__ == "__main__":
    main()
