"""Create a strict per-user LTR split manifest and CF-exclusion list.

The manifest defines three disjoint LTR user partitions. For every selected
user, the profile/train prefix is used for fold-in; the label suffix is held out
for LTR labels. The held-out label interactions are also written to
cf_exclude_interactions.csv so a later CF export/training run can remove them
from the interaction matrix before XSimGCL sees them.

This script only reads Postgres and writes a new output directory.
"""

from __future__ import annotations

import argparse
import csv
import json
import os
from pathlib import Path

import numpy as np

from db import connect
from eval_reranker import (
    HOLDOUT_FRACTION,
    MAX_SCORE,
    MIN_QUALIFYING,
    MIN_SCORE,
    QUALIFYING_STATUSES,
    TEMPORAL_COVERAGE_MIN,
    load_item_embeddings,
)


def split_rows(rows: list[dict], rng: np.random.Generator, holdout_fraction: float) -> tuple[list[dict], list[dict], str]:
    n = len(rows)
    n_holdout = min(n - 1, max(1, int(round(n * holdout_fraction))))
    coverage = sum(1 for r in rows if r["updated_at"] > 0) / n
    if coverage >= TEMPORAL_COVERAGE_MIN:
        ordered = sorted(rows, key=lambda r: r["updated_at"])
        return ordered[:-n_holdout], ordered[-n_holdout:], "temporal"
    idx = np.arange(n)
    holdout_idx = set(rng.choice(idx, size=n_holdout, replace=False).tolist())
    profile = [r for i, r in enumerate(rows) if i not in holdout_idx]
    labels = [r for i, r in enumerate(rows) if i in holdout_idx]
    return profile, labels, "random"


def main() -> None:
    ap = argparse.ArgumentParser()
    ap.add_argument("--num-users", type=int, default=10000)
    ap.add_argument("--seed", type=int, default=20260420)
    ap.add_argument("--min-qualifying", type=int, default=MIN_QUALIFYING)
    ap.add_argument("--holdout-fraction", type=float, default=HOLDOUT_FRACTION)
    ap.add_argument("--train-user-fraction", type=float, default=0.80)
    ap.add_argument("--val-user-fraction", type=float, default=0.10)
    ap.add_argument("--output-dir", default="output_strict_split")
    args = ap.parse_args()

    out_dir = Path(args.output_dir)
    out_dir.mkdir(parents=True, exist_ok=True)

    conn = connect()
    conn.set_session(readonly=True)
    with conn.cursor() as cur:
        _anime_ids, _item_embs, id_to_idx = load_item_embeddings(cur)
        cur.execute(
            """
            SELECT anilist_user_id
            FROM user_tag_profile
            ORDER BY md5(anilist_user_id::text || %s)
            LIMIT %s
            """,
            (str(args.seed), max(args.num_users * 4, args.num_users + 1000)),
        )
        candidate_user_ids = [int(r[0]) for r in cur.fetchall()]
        cur.execute(
            """
            SELECT aum.anilist_user_id, ci.anime_id, aum.score_normalized_100,
                   COALESCE(aum.updated_at, 0)
            FROM anilist_user_media aum
            JOIN cf_item_index ci ON ci.anilist_media_id = aum.anilist_media_id
            WHERE aum.media_type = 'ANIME' AND NOT aum.private
              AND aum.status = ANY(%s)
              AND aum.score_normalized_100 BETWEEN %s AND %s
              AND ci.anime_id IS NOT NULL
              AND aum.anilist_user_id = ANY(%s)
            ORDER BY aum.anilist_user_id, aum.anilist_media_id
            """,
            (list(QUALIFYING_STATUSES), MIN_SCORE, MAX_SCORE, candidate_user_ids),
        )
        by_user: dict[int, list[dict]] = {}
        for uid, aid, score, updated_at in cur.fetchall():
            if int(aid) not in id_to_idx:
                continue
            by_user.setdefault(int(uid), []).append({
                "anime_id": int(aid),
                "score": float(score),
                "updated_at": int(updated_at),
            })
    conn.close()

    eligible = sorted(uid for uid, rows in by_user.items() if len(rows) >= args.min_qualifying)
    rng = np.random.default_rng(args.seed)
    if len(eligible) > args.num_users:
        eligible = sorted(rng.choice(eligible, size=args.num_users, replace=False).tolist())

    shuffled = np.array(eligible, dtype=np.int64)
    rng.shuffle(shuffled)
    n_train = int(len(shuffled) * args.train_user_fraction)
    n_val = int(len(shuffled) * args.val_user_fraction)
    partitions = {}
    for uid in shuffled[:n_train].tolist():
        partitions[int(uid)] = "train"
    for uid in shuffled[n_train:n_train + n_val].tolist():
        partitions[int(uid)] = "val"
    for uid in shuffled[n_train + n_val:].tolist():
        partitions[int(uid)] = "test"

    manifest_path = out_dir / "ltr_split_manifest.jsonl"
    exclude_path = out_dir / "cf_exclude_interactions.csv"
    meta = {
        "num_users_requested": args.num_users,
        "num_users": len(eligible),
        "seed": args.seed,
        "min_qualifying": args.min_qualifying,
        "holdout_fraction": args.holdout_fraction,
        "train_user_fraction": args.train_user_fraction,
        "val_user_fraction": args.val_user_fraction,
        "temporal_coverage_min": TEMPORAL_COVERAGE_MIN,
        "partition_counts": {"train": 0, "val": 0, "test": 0},
        "split_mode_counts": {"temporal": 0, "random": 0},
        "heldout_interactions": 0,
    }

    with manifest_path.open("w") as mf, exclude_path.open("w", newline="") as ef:
        ew = csv.writer(ef)
        ew.writerow(["anilist_user_id", "anime_id"])
        for uid in eligible:
            profile, labels, mode = split_rows(by_user[uid], rng, args.holdout_fraction)
            partition = partitions[uid]
            meta["partition_counts"][partition] += 1
            meta["split_mode_counts"][mode] += 1
            meta["heldout_interactions"] += len(labels)
            for row in labels:
                ew.writerow([uid, row["anime_id"]])
            mf.write(json.dumps({
                "anilist_user_id": uid,
                "partition": partition,
                "split_mode": mode,
                "profile": profile,
                "labels": labels,
            }))
            mf.write("\n")

    meta_path = out_dir / "manifest_meta.json"
    with meta_path.open("w") as f:
        json.dump(meta, f, indent=2)

    print(f"[done] wrote {manifest_path}")
    print(f"[done] wrote {exclude_path}")
    print(f"[done] wrote {meta_path}")
    print(json.dumps(meta, indent=2))


if __name__ == "__main__":
    main()
