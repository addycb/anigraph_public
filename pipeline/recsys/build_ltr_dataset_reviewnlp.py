"""Experimental variant: add NLP features derived from the review corpus.

Adds two features to the LTR row:
  16  desc_cosine   cosine between a user description-foldin vector and
                    the candidate anime's description_vector.vector
                    (descriptive term weights aggregated from all reviews).
  17  axis_cosine   cosine between user axis-foldin vector and candidate
                    description_vector.axis_vector (bipolar axes in [-1,+1]).

Leakage note: description_vector is aggregated across *all* reviewers per
anime, not per user. The user fold-in uses only train-split anime. There
is no per-user review leakage path, which is why this is the safe form
of "NLP on reviews" feature.

Coverage: any anime missing from description_vector (no reviews) gets
zero for both features; user fold-ins restrict to train items with
coverage, so users with no reviewed train items emit zero features.

Output: output_reviewnlp/ (default). Never touches production paths.

Usage:
  python build_ltr_dataset_reviewnlp.py
  python train_reranker.py \
      --train output_reviewnlp/ltr_train.svm \
      --val   output_reviewnlp/ltr_val.svm \
      --output output_reviewnlp/reranker.json \
      --meta   output_reviewnlp/reranker_meta.json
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


EXTRA_FEATURE_NAMES_BOTH = ["desc_cosine", "axis_cosine"]
EXTRA_FEATURE_NAMES_DESC = ["desc_cosine"]
EXTRA_FEATURE_NAMES_AXIS = ["axis_cosine"]


def _load_jsonb_vectors(
    cur, column: str, id_to_idx: dict[int, int]
) -> tuple[sparse.csr_matrix, np.ndarray, list[str]]:
    """Load one of description_vector.{vector,axis_vector} into a sparse matrix.

    Returns (matrix[n_items, vocab_size] L2-norm'd, has_vec[n_items] bool, vocab).
    vocab is the list of dict keys in column order for debugging.
    """
    cur.execute(
        f"SELECT anime_id, {column} FROM description_vector WHERE {column} IS NOT NULL"
    )
    rows_raw: list[tuple[int, dict]] = []
    vocab_set: set[str] = set()
    for aid, payload in cur.fetchall():
        idx = id_to_idx.get(int(aid))
        if idx is None:
            continue
        if isinstance(payload, str):
            payload = json.loads(payload)
        if not isinstance(payload, dict) or not payload:
            continue
        rows_raw.append((idx, payload))
        vocab_set.update(payload.keys())

    vocab = sorted(vocab_set)
    term_to_col = {t: j for j, t in enumerate(vocab)}

    n_items = len(id_to_idx)
    rows, cols, data = [], [], []
    has_vec = np.zeros(n_items, dtype=bool)
    for idx, payload in rows_raw:
        any_written = False
        for term, w in payload.items():
            if w is None:
                continue
            try:
                v = float(w)
            except (TypeError, ValueError):
                continue
            if not math.isfinite(v) or v == 0.0:
                continue
            rows.append(idx)
            cols.append(term_to_col[term])
            data.append(v)
            any_written = True
        if any_written:
            has_vec[idx] = True

    if not rows:
        raise RuntimeError(
            f"description_vector.{column} produced no rows — is the table populated?"
        )

    mat = sparse.csr_matrix(
        (data, (rows, cols)), shape=(n_items, len(vocab)), dtype=np.float32
    )
    # L2 normalize per row
    norms = np.sqrt(np.asarray(mat.multiply(mat).sum(axis=1)).ravel())
    norms[norms == 0] = 1.0
    inv = sparse.diags(1.0 / norms)
    mat = (inv @ mat).tocsr()
    print(
        f"[reviewnlp] {column}: {int(has_vec.sum())}/{n_items} anime, "
        f"vocab={len(vocab)}, nnz={mat.nnz}"
    )
    return mat, has_vec, vocab


def foldin_cosine(
    mat: sparse.csr_matrix,
    has_vec: np.ndarray,
    train_idxs: np.ndarray,
    train_scores: np.ndarray,
    candidates: np.ndarray,
) -> np.ndarray:
    """Score-weighted fold-in then cosine vs candidate rows."""
    n_cand = len(candidates)
    feat = np.zeros(n_cand, dtype=np.float32)

    mask = has_vec[train_idxs]
    if not mask.any():
        return feat
    sub_idxs = train_idxs[mask]
    sub_w = train_scores[mask].astype(np.float32)
    total_w = float(sub_w.sum())
    if total_w <= 0:
        return feat

    # (n_sub, vocab) with per-row weights
    sub_rows = mat[sub_idxs]
    weight_diag = sparse.diags(sub_w / total_w)
    user_vec = np.asarray((weight_diag @ sub_rows).sum(axis=0)).ravel()
    norm = float(np.linalg.norm(user_vec))
    if norm == 0:
        return feat
    user_vec = (user_vec / norm).astype(np.float32)

    cand_rows = mat[candidates]
    dots = np.asarray(cand_rows @ user_vec).ravel()
    dots[~has_vec[candidates]] = 0.0
    return dots.astype(np.float32)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--num-users", type=int, default=5000)
    ap.add_argument("--seed", type=int, default=42)
    ap.add_argument("--train-fraction", type=float, default=0.8)
    ap.add_argument("--ease-csv", default="output/ease_item_recommendations.csv")
    ap.add_argument("--output-dir", default="output_reviewnlp")
    ap.add_argument("--features", choices=["both", "desc", "axis"], default="both",
                    help="Which NLP features to emit (ablation)")
    args = ap.parse_args()

    if args.features == "both":
        extra_names = EXTRA_FEATURE_NAMES_BOTH
    elif args.features == "desc":
        extra_names = EXTRA_FEATURE_NAMES_DESC
    else:
        extra_names = EXTRA_FEATURE_NAMES_AXIS
    feature_names = base.FEATURE_NAMES + extra_names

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
        desc_mat, desc_has, _ = _load_jsonb_vectors(cur, "vector", id_to_idx)
        axis_mat, axis_has, _ = _load_jsonb_vectors(cur, "axis_vector", id_to_idx)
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

            extra_cols = []
            if args.features in ("both", "desc"):
                extra_cols.append(foldin_cosine(desc_mat, desc_has, train_idxs, train_scores, candidates)[:, None])
            if args.features in ("both", "axis"):
                extra_cols.append(foldin_cosine(axis_mat, axis_has, train_idxs, train_scores, candidates)[:, None])
            feats = np.concatenate([feats] + extra_cols, axis=1)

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
        json.dump({"features": feature_names}, f, indent=2)

    print(
        f"[done] {n_emitted} rows across {len(users)-skipped} users "
        f"(skipped={skipped}) in {time.time()-t0:.1f}s"
    )
    print(f"  train: {train_path}")
    print(f"  val:   {val_path}")
    print(f"  names: {names_path}")


if __name__ == "__main__":
    main()
