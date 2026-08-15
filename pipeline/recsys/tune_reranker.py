"""Optuna hparam search for the 17-feature reranker with honest 3-way split.

Splits the existing val file by qid (user) into val_half / test_half 50/50
using --split-seed. Optuna picks hparams against val_half NDCG@20. After the
study, reports NDCG@20 on test_half for:
  - production defaults (baseline), and
  - Optuna's best params,
so you can see the real lift on data Optuna never touched.

Inputs default to output_reviewnlp_10k/ (the currently-promoted dataset).
Doesn't overwrite any production model.

Usage:
  python tune_reranker.py --n-trials 50
  python tune_reranker.py --n-trials 50 --output-dir output_tune_v2
"""

from __future__ import annotations

import argparse
import json
import os
import random
import re
import time

import optuna
import xgboost as xgb


BASELINE_PARAMS = {
    "max_depth": 6,
    "eta": 0.05,
    "subsample": 0.8,
    "colsample_bytree": 0.8,
    "min_child_weight": 1.0,
    "lambda": 1.0,
}


def split_svm_by_qid(src: str, out_a: str, out_b: str, seed: int) -> tuple[int, int]:
    """Partition an LTR libsvm file into two files by qid group."""
    groups: dict[str, list[str]] = {}
    with open(src, "r") as f:
        for ln in f:
            parts = ln.split(None, 2)
            if len(parts) < 2 or not parts[1].startswith("qid:"):
                continue
            groups.setdefault(parts[1], []).append(ln)

    qids = list(groups.keys())
    random.Random(seed).shuffle(qids)
    cut = len(qids) // 2
    a_qids, b_qids = qids[:cut], qids[cut:]

    with open(out_a, "w") as fa:
        for q in a_qids:
            fa.writelines(groups[q])
    with open(out_b, "w") as fb:
        for q in b_qids:
            fb.writelines(groups[q])
    return len(a_qids), len(b_qids)


def load_dmatrix(path: str) -> xgb.DMatrix:
    return xgb.DMatrix(f"{path}?format=libsvm")


def full_params(search: dict) -> dict:
    return {
        "objective": "rank:ndcg",
        "eval_metric": ["ndcg@20"],
        "tree_method": "hist",
        "seed": 42,
        **search,
    }


def train_and_eval(
    search_params: dict,
    dtrain: xgb.DMatrix,
    dval: xgb.DMatrix,
    dtest: xgb.DMatrix | None = None,
    num_rounds: int = 1500,
    early_stopping: int = 50,
) -> tuple[xgb.Booster, float, float | None, int]:
    """Train with early-stop on val. Returns (booster, val_ndcg20, test_ndcg20, best_iter)."""
    booster = xgb.train(
        full_params(search_params),
        dtrain,
        num_boost_round=num_rounds,
        evals=[(dval, "val")],
        early_stopping_rounds=early_stopping,
        verbose_eval=False,
    )
    best_iter = int(booster.best_iteration)
    val_score = float(booster.best_score)

    test_score: float | None = None
    if dtest is not None:
        eval_str = booster.eval(dtest, name="test", iteration=best_iter)
        m = re.search(r"ndcg@20:([0-9.]+)", eval_str)
        if m:
            test_score = float(m.group(1))
    return booster, val_score, test_score, best_iter


