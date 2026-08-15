"""Build review-NLP LTR train/val/test files from a strict split manifest.

Use after training/importing CF embeddings from an export that excluded the
manifest's held-out label interactions.
"""

from __future__ import annotations

import argparse
import csv
import json
import os
import sys
import time
from pathlib import Path

import numpy as np

import build_ltr_dataset as base
from build_ltr_dataset_reviewnlp import _load_jsonb_vectors, foldin_cosine
from db import connect
from eval_reranker import UserEntries


FEATURE_NAMES = base.FEATURE_NAMES + ["desc_cosine", "axis_cosine"]


def load_manifest(path: Path) -> list[dict]:
    rows = []
    with path.open() as f:
        for line in f:
            if line.strip():
                rows.append(json.loads(line))
    return rows


def load_local_item_embeddings(item_embeddings_csv: str) -> tuple[np.ndarray, np.ndarray, dict[int, int]]:
    anime_ids: list[int] = []
    embs: list[list[float]] = []
    with open(item_embeddings_csv) as f:
        reader = csv.DictReader(f)
        dim_cols = [c for c in reader.fieldnames or [] if c.startswith("d")]
        for row in reader:
            anime_id = int(row["anime_id"])
            anime_ids.append(anime_id)
            embs.append([float(row[c]) for c in dim_cols])
    anime_ids_arr = np.asarray(anime_ids, dtype=np.int64)
    embs_arr = np.asarray(embs, dtype=np.float32)
    id_to_idx = {int(a): i for i, a in enumerate(anime_ids_arr.tolist())}
    print(f"[items] loaded {len(anime_ids_arr)} local embeddings, dim={embs_arr.shape[1]}")
    return anime_ids_arr, embs_arr, id_to_idx


def load_local_item_popularity(item_index_csv: str, item_popularity_npy: str,
                               id_to_idx: dict[int, int]) -> np.ndarray:
    pop_by_train_idx = np.load(item_popularity_npy)
    pop = np.zeros(len(id_to_idx), dtype=np.int64)
    with open(item_index_csv) as f:
        reader = csv.DictReader(f)
        for row in reader:
            anime_id = int(row["anime_id"])
            train_idx = int(row["train_idx"])
            idx = id_to_idx.get(anime_id)
            if idx is not None and train_idx < len(pop_by_train_idx):
                pop[idx] = int(pop_by_train_idx[train_idx])
    print(f"[items] loaded local popularity from {item_popularity_npy}")
    return pop


def to_user_entries(row: dict, id_to_idx: dict[int, int]) -> tuple[UserEntries, np.ndarray, np.ndarray, np.ndarray, np.ndarray] | None:
    profile = [r for r in row["profile"] if int(r["anime_id"]) in id_to_idx]
    labels = [r for r in row["labels"] if int(r["anime_id"]) in id_to_idx]
    if not profile or not labels:
        return None
    train_idxs = np.array([id_to_idx[int(r["anime_id"])] for r in profile], dtype=np.int64)
    train_scores = np.array([float(r["score"]) for r in profile], dtype=np.float32)
    ho_idxs = np.array([id_to_idx[int(r["anime_id"])] for r in labels], dtype=np.int64)
    ho_scores = np.array([float(r["score"]) for r in labels], dtype=np.float32)
    all_idxs = np.concatenate([train_idxs, ho_idxs])
    all_scores = np.concatenate([train_scores, ho_scores])
    updated_at = np.zeros(len(all_idxs), dtype=np.int64)
    u = UserEntries(int(row["anilist_user_id"]), all_idxs, all_scores, updated_at)
    return u, train_idxs, train_scores, ho_idxs, ho_scores


