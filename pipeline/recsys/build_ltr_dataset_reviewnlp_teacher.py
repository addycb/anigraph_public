"""Experimental variant: combine review-NLP and review-teacher LTR features.

Adds three semantic features on top of the base reranker features:
  16  desc_cosine
  17  axis_cosine
  18  review_teacher_cosine

This is the additive A/B path for testing whether the dense review-teacher
signal helps beyond the current sparse review-NLP recipe.
"""

from __future__ import annotations

import argparse
import json
import os
import sys
import time
from pathlib import Path

import numpy as np

import build_ltr_dataset as base
from build_ltr_dataset_reviewnlp import _load_jsonb_vectors, foldin_cosine
from build_ltr_dataset_reviewteacher import (
    EXTRA_FEATURE_NAMES as TEACHER_FEATURE_NAMES,
    _load_teacher_embeddings,
    foldin_teacher_cosine,
)
from db import connect


EXTRA_FEATURE_NAMES = ["desc_cosine", "axis_cosine"] + TEACHER_FEATURE_NAMES


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--num-users", type=int, default=5000)
    ap.add_argument("--seed", type=int, default=42)
    ap.add_argument("--train-fraction", type=float, default=0.8)
    ap.add_argument("--ease-csv", default="output/ease_item_recommendations.csv")
    ap.add_argument("--output-dir", default="output_reviewnlp_teacher")
    ap.add_argument(
        "--teacher-embeddings",
        default="../review_teacher/artifacts/anime_embeddings.npz",
        help="Path to review-teacher export npz (ids, emb).",
    )
    args = ap.parse_args()

    feature_names = base.FEATURE_NAMES + EXTRA_FEATURE_NAMES

    os.makedirs(args.output_dir, exist_ok=True)
    train_path = os.path.join(args.output_dir, "ltr_train.svm")
    val_path = os.path.join(args.output_dir, "ltr_val.svm")
    names_path = os.path.join(args.output_dir, "ltr_feature_names.json")

    teacher_path = Path(args.teacher_embeddings)
    if not teacher_path.is_absolute():
        teacher_path = (Path(__file__).resolve().parent / teacher_path).resolve()
    if not teacher_path.is_file():
        raise SystemExit(f"teacher embeddings not found: {teacher_path}")

    conn = connect()
    conn.set_session(readonly=True)
    with conn.cursor() as cur:
        anime_ids, item_embs, id_to_idx = base.load_item_embeddings(cur)
        pop = base.load_item_popularity(cur, id_to_idx)
        items = base.load_item_statics(cur, anime_ids, id_to_idx, pop, args.ease_csv)
        desc_mat, desc_has, _ = _load_jsonb_vectors(cur, "vector", id_to_idx)
        axis_mat, axis_has, _ = _load_jsonb_vectors(cur, "axis_vector", id_to_idx)
        teacher_emb, teacher_has = _load_teacher_embeddings(str(teacher_path), id_to_idx)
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
                u,
                train_idxs,
                train_scores,
                ho_idxs,
                ho_scores,
                item_embs,
                items,
                user_tag_vec,
                user_top10,
            )
            if len(labels) == 0:
                skipped += 1
                continue

            extra_cols = [
                foldin_cosine(desc_mat, desc_has, train_idxs, train_scores, candidates)[:, None],
                foldin_cosine(axis_mat, axis_has, train_idxs, train_scores, candidates)[:, None],
                foldin_teacher_cosine(teacher_emb, teacher_has, train_idxs, train_scores, candidates)[:, None],
            ]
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

    meta = {
        "features": feature_names,
        "teacher_embeddings": str(teacher_path),
    }
    with open(names_path, "w") as f:
        json.dump(meta, f, indent=2)

    print(
        f"[done] {n_emitted} rows across {len(users)-skipped} users "
        f"(skipped={skipped}) in {time.time()-t0:.1f}s"
    )
    print(f"  train: {train_path}")
    print(f"  val:   {val_path}")
    print(f"  names: {names_path}")


if __name__ == "__main__":
    main()
