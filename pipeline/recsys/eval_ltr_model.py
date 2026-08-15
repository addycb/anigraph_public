"""Evaluate a trained XGBoost ranker on a LibSVM/qid split file.

Useful for the strict no-leak path, where train_reranker.py selects on
ltr_val.svm and this script reports final metrics on untouched ltr_test.svm.
"""

from __future__ import annotations

import argparse
import json
import os
import time

import numpy as np
import xgboost as xgb


def dcg(rels: np.ndarray) -> float:
    if len(rels) == 0:
        return 0.0
    discounts = 1.0 / np.log2(np.arange(2, len(rels) + 2))
    return float((rels * discounts).sum())


def ndcg_at_k(labels: np.ndarray, scores: np.ndarray, k: int, binary: bool) -> float:
    order = np.argsort(-scores)[:k]
    rels = labels[order].astype(np.float64)
    if binary:
        rels = (rels > 0).astype(np.float64)
        ideal_rels = np.sort((labels > 0).astype(np.float64))[::-1][:k]
    else:
        ideal_rels = np.sort(labels.astype(np.float64))[::-1][:k]
    ideal = dcg(ideal_rels)
    return dcg(rels) / ideal if ideal > 0 else 0.0


def recall_at_k(labels: np.ndarray, scores: np.ndarray, k: int) -> float:
    positives = int((labels > 0).sum())
    if positives == 0:
        return 0.0
    order = np.argsort(-scores)[:k]
    return float((labels[order] > 0).sum() / positives)


def group_slices(dmat: xgb.DMatrix) -> list[tuple[int, int]]:
    ptr = dmat.get_uint_info("group_ptr")
    if len(ptr) <= 1:
        return [(0, int(dmat.num_row()))]
    return [(int(ptr[i]), int(ptr[i + 1])) for i in range(len(ptr) - 1)]


def main() -> None:
    ap = argparse.ArgumentParser()
    ap.add_argument("--model", required=True)
    ap.add_argument("--data", required=True)
    ap.add_argument("--output", default="")
    ap.add_argument("--k-ndcg", type=int, default=20)
    ap.add_argument("--k-recall", type=int, default=50)
    args = ap.parse_args()

    t0 = time.time()
    dmat = xgb.DMatrix(f"{args.data}?format=libsvm")
    booster = xgb.Booster()
    booster.load_model(args.model)
    preds = booster.predict(dmat)
    labels = dmat.get_label()

    ndcg_bin = []
    ndcg_graded = []
    recalls = []
    skipped = 0
    for start, end in group_slices(dmat):
        y = labels[start:end]
        p = preds[start:end]
        if len(y) == 0 or not (y > 0).any():
            skipped += 1
            continue
        ndcg_bin.append(ndcg_at_k(y, p, args.k_ndcg, binary=True))
        ndcg_graded.append(ndcg_at_k(y, p, args.k_ndcg, binary=False))
        recalls.append(recall_at_k(y, p, args.k_recall))

    metrics = {
        "model": args.model,
        "data": args.data,
        "rows": int(dmat.num_row()),
        "groups": int(len(group_slices(dmat))),
        "groups_skipped_no_positive": skipped,
        "positives": int((labels > 0).sum()),
        f"ndcg_at_{args.k_ndcg}_binary": float(np.mean(ndcg_bin)) if ndcg_bin else 0.0,
        f"ndcg_at_{args.k_ndcg}_graded": float(np.mean(ndcg_graded)) if ndcg_graded else 0.0,
        f"recall_at_{args.k_recall}": float(np.mean(recalls)) if recalls else 0.0,
        "elapsed_seconds": time.time() - t0,
    }
    if args.output:
        os.makedirs(os.path.dirname(args.output) or ".", exist_ok=True)
        with open(args.output, "w") as f:
            json.dump(metrics, f, indent=2)
    print(json.dumps(metrics, indent=2))


if __name__ == "__main__":
    main()
