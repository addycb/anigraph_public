"""Experimental variant: add OP (opening) visual match feature.

Adds one feature to the LTR row:
  16  foldin_op_dot   cosine between a user OP-foldin embedding and the
                      candidate anime's averaged OP embedding.
                      0.0 when the candidate has no OP embedding, or when
                      the user has no train items with an OP embedding.

Coverage is sparse (not every anime has an OP video embedding), which is
fine — XGBoost learns to route low/zero values via a branch and gains
signal where the feature is present.

Source: public.anime_op_embedding(anime_id, op_number, embedding float4[]).
Per anime there can be multiple `op_number` rows; we L2-norm each OP
vector then average to one anime-level vector, then L2-norm again.

Output: output_opvis/ (default). Never touches production paths.

Usage:
  python build_ltr_dataset_opvis.py
  python train_reranker.py \
      --train output_opvis/ltr_train.svm \
      --val   output_opvis/ltr_val.svm \
      --output output_opvis/reranker.json \
      --meta   output_opvis/reranker_meta.json
"""

from __future__ import annotations

import argparse
import json
import math
import os
import sys
import time

import numpy as np
from scipy import sparse

import build_ltr_dataset as base
from db import connect


EXTRA_FEATURE_NAMES = ["foldin_op_dot"]
FEATURE_NAMES = base.FEATURE_NAMES + EXTRA_FEATURE_NAMES


def load_op_embeddings(cur, id_to_idx: dict[int, int]) -> tuple[np.ndarray, np.ndarray]:
    """Returns (op_matrix[n_items, dim], has_op[n_items] bool).

    Each row is the L2-normed mean of L2-normed per-OP embeddings for that
    anime. Rows without any OP embedding are all-zero and has_op=False.
    """
    cur.execute("SELECT anime_id, op_number, embedding FROM anime_op_embedding")
    per_anime: dict[int, list[np.ndarray]] = {}
    dim = None
    total_rows = 0
    for aid, _op_num, emb in cur.fetchall():
        idx = id_to_idx.get(int(aid))
        if idx is None:
            continue
        vec = np.asarray(emb, dtype=np.float32)
        if dim is None:
            dim = vec.shape[0]
        elif vec.shape[0] != dim:
            continue  # skip malformed
        norm = float(np.linalg.norm(vec))
        if norm == 0 or not math.isfinite(norm):
            continue
        vec = vec / norm
        per_anime.setdefault(idx, []).append(vec)
        total_rows += 1

    if dim is None:
        raise RuntimeError("anime_op_embedding is empty — no OP embeddings to load")

    n_items = len(id_to_idx)
    op_matrix = np.zeros((n_items, dim), dtype=np.float32)
    has_op = np.zeros(n_items, dtype=bool)
    for idx, vecs in per_anime.items():
        mean = np.mean(np.stack(vecs, axis=0), axis=0)
        norm = float(np.linalg.norm(mean))
        if norm == 0:
            continue
        op_matrix[idx] = mean / norm
        has_op[idx] = True

    print(
        f"[opvis] loaded {total_rows} OP rows covering {int(has_op.sum())}/{n_items} anime "
        f"(dim={dim})"
    )
    return op_matrix, has_op


def foldin_op_feature(
    op_matrix: np.ndarray,
    has_op: np.ndarray,
    train_idxs: np.ndarray,
    train_scores: np.ndarray,
    candidates: np.ndarray,
) -> np.ndarray:
    """Score-weighted fold-in of OP embeddings over train items with coverage.

    Weights mirror the CF fold-in: use the raw scores (no centering), restrict
    to train items that have an OP embedding. Returns (n_cand,) cosine.
    """
    n_cand = len(candidates)
    feat = np.zeros(n_cand, dtype=np.float32)

    mask = has_op[train_idxs]
    if not mask.any():
        return feat
    sub_idxs = train_idxs[mask]
    sub_w = train_scores[mask].astype(np.float32)
    total_w = float(sub_w.sum())
    if total_w <= 0:
        return feat

    user_vec = (op_matrix[sub_idxs] * sub_w[:, None]).sum(axis=0) / total_w
    norm = float(np.linalg.norm(user_vec))
    if norm == 0:
        return feat
    user_vec = user_vec / norm

    cand_vecs = op_matrix[candidates]             # (n_cand, dim)
    dots = cand_vecs @ user_vec                   # (n_cand,)
    # Zero out candidates without OP coverage (their row is 0 anyway, but be explicit)
    dots[~has_op[candidates]] = 0.0
    return dots.astype(np.float32)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--num-users", type=int, default=5000)
    ap.add_argument("--seed", type=int, default=42)
    ap.add_argument("--train-fraction", type=float, default=0.8)
    ap.add_argument("--ease-csv", default="output/ease_item_recommendations.csv")
    ap.add_argument("--output-dir", default="output_opvis")
    args = ap.parse_args()

    os.makedirs(args.output_dir, exist_ok=True)
    train_path = os.path.join(args.output_dir, "ltr_train.svm")
    val_path = os.path.join(args.output_dir, "ltr_val.svm")
    names_path = os.path.join(args.output_dir, "ltr_feature_names.json")

    conn = connect()
    conn.set_session(readonly=True)
    with conn.cursor() as cur:
        anime_ids, item_embs, id_to_idx = base.load_item_embeddings(cur)
        pop = base.load_item_popularity(cur, id_to_idx)
        items = base.load_item_statics(cur, anime_ids, id_to_idx, pop, args.ease_csv)
        op_matrix, has_op = load_op_embeddings(cur, id_to_idx)
        users = base.sample_users(cur, id_to_idx, args.num_users, args.seed)
        user_ids = [u.anilist_user_id for u in users]
        max_tag_id = items.tag_matrix.shape[1] - 1
        profiles = base.load_user_tag_profiles(cur, user_ids, max_tag_id)
    conn.close()

    rng = np.random.default_rng(args.seed)
    idxs = np.arange(len(users))
    rng.shuffle(idxs)
    n_train = int(len(users) * args.train_fraction)
    train_user_set = set(idxs[:n_train].tolist())

    rng_split = np.random.default_rng(args.seed + 1)
    t0 = time.time()
    n_emitted = 0
    skipped = 0

    with open(train_path, "w") as ftr, open(val_path, "w") as fva:
        for i, u in enumerate(users):
            mask, _mode = base.split_user(u, rng_split)
            train_idxs = u.anime_idx[mask]
            train_scores = u.scores[mask]
            ho_idxs = u.anime_idx[~mask]
            ho_scores = u.scores[~mask]
            if len(train_idxs) == 0 or len(ho_idxs) == 0:
                skipped += 1
                continue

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

            f_op = foldin_op_feature(op_matrix, has_op, train_idxs, train_scores, candidates)
            feats = np.concatenate([feats, f_op[:, None]], axis=1)

            out = ftr if i in train_user_set else fva
            base.write_libsvm_lines(out, labels, qid, feats)
            n_emitted += len(labels)

            if (i + 1) % 500 == 0:
                print(
                    f"  processed {i+1}/{len(users)} users, {n_emitted} rows, "
                    f"{time.time()-t0:.1f}s elapsed",
                    file=sys.stderr,
                )

    with open(names_path, "w") as f:
        json.dump({"features": FEATURE_NAMES}, f, indent=2)

    print(
        f"[done] {n_emitted} rows across {len(users)-skipped} users "
        f"(skipped={skipped}) in {time.time()-t0:.1f}s"
    )
    print(f"  train: {train_path}")
    print(f"  val:   {val_path}")
    print(f"  names: {names_path}")


if __name__ == "__main__":
    main()
