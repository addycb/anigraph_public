"""Train the Phase 2 XGBoost LTR reranker.

Reads LibSVM group files produced by build_ltr_dataset.py, fits an
XGBRanker with objective=rank:ndcg, early-stopping on validation NDCG@20,
and writes the model to output/reranker.json along with metadata.

Usage:
  python train_reranker.py
  python train_reranker.py --num-rounds 2000 --max-depth 8 --eta 0.05
"""

from __future__ import annotations

import argparse
import json
import os
import time

import numpy as np
import xgboost as xgb


def load_dmatrix_libsvm(path: str) -> xgb.DMatrix:
    """Load LibSVM (with qid:<uid>) via xgboost's native parser.

    sklearn.load_svmlight_file hits a pathological O(n^2) path on
    Python 3.14 + newer numpy (minutes of memmove loops). xgboost's
    own C++ libsvm parser is orders of magnitude faster and handles
    qid: tokens as group IDs automatically.
    """
    return xgb.DMatrix(f"{path}?format=libsvm")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--train", default="output/ltr_train.svm")
    ap.add_argument("--val", default="output/ltr_val.svm")
    ap.add_argument("--output", default="output/reranker.json")
    ap.add_argument("--meta", default="output/reranker_meta.json")
    ap.add_argument("--num-rounds", type=int, default=1000)
    ap.add_argument("--early-stopping-rounds", type=int, default=50)
    ap.add_argument("--max-depth", type=int, default=6)
    ap.add_argument("--eta", type=float, default=0.05)
    ap.add_argument("--subsample", type=float, default=0.8)
    ap.add_argument("--colsample-bytree", type=float, default=0.8)
    ap.add_argument("--min-child-weight", type=float, default=1.0)
    ap.add_argument("--lambda-reg", type=float, default=1.0)
    ap.add_argument("--seed", type=int, default=42)
    ap.add_argument("--nthread", type=int, default=os.cpu_count() or 1,
                    help="CPU threads for xgboost hist (default: all cores)")
    ap.add_argument("--device", default="cpu",
                    help="xgboost device: cpu | cuda (cuda targets ROCm when xgboost was built with HIP)")
    args = ap.parse_args()

    print(f"[load] train={args.train}")
    t0 = time.time()
    dtrain = load_dmatrix_libsvm(args.train)
    print(f"  rows={dtrain.num_row()}, groups={len(dtrain.get_group())} ({time.time()-t0:.1f}s)")

    print(f"[load] val={args.val}")
    t0 = time.time()
    dval = load_dmatrix_libsvm(args.val)
    print(f"  rows={dval.num_row()}, groups={len(dval.get_group())} ({time.time()-t0:.1f}s)")

    params = {
        "objective": "rank:ndcg",
        "eval_metric": ["ndcg@20", "ndcg@50"],
        "tree_method": "hist",
        "device": args.device,
        "nthread": args.nthread,
        "max_depth": args.max_depth,
        "eta": args.eta,
        "subsample": args.subsample,
        "colsample_bytree": args.colsample_bytree,
        "min_child_weight": args.min_child_weight,
        "lambda": args.lambda_reg,
        "seed": args.seed,
    }

    print(f"[train] params={params}")
    t0 = time.time()
    evals_result: dict = {}
    booster = xgb.train(
        params,
        dtrain,
        num_boost_round=args.num_rounds,
        evals=[(dtrain, "train"), (dval, "val")],
        early_stopping_rounds=args.early_stopping_rounds,
        evals_result=evals_result,
        verbose_eval=20,
    )
    elapsed = time.time() - t0

    os.makedirs(os.path.dirname(args.output) or ".", exist_ok=True)
    booster.save_model(args.output)

    best_iter = int(getattr(booster, "best_iteration", len(evals_result["val"]["ndcg@20"]) - 1))
    best_val_ndcg20 = float(evals_result["val"]["ndcg@20"][best_iter])
    best_val_ndcg50 = float(evals_result["val"]["ndcg@50"][best_iter])

    meta = {
        "model_path": args.output,
        "params": params,
        "num_rounds_used": best_iter + 1,
        "num_rounds_max": args.num_rounds,
        "early_stopping_rounds": args.early_stopping_rounds,
        "train_rows": int(dtrain.num_row()),
        "train_groups": int(len(dtrain.get_group())),
        "val_rows": int(dval.num_row()),
        "val_groups": int(len(dval.get_group())),
        "val_positives": int((dval.get_label() > 0).sum()),
        "best_val_ndcg_at_20": best_val_ndcg20,
        "best_val_ndcg_at_50": best_val_ndcg50,
        "final_train_ndcg_at_20": float(evals_result["train"]["ndcg@20"][best_iter]),
        "feature_importance_gain": booster.get_score(importance_type="gain"),
        "elapsed_seconds": elapsed,
    }
    with open(args.meta, "w") as f:
        json.dump(meta, f, indent=2)

    print(f"[done] best iter={best_iter}, val NDCG@20={best_val_ndcg20:.4f}, "
          f"val NDCG@50={best_val_ndcg50:.4f}, elapsed={elapsed:.1f}s")
    print(f"  model: {args.output}")
    print(f"  meta:  {args.meta}")


if __name__ == "__main__":
    main()