def main() -> None:
    ap = argparse.ArgumentParser()
    ap.add_argument("--manifest", default="output_strict_split/ltr_split_manifest.jsonl")
    ap.add_argument("--output-dir", default="output_strict_ltr_reviewnlp")
    ap.add_argument("--ease-csv", default="output/ease_item_recommendations.csv")
    ap.add_argument("--item-embeddings-csv", default=None)
    ap.add_argument("--item-index-csv", default=None)
    ap.add_argument("--item-popularity-npy", default=None)
    args = ap.parse_args()

    manifest = load_manifest(Path(args.manifest))
    os.makedirs(args.output_dir, exist_ok=True)

    conn = connect()
    conn.set_session(readonly=True)
    with conn.cursor() as cur:
        if args.item_embeddings_csv:
            anime_ids, item_embs, id_to_idx = load_local_item_embeddings(args.item_embeddings_csv)
        else:
            anime_ids, item_embs, id_to_idx = base.load_item_embeddings(cur)

        if args.item_index_csv and args.item_popularity_npy:
            pop = load_local_item_popularity(args.item_index_csv, args.item_popularity_npy, id_to_idx)
        else:
            pop = base.load_item_popularity(cur, id_to_idx)
        items = base.load_item_statics(cur, anime_ids, id_to_idx, pop, args.ease_csv)
        desc_mat, desc_has, _ = _load_jsonb_vectors(cur, "vector", id_to_idx)
        axis_mat, axis_has, _ = _load_jsonb_vectors(cur, "axis_vector", id_to_idx)
        profiles = base.load_user_tag_profiles(
            cur,
            [int(r["anilist_user_id"]) for r in manifest],
            items.tag_matrix.shape[1] - 1,
        )
    conn.close()

    outputs = {
        "train": open(os.path.join(args.output_dir, "ltr_train.svm"), "w"),
        "val": open(os.path.join(args.output_dir, "ltr_val.svm"), "w"),
        "test": open(os.path.join(args.output_dir, "ltr_test.svm"), "w"),
    }
    counts = {k: {"users": 0, "rows": 0, "positives": 0} for k in outputs}
    skipped = 0
    t0 = time.time()
    try:
        for i, row in enumerate(manifest):
            converted = to_user_entries(row, id_to_idx)
            if converted is None:
                skipped += 1
                continue
            u, train_idxs, train_scores, ho_idxs, ho_scores = converted
            user_tag_vec = profiles.get(u.anilist_user_id)
            user_top10: set[int] = set()
            if user_tag_vec is not None and user_tag_vec.nnz > 0:
                coo = user_tag_vec.tocoo()
                ranking = np.argsort(-coo.data)[:10]
                user_top10 = {int(coo.col[j]) for j in ranking}

            labels, qid, feats, candidates = base.compute_features_for_user(
                u, train_idxs, train_scores, ho_idxs, ho_scores,
                item_embs, items, user_tag_vec, user_top10,
            )
            if len(labels) == 0:
                skipped += 1
                continue

            desc = foldin_cosine(desc_mat, desc_has, train_idxs, train_scores, candidates)[:, None]
            axis = foldin_cosine(axis_mat, axis_has, train_idxs, train_scores, candidates)[:, None]
            feats = np.concatenate([feats, desc, axis], axis=1)

            partition = row["partition"]
            base.write_libsvm_lines(outputs[partition], labels, qid, feats)
            counts[partition]["users"] += 1
            counts[partition]["rows"] += int(len(labels))
            counts[partition]["positives"] += int((labels > 0).sum())

            if (i + 1) % 500 == 0:
                print(f"  processed {i+1}/{len(manifest)} users in {time.time()-t0:.1f}s", file=sys.stderr)
    finally:
        for f in outputs.values():
            f.close()

    with open(os.path.join(args.output_dir, "ltr_feature_names.json"), "w") as f:
        json.dump({"features": FEATURE_NAMES}, f, indent=2)
    meta = {
        "manifest": args.manifest,
        "counts": counts,
        "skipped_users": skipped,
        "elapsed_seconds": time.time() - t0,
    }
    with open(os.path.join(args.output_dir, "build_meta.json"), "w") as f:
        json.dump(meta, f, indent=2)
    print(json.dumps(meta, indent=2))


if __name__ == "__main__":
    main()
