import argparse
import csv
import os
import re
import subprocess
import sys
from pathlib import Path


BEST_RE = re.compile(r"Best val NDCG@\d+:\s*([0-9.]+)")
TEST_RE = re.compile(r"Test NDCG@\d+:\s*([0-9.]+)")


def run_one(temp: float, args, output_dir: Path) -> dict:
    env = os.environ.copy()
    env["ULTRAGCN_CL_TEMP"] = str(temp)
    env["PYTHONUNBUFFERED"] = "1"

    cmd = [sys.executable, "-u", "run_pipeline.py", "--skip-export", "--device", args.device]
    if args.patience is not None:
        cmd.extend(["--patience", str(args.patience)])

    print(f"\n=== CL_TEMP={temp} ===", flush=True)
    log_path = output_dir / f"cl_temp_{str(temp).replace('.', '_')}.log"
    stdout_chunks = []
    stderr_chunks = []

    with log_path.open("w") as log_file:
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
    test_match = TEST_RE.search(stdout_text)

    return {
        "cl_temp": temp,
        "returncode": proc.returncode,
        "best_val_ndcg": float(best_match.group(1)) if best_match else None,
        "test_ndcg": float(test_match.group(1)) if test_match else None,
        "log_path": str(log_path),
    }


def main():
    parser = argparse.ArgumentParser(description="Sweep XSimGCL CL_TEMP values.")
    parser.add_argument(
        "--values",
        nargs="+",
        type=float,
        default=[0.05, 0.1, 0.15, 0.2],
        help="CL_TEMP values to test",
    )
    parser.add_argument(
        "--device",
        choices=["auto", "cpu", "cuda", "rocm"],
        default="auto",
        help="Device passed through to run_pipeline.py",
    )
    parser.add_argument(
        "--patience",
        type=int,
        default=None,
        help="Optional early-stopping patience override",
    )
    args = parser.parse_args()

    repo_dir = Path(__file__).resolve().parent
    sweep_dir = repo_dir / "output" / "sweeps"
    sweep_dir.mkdir(parents=True, exist_ok=True)

    results = []
    for temp in args.values:
        result = run_one(temp, args, sweep_dir)
        results.append(result)

        if result["returncode"] != 0:
            print(
                f"CL_TEMP={temp} failed with code {result['returncode']}. "
                f"See {result['log_path']}",
                file=sys.stderr,
                flush=True,
            )
        else:
            print(
                f"best_val_ndcg={result['best_val_ndcg']} "
                f"test_ndcg={result['test_ndcg']}",
                flush=True,
            )

    csv_path = sweep_dir / "cl_temp_results.csv"
    with csv_path.open("w", newline="") as f:
        writer = csv.DictWriter(
            f,
            fieldnames=["cl_temp", "returncode", "best_val_ndcg", "test_ndcg", "log_path"],
        )
        writer.writeheader()
        writer.writerows(results)

    successful = [r for r in results if r["returncode"] == 0 and r["best_val_ndcg"] is not None]
    if successful:
        best = max(successful, key=lambda r: r["best_val_ndcg"])
        print(
            f"\nBest CL_TEMP by val NDCG: {best['cl_temp']} "
            f"(val={best['best_val_ndcg']}, test={best['test_ndcg']})"
        )

    print(f"Results written to {csv_path}")


if __name__ == "__main__":
    main()
