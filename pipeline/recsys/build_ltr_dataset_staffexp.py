"""Experimental variant of build_ltr_dataset.py that only changes how
`staff_weighted_overlap` (feature 7) is computed.

Everything else — CF fold-in, EASE, tags, studios, labels, split, output
format — is delegated to build_ltr_dataset so the two pipelines stay in
lockstep. This file rebuilds `ItemStatics.staff_matrix` under one of:

  baseline  : same as production (all roles, weight from DB, L1-norm rows)
  roles     : keep only rows whose role array intersects --staff-roles,
              then L1-norm the remaining nonzero rows
  idf       : baseline + column-wise divide by log(1 + staff_frequency)
              where staff_frequency = number of anime crediting that staff
  roles_idf : roles filter, then idf column scaling

Writes to --output-dir (default: output_staffexp/<variant>/), never
touches output/reranker.json.

Usage:
  # Baseline sanity check (should match production metrics)
  python build_ltr_dataset_staffexp.py --variant baseline \
      --output-dir output_staffexp/baseline

  # Role-filtered (high-signal credits only)
  python build_ltr_dataset_staffexp.py --variant roles \
      --output-dir output_staffexp/roles

  # IDF-downweighted staff
  python build_ltr_dataset_staffexp.py --variant idf \
      --output-dir output_staffexp/idf

Then train + eval:
  python train_reranker.py \
      --train output_staffexp/roles/ltr_train.svm \
      --val   output_staffexp/roles/ltr_val.svm \
      --output output_staffexp/roles/reranker.json \
      --meta   output_staffexp/roles/reranker_meta.json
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


# AniList role strings that correlate most with "creative fingerprint".
# See anime_staff.role (text[]). Matching is case-insensitive substring.
DEFAULT_HIGH_SIGNAL_ROLES = [
    "Director",
    "Series Composition",
    "Original Creator",
    "Original Story",
    "Character Design",
    "Music",
    "Chief Animation Director",
    "Sound Director",
    "Storyboard",
]


def _rebuild_staff_matrix(
    cur,
    id_to_idx: dict[int, int],
    n_items: int,
    variant: str,
    role_filters: list[str],
) -> sparse.csr_matrix:
    """Re-query anime_staff with role and rebuild staff_matrix under variant."""
    cur.execute(
        "SELECT anime_id, staff_id, COALESCE(weight, 1.0), role "
        "FROM anime_staff WHERE anime_id = ANY(%s)",
        (list(id_to_idx.keys()),),
    )

    role_needles = [r.lower() for r in role_filters]

    def role_matches(role_arr) -> bool:
        if not role_arr:
            return False
        for r in role_arr:
            if r is None:
                continue
            rl = r.lower()
            for needle in role_needles:
                if needle in rl:
                    return True
        return False

    apply_role_filter = variant in ("roles", "roles_idf")

    rows, cols, data = [], [], []
    max_staff_id = 0
    kept = 0
    dropped = 0
    for aid, sid, w, role_arr in cur.fetchall():
        idx = id_to_idx.get(int(aid))
        if idx is None:
            continue
        if apply_role_filter and not role_matches(role_arr):
            dropped += 1
            continue
        kept += 1
        sid_i = int(sid)
        max_staff_id = max(max_staff_id, sid_i)
        rows.append(idx)
        cols.append(sid_i)
        data.append(float(w))

    if kept == 0:
        raise RuntimeError(
            f"variant={variant}: role filter removed all rows. "
            f"Check --staff-roles against anime_staff.role values."
        )

    print(
        f"[staffexp] variant={variant} kept={kept} dropped={dropped} "
        f"staff_space={max_staff_id + 1}"
    )

    staff_matrix = sparse.csr_matrix(
        (data, (rows, cols)),
        shape=(n_items, max_staff_id + 1),
        dtype=np.float32,
    )

    # IDF column scaling: downweight prolific staff
    if variant in ("idf", "roles_idf"):
        # staff_frequency = number of anime crediting that staff (post-filter)
        binary = staff_matrix.copy()
        binary.data = np.ones_like(binary.data)
        freq = np.asarray(binary.sum(axis=0)).ravel()  # (n_staff,)
        idf = 1.0 / np.log1p(np.maximum(freq, 1.0))
        idf = idf.astype(np.float32)
        staff_matrix = staff_matrix.multiply(idf).tocsr()
        print(
            f"[staffexp] idf applied: freq range=[{int(freq.min())},{int(freq.max())}]"
        )

    # L1-normalize rows (same as production) so the feature stays bounded ~[0,1]
    row_sums = np.asarray(staff_matrix.sum(axis=1)).ravel()
    row_sums[row_sums == 0] = 1.0
    inv = sparse.diags(1.0 / row_sums)
    staff_matrix = (inv @ staff_matrix).tocsr()
    print(f"[staffexp] final staff_matrix: {n_items}x{staff_matrix.shape[1]} nnz={staff_matrix.nnz}")
    return staff_matrix


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--num-users", type=int, default=5000)
    ap.add_argument("--seed", type=int, default=42)
    ap.add_argument("--train-fraction", type=float, default=0.8)
    ap.add_argument("--ease-csv", default="output/ease_item_recommendations.csv")
    ap.add_argument(
        "--variant",
        choices=["baseline", "roles", "idf", "roles_idf"],
        default="baseline",
    )
    ap.add_argument(
        "--staff-roles",
        default=",".join(DEFAULT_HIGH_SIGNAL_ROLES),
        help="Comma-separated role substrings (case-insensitive) to keep when variant uses roles filter.",
    )
    ap.add_argument("--output-dir", default=None)
    args = ap.parse_args()

    output_dir = args.output_dir or f"output_staffexp/{args.variant}"
    os.makedirs(output_dir, exist_ok=True)
    train_path = os.path.join(output_dir, "ltr_train.svm")
    val_path = os.path.join(output_dir, "ltr_val.svm")
    names_path = os.path.join(output_dir, "ltr_feature_names.json")
    config_path = os.path.join(output_dir, "staffexp_config.json")

    role_filters = [r.strip() for r in args.staff_roles.split(",") if r.strip()]

    print(f"[staffexp] variant={args.variant} output_dir={output_dir}")
    if args.variant in ("roles", "roles_idf"):
        print(f"[staffexp] role filter: {role_filters}")

    conn = connect()
    conn.set_session(readonly=True)
    with conn.cursor() as cur:
        anime_ids, item_embs, id_to_idx = base.load_item_embeddings(cur)
        pop = base.load_item_popularity(cur, id_to_idx)
        items = base.load_item_statics(cur, anime_ids, id_to_idx, pop, args.ease_csv)

        # The only experimental change: swap staff_matrix in place.
        if args.variant != "baseline":
            items.staff_matrix = _rebuild_staff_matrix(
                cur, id_to_idx, len(anime_ids), args.variant, role_filters
            )
        else:
            print("[staffexp] variant=baseline: reusing production staff_matrix")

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

            labels, qid, feats, _candidates = base.compute_features_for_user(
                u, train_idxs, train_scores, ho_idxs, ho_scores,
                item_embs, items, user_tag_vec, user_top10,
            )
            if len(labels) == 0:
                skipped += 1
                continue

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
        json.dump({"features": base.FEATURE_NAMES}, f, indent=2)

    with open(config_path, "w") as f:
        json.dump(
            {
                "variant": args.variant,
                "staff_roles": role_filters if args.variant in ("roles", "roles_idf") else None,
                "num_users": args.num_users,
                "seed": args.seed,
                "train_fraction": args.train_fraction,
            },
            f,
            indent=2,
        )

    print(
        f"[done] {n_emitted} rows across {len(users)-skipped} users "
        f"(skipped={skipped}) in {time.time()-t0:.1f}s"
    )
    print(f"  train:  {train_path}")
    print(f"  val:    {val_path}")
    print(f"  names:  {names_path}")
    print(f"  config: {config_path}")


if __name__ == "__main__":
    main()
