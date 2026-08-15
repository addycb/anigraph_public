"""Dump a deterministic fixture so the Go reranker feature path can be tested
against Python's compute_features_for_user without DB access.

Output: backend/internal/reranker/testdata/parity_features.json

Format:
{
  "n_items": int,
  "n_tags":  int,
  "n_staff": int,
  "items": {
    "<idx>": {
      "pop": int,
      "mean_score": float,
      "year": float|null,
      "franchise_id": int (-1 if NULL),
      "top10_tags": [int, ...],
      "tag_row":  {"indices": [...], "data": [...]},   # row of tag_matrix
      "studio":   [int, ...],
      "staff_row":{"indices": [...], "data": [...]},   # row of L1-normed staff_matrix
      "ease_row": {"indices": [...], "data": [...]}    # row of ease_B (only for train items)
    }, ...
  },
  "users": [
    {
      "anilist_user_id": int,
      "train_idxs":   [int, ...],
      "train_scores": [float, ...],
      "user_tag_vec": [float, ...],       # dense, length n_tags
      "user_top10_tags": [int, ...],
      "candidates":   [{"idx": int, "foldin_dot": float}, ...],
      "expected_features": [[17 floats], ...]
    }, ...
  ]
}
"""

from __future__ import annotations

import argparse
import json
import math
import os

import numpy as np

from db import connect
from build_ltr_dataset import (
    compute_features_for_user,
    load_item_statics,
    load_user_tag_profiles,
)
from build_ltr_dataset_reviewnlp import _load_jsonb_vectors, foldin_cosine
from eval_reranker import (
    load_item_embeddings,
    load_item_popularity,
    sample_users,
    split_user,
)


def dump_csr_row(mat, row: int):
    lo, hi = mat.indptr[row], mat.indptr[row + 1]
    return {
        "indices": mat.indices[lo:hi].astype(int).tolist(),
        "data":    mat.data[lo:hi].astype(float).tolist(),
    }


def dense_from_sparse_row(vec, length: int) -> list[float]:
    out = [0.0] * length
    if vec is None or vec.nnz == 0:
        return out
    coo = vec.tocoo()
    for c, v in zip(coo.col.tolist(), coo.data.tolist()):
        if c < length:
            out[c] = float(v)
    return out


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--num-users", type=int, default=5)
    ap.add_argument("--seed", type=int, default=20260418)
    ap.add_argument("--ease-csv", default="output/ease_item_recommendations.csv")
    ap.add_argument("--out", default="../../backend/internal/reranker/testdata/parity_features.json")
    args = ap.parse_args()

    conn = connect()
    conn.set_session(readonly=True)
    with conn.cursor() as cur:
        anime_ids, item_embs, id_to_idx = load_item_embeddings(cur)
        pop = load_item_popularity(cur, id_to_idx)
        items = load_item_statics(cur, anime_ids, id_to_idx, pop, args.ease_csv)
        desc_mat, desc_has, _ = _load_jsonb_vectors(cur, "vector", id_to_idx)
        axis_mat, axis_has, _ = _load_jsonb_vectors(cur, "axis_vector", id_to_idx)
        users = sample_users(cur, id_to_idx, args.num_users, args.seed,
                             min_qualifying=10)
        profiles = load_user_tag_profiles(cur, [u.anilist_user_id for u in users],
                                           items.tag_matrix.shape[1] - 1)
    conn.close()

    rng = np.random.default_rng(args.seed)
    n_tags = items.tag_matrix.shape[1]
    referenced: set[int] = set()
    train_referenced: set[int] = set()
    user_records = []

    for u in users:
        mask, _ = split_user(u, rng)
        train_idxs = u.anime_idx[mask]
        train_scores = u.scores[mask]
        ho_idxs = u.anime_idx[~mask]
        ho_scores = u.scores[~mask]
        if len(train_idxs) == 0 or len(ho_idxs) == 0:
            continue

        user_tag_vec = profiles.get(u.anilist_user_id)
        user_top10: set[int] = set()
        if user_tag_vec is not None and user_tag_vec.nnz > 0:
            coo = user_tag_vec.tocoo()
            ranking = np.argsort(-coo.data)[:10]
            user_top10 = {int(coo.col[j]) for j in ranking}

        _labels, _qid, feats, candidates = compute_features_for_user(
            u, train_idxs, train_scores, ho_idxs, ho_scores,
            item_embs, items, user_tag_vec, user_top10,
        )
        if len(candidates) == 0:
            continue

        desc_col = foldin_cosine(desc_mat, desc_has, train_idxs, train_scores, candidates)
        axis_col = foldin_cosine(axis_mat, axis_has, train_idxs, train_scores, candidates)
        feats = np.concatenate([feats, desc_col[:, None], axis_col[:, None]], axis=1)

        cand_idxs = candidates.tolist()
        cand_dots = feats[:, 0].astype(float).tolist()

        referenced.update(int(c) for c in cand_idxs)
        referenced.update(int(t) for t in train_idxs.tolist())
        train_referenced.update(int(t) for t in train_idxs.tolist())

        user_records.append({
            "anilist_user_id": int(u.anilist_user_id),
            "train_idxs":   [int(t) for t in train_idxs.tolist()],
            "train_scores": [float(s) for s in train_scores.tolist()],
            "user_tag_vec": dense_from_sparse_row(user_tag_vec, n_tags),
            "user_top10_tags": sorted(user_top10),
            "candidates": [
                {"idx": int(i), "foldin_dot": float(d)}
                for i, d in zip(cand_idxs, cand_dots)
            ],
            "expected_features": feats.astype(float).tolist(),
        })

    items_dump: dict[str, dict] = {}
    for idx in sorted(referenced):
        rec = {
            "pop":         int(items.pop[idx]),
            "mean_score":  float(items.mean_score[idx]),
            "year":        None if math.isnan(items.year[idx]) else float(items.year[idx]),
            "franchise_id": int(items.franchise_id[idx]),
            "top10_tags":  sorted(int(t) for t in items.top10_tags[idx]),
            "tag_row":     dump_csr_row(items.tag_matrix, idx),
            "studio":      sorted(int(s) for s in items.studio_set[idx]),
            "staff_row":   dump_csr_row(items.staff_matrix, idx),
            "desc_has":    bool(desc_has[idx]),
            "desc_row":    dump_csr_row(desc_mat, idx),
            "axis_has":    bool(axis_has[idx]),
            "axis_row":    dump_csr_row(axis_mat, idx),
        }
        # Only train items contribute to easeAgg via SumRows(train_idxs).
        if idx in train_referenced:
            rec["ease_row"] = dump_csr_row(items.ease_B, idx)
        items_dump[str(idx)] = rec

    out = {
        "n_items": int(item_embs.shape[0]),
        "n_tags":  int(items.tag_matrix.shape[1]),
        "n_staff": int(items.staff_matrix.shape[1]),
        "n_desc":  int(desc_mat.shape[1]),
        "n_axis":  int(axis_mat.shape[1]),
        "items":   items_dump,
        "users":   user_records,
    }

    os.makedirs(os.path.dirname(args.out), exist_ok=True)
    with open(args.out, "w") as f:
        json.dump(out, f)
    print(f"[dump] {len(user_records)} users, {len(items_dump)} item rows -> {args.out}")
    sz = os.path.getsize(args.out)
    print(f"[dump] file size: {sz/1024:.1f} KiB")


if __name__ == "__main__":
    main()