def suggest(trial: optuna.Trial) -> dict:
    return {
        "max_depth": trial.suggest_int("max_depth", 4, 10),
        "eta": trial.suggest_float("eta", 0.02, 0.15, log=True),
        "subsample": trial.suggest_float("subsample", 0.6, 1.0),
        "colsample_bytree": trial.suggest_float("colsample_bytree", 0.6, 1.0),
        "min_child_weight": trial.suggest_float("min_child_weight", 0.5, 8.0),
        "lambda": trial.suggest_float("lambda", 0.1, 10.0, log=True),
    }


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--train", default="output_reviewnlp_10k/ltr_train.svm")
    ap.add_argument("--val", default="output_reviewnlp_10k/ltr_val.svm")
    ap.add_argument("--output-dir", default="output_tune")
    ap.add_argument("--n-trials", type=int, default=50)
    ap.add_argument("--split-seed", type=int, default=1234)
    ap.add_argument("--final-seeds", type=int, nargs="+", default=[42, 7],
                    help="Retrain the winner with each seed to confirm; default 42,7")
    args = ap.parse_args()

    os.makedirs(args.output_dir, exist_ok=True)
    val_half = os.path.join(args.output_dir, "ltr_val_half.svm")
    test_half = os.path.join(args.output_dir, "ltr_test_half.svm")

    print(f"[split] qid-partition {args.val} -> val_half + test_half")
    nv, nt = split_svm_by_qid(args.val, val_half, test_half, args.split_seed)
    print(f"[split] val_groups={nv} test_groups={nt}")

    print("[load] DMatrix (native libsvm)")
    dtrain = load_dmatrix(args.train)
    dval = load_dmatrix(val_half)
    dtest = load_dmatrix(test_half)
    print(f"  train: rows={dtrain.num_row()} groups={len(dtrain.get_group())}")
    print(f"  val:   rows={dval.num_row()} groups={len(dval.get_group())}")
    print(f"  test:  rows={dtest.num_row()} groups={len(dtest.get_group())}")

    def objective(trial: optuna.Trial) -> float:
        params = suggest(trial)
        _, val_score, _, used = train_and_eval(
            params, dtrain, dval, dtest=None,
        )
        trial.set_user_attr("num_rounds_used", used)
        return val_score

    study = optuna.create_study(
        direction="maximize",
        sampler=optuna.samplers.TPESampler(seed=42),
    )
    # Pin trial 0 to current production defaults so baseline is always in the study.
    study.enqueue_trial(dict(BASELINE_PARAMS))

    t0 = time.time()
    study.optimize(objective, n_trials=args.n_trials, show_progress_bar=False)
    print(f"\n[tune] {len(study.trials)} trials in {time.time()-t0:.1f}s")
    print(f"[tune] best val NDCG@20: {study.best_value:.4f}")
    print(f"[tune] best params: {json.dumps(study.best_params, indent=2)}")

    # Honest test numbers: baseline vs winner on data Optuna never saw.
    print("\n[test] evaluating on held-out test_half")

    baseline_tests: list[float] = []
    winner_tests: list[float] = []
    for seed in args.final_seeds:
        base_p = {**BASELINE_PARAMS, "seed": seed}
        _, _, base_test, _ = train_and_eval(base_p, dtrain, dval, dtest=dtest)
        baseline_tests.append(base_test or 0.0)
        print(f"  baseline (seed={seed}): test NDCG@20 = {base_test:.4f}")

        winner_p = {**study.best_params, "seed": seed}
        _, _, win_test, win_iter = train_and_eval(winner_p, dtrain, dval, dtest=dtest)
        winner_tests.append(win_test or 0.0)
        print(f"  winner   (seed={seed}): test NDCG@20 = {win_test:.4f} (iter={win_iter})")

    baseline_mean = sum(baseline_tests) / len(baseline_tests)
    winner_mean = sum(winner_tests) / len(winner_tests)
    lift = winner_mean - baseline_mean
    rel = lift / baseline_mean * 100 if baseline_mean > 0 else 0.0

    print(f"\n[summary] baseline mean test NDCG@20 = {baseline_mean:.4f}")
    print(f"[summary] winner   mean test NDCG@20 = {winner_mean:.4f}")
    print(f"[summary] lift = {lift:+.4f}  ({rel:+.2f}%)")

    # Decision helper: seed-to-seed spread as a noise floor.
    b_spread = max(baseline_tests) - min(baseline_tests)
    w_spread = max(winner_tests) - min(winner_tests)
    noise = max(b_spread, w_spread)
    print(f"[summary] seed spread: baseline={b_spread:.4f} winner={w_spread:.4f}")
    print(f"[summary] rule-of-thumb ship threshold: lift > 2x noise ({2*noise:.4f})")
    if lift > 2 * noise:
        print("[summary] PASS: tuned params look real.")
    else:
        print("[summary] FAIL: lift is inside noise — keep current defaults.")

    with open(os.path.join(args.output_dir, "best_params.json"), "w") as f:
        json.dump(
            {
                "best_val_ndcg20": study.best_value,
                "best_params": study.best_params,
                "baseline_params": BASELINE_PARAMS,
                "test_baseline_per_seed": dict(zip(args.final_seeds, baseline_tests)),
                "test_winner_per_seed": dict(zip(args.final_seeds, winner_tests)),
                "lift_abs": lift,
                "lift_rel_pct": rel,
                "n_trials": len(study.trials),
            },
            f,
            indent=2,
        )
    print(f"\n[done] best_params saved to {args.output_dir}/best_params.json")


if __name__ == "__main__":
    main()
