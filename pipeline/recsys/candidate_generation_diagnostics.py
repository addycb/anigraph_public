"""Candidate-generation diagnostics for a strict LTR split manifest.

Measures whether CF top-K candidates contain held-out positives before any
reranker is applied. This separates retriever recall from reranker quality.

The script reads item embeddings from the current cf_item_embedding model
version in Postgres, matching eval_reranker.py. For the final strict no-leak
table, run this after strict CF embeddings have been imported/selected.
"""

from __future__ import annotations

import argparse
import csv
import json
import math
import os
import time
from collections import defaultdict
from pathlib import Path

import numpy as np

from db import connect
from eval_reranker import BUCKETS, TOPN_CANDIDATES, dcg, foldin_embedding, load_item_embeddings


def bucket_for(n: int) -> str:
    for name, lo, hi in BUCKETS:
        if lo <= n <= hi:
            return name
    return "0"


def load_manifest(path: Path, limit: int | None) -> list[dict]:
    rows = []
    with path.open() as f:
        for line in f:
            if not line.strip():
                continue
            rows.append(json.loads(line))
            if limit is not None and len(rows) >= limit:
                break
    return rows


def load_local_item_embeddings(item_embeddings_csv: str) -> tuple[np.ndarray, np.ndarray, dict[int, int]]:
    anime_ids: list[int] = []
    embs: list[list[float]] = []
    with open(item_embeddings_csv) as f:
        reader = csv.DictReader(f)
        dim_cols = [c for c in reader.fieldnames or [] if c.startswith("d")]
        for row in reader:
            anime_ids.append(int(row["anime_id"]))
            embs.append([float(row[c]) for c in dim_cols])
    anime_ids_arr = np.asarray(anime_ids, dtype=np.int64)
    embs_arr = np.asarray(embs, dtype=np.float32)
    id_to_idx = {int(a): i for i, a in enumerate(anime_ids_arr.tolist())}
    print(f"[items] loaded {len(anime_ids_arr)} local embeddings, dim={embs_arr.shape[1]}")
    return anime_ids_arr, embs_arr, id_to_idx


def ndcg_from_rels(rels: np.ndarray, k: int) -> float:
    rels = rels[:k].astype(np.float64)
    ideal = np.sort(rels)[::-1][:k]
    idcg = dcg(ideal)
    return dcg(rels) / idcg if idcg > 0 else 0.0


def label_gain(score: float) -> float:
    return float(np.clip((score - 50.0) / 50.0, 0.0, 1.0))


class Acc:
    def __init__(self) -> None:
        self.n_users = 0
        self.label_count = 0
        self.hit_user = {50: 0, 100: 0, 200: 0}
        self.recall = {50: [], 100: [], 200: []}
        self.oracle_ndcg20 = []
        self.mrr200 = []

    def record(self, top200: np.ndarray, labels: dict[int, float]) -> None:
        self.n_users += 1
        self.label_count += len(labels)
        label_set = set(labels)
        for k in (50, 100, 200):
            hits = sum(1 for i in top200[:k].tolist() if int(i) in label_set)
            if hits:
                self.hit_user[k] += 1
            self.recall[k].append(hits / len(label_set))

        rels = np.array([labels.get(int(i), 0.0) for i in top200], dtype=np.float32)
        oracle = np.sort(rels)[::-1]
        self.oracle_ndcg20.append(ndcg_from_rels(oracle, 20))

        rr = 0.0
        for rank, idx in enumerate(top200.tolist(), start=1):
            if int(idx) in label_set:
                rr = 1.0 / rank
                break
        self.mrr200.append(rr)

    def report(self) -> dict:
        out = {"n_users": self.n_users, "heldout_labels": self.label_count}
        for k in (50, 100, 200):
            out[f"user_hit_rate_at_{k}"] = self.hit_user[k] / self.n_users if self.n_users else 0.0
            out[f"recall_at_{k}"] = float(np.mean(self.recall[k])) if self.recall[k] else 0.0
        out["oracle_ndcg_at_20_within_top200"] = (
            float(np.mean(self.oracle_ndcg20)) if self.oracle_ndcg20 else 0.0
        )
        out["mrr_at_200"] = float(np.mean(self.mrr200)) if self.mrr200 else 0.0
        return out


def main() -> None:
    ap = argparse.ArgumentParser()
    ap.add_argument("--manifest", default="output_strict_split_10k/ltr_split_manifest.jsonl")
    ap.add_argument("--partition", choices=["train", "val", "test", "all"], default="test")
    ap.add_argument("--limit-users", type=int, default=None)
    ap.add_argument("--output", default="output_strict_split_10k/candidate_generation_diagnostics.json")
    ap.add_argument("--item-embeddings-csv", default=None)
    args = ap.parse_args()

    manifest = load_manifest(Path(args.manifest), args.limit_users)
    if args.partition != "all":
        manifest = [r for r in manifest if r["partition"] == args.partition]

    if args.item_embeddings_csv:
        anime_ids, item_embs, id_to_idx = load_local_item_embeddings(args.item_embeddings_csv)
    else:
        conn = connect()
        conn.set_session(readonly=True)
        with conn.cursor() as cur:
            anime_ids, item_embs, id_to_idx = load_item_embeddings(cur)
        conn.close()

    acc_by_bucket = defaultdict(Acc)
    overall = Acc()
    skipped = 0
    t0 = time.time()

    for n, row in enumerate(manifest, start=1):
        profile = [r for r in row["profile"] if int(r["anime_id"]) in id_to_idx]
        labels_raw = [r for r in row["labels"] if int(r["anime_id"]) in id_to_idx]
        if not profile or not labels_raw:
            skipped += 1
            continue
        train_idxs = np.array([id_to_idx[int(r["anime_id"])] for r in profile], dtype=np.int64)
        train_scores = np.array([float(r["score"]) for r in profile], dtype=np.float32)
        fold_emb = foldin_embedding(train_idxs, train_scores, item_embs)
        if fold_emb is None:
            skipped += 1
            continue

        scores = item_embs @ fold_emb
        scores[train_idxs] = -np.inf
        candidates = np.argpartition(-scores, TOPN_CANDIDATES)[:TOPN_CANDIDATES]
        candidates = candidates[np.argsort(-scores[candidates])]

        labels = {
            id_to_idx[int(r["anime_id"])]: label_gain(float(r["score"]))
            for r in labels_raw
        }
        labels = {k: v for k, v in labels.items() if math.isfinite(v) and v > 0}
        if not labels:
            skipped += 1
            continue

        bucket = bucket_for(len(train_idxs))
        overall.record(candidates, labels)
        acc_by_bucket[bucket].record(candidates, labels)

        if n % 1000 == 0:
            print(f"  processed {n}/{len(manifest)} users in {time.time() - t0:.1f}s")

    result = {
        "manifest": args.manifest,
        "partition": args.partition,
        "limit_users": args.limit_users,
        "n_manifest_rows": len(manifest),
        "n_users_skipped": skipped,
        "n_items": int(len(anime_ids)),
        "overall": overall.report(),
        "by_bucket": {k: v.report() for k, v in sorted(acc_by_bucket.items())},
        "elapsed_seconds": time.time() - t0,
    }

    os.makedirs(os.path.dirname(args.output) or ".", exist_ok=True)
    with open(args.output, "w") as f:
        json.dump(result, f, indent=2)
    print(json.dumps(result, indent=2))
    print(f"[done] wrote {args.output}")


if __name__ == "__main__":
    main()
