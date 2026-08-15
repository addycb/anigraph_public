"""Experimental variant: add a dense review-teacher feature to the LTR rows.

Adds one feature to the Phase 2 reranker dataset:
  16  review_teacher_cosine
      cosine between a user fold-in over exported review-teacher anime
      embeddings and the candidate anime's review-teacher embedding.

This is intentionally nondestructive:
- it writes to its own output dir (`output_reviewteacher` by default)
- it does not modify the existing review-NLP dataset builder
- it can be compared directly against the current `output_reviewnlp*` runs

Coverage: anime missing from the exported review-teacher artifact get zero for
this feature. Users whose train split has no covered anime also emit zero.

Usage:
  python build_ltr_dataset_reviewteacher.py
  python train_reranker.py \
      --train output_reviewteacher/ltr_train.svm \
      --val   output_reviewteacher/ltr_val.svm \
      --output output_reviewteacher/reranker.json \
      --meta   output_reviewteacher/reranker_meta.json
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
from db import connect


EXTRA_FEATURE_NAMES = ["review_teacher_cosine"]


def _l2_normalize_rows(mat: np.ndarray) -> np.ndarray:
    norms = np.linalg.norm(mat, axis=1, keepdims=True)
    norms[norms == 0] = 1.0
    return (mat / norms).astype(np.float32, copy=False)


def _load_teacher_embeddings(npz_path: str, id_to_idx: dict[int, int]) -> tuple[np.ndarray, np.ndarray]:
    """Load exported anime embeddings and align them to CF item order.

    Returns:
      aligned: float32 [n_items, dim]
      has_vec: bool    [n_items]
    """
    blob = np.load(npz_path)
    teacher_ids = np.asarray(blob["ids"], dtype=np.int64)
    teacher_emb = np.asarray(blob["emb"], dtype=np.float32)
    if teacher_emb.ndim != 2 or len(teacher_ids) != teacher_emb.shape[0]:
        raise RuntimeError(f"unexpected teacher artifact shape in {npz_path}")

    teacher_emb = _l2_normalize_rows(teacher_emb)
    n_items = len(id_to_idx)
    dim = int(teacher_emb.shape[1])
    aligned = np.zeros((n_items, dim), dtype=np.float32)
    has_vec = np.zeros(n_items, dtype=bool)

    hits = 0
    for aid, emb in zip(teacher_ids.tolist(), teacher_emb, strict=False):
        idx = id_to_idx.get(int(aid))
        if idx is None:
            continue
        aligned[idx] = emb
        has_vec[idx] = True
        hits += 1

    print(
        f"[reviewteacher] loaded {hits}/{n_items} aligned anime embeddings "
        f"from {npz_path} (dim={dim})"
    )
    return aligned, has_vec


def foldin_teacher_cosine(
    emb: np.ndarray,
    has_vec: np.ndarray,
    train_idxs: np.ndarray,
    train_scores: np.ndarray,
    candidates: np.ndarray,
) -> np.ndarray:
    """Score-weighted dense fold-in then cosine vs candidate teacher embeddings."""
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

    user_vec = (emb[sub_idxs] * (sub_w / total_w)[:, None]).sum(axis=0)
    norm = float(np.linalg.norm(user_vec))
    if norm == 0:
        return feat
    user_vec = (user_vec / norm).astype(np.float32, copy=False)

    feat = emb[candidates] @ user_vec
    feat = feat.astype(np.float32, copy=False)
    feat[~has_vec[candidates]] = 0.0
    return feat


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--num-users", type=int, default=5000)
    ap.add_argument("--seed", type=int, default=42)
    ap.add_argument("--train-fraction", type=float, default=0.8)
    ap.add_argument("--ease-csv", default="output/ease_item_recommendations.csv")
    ap.add_argument("--output-dir", default="output_reviewteacher")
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

            teacher_col = foldin_teacher_cosine(
                teacher_emb, teacher_has, train_idxs, train_scores, candidates
            )[:, None]
            feats = np.concatenate([feats, teacher_col], axis=1)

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
