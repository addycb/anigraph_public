"""
Export anilist_user_media interactions for UltraGCN training.

Queries the database, filters by activity thresholds, computes edge weights,
and outputs sparse interaction matrices + index mappings.

Preference and signal strength are separated:
  - Preference is binary: positive interaction or negative?
  - Weight reflects signal strength for BPR ranking (how strongly this
    should rank above negatives).  Scored items use score/100; unscored
    items use status-based defaults.
Scores below a per-format threshold are treated as negative preference
(moved to dropped matrix).  PLANNING status is excluded entirely.

Weight computation is pushed into SQL.  Rows are streamed into compact numpy
arrays.  Iterative k-core pruning runs on numpy with boolean masks.
"""

import os
import csv

import numpy as np
from scipy import sparse

from config import (
    MIN_USER_INTERACTIONS,
    MIN_ITEM_INTERACTIONS,
    MAX_USER_DENSITY_RATIO,
    OUTPUT_DIR,
)
from db import connect


# Negative-preference threshold per scoring format — scores at or below
# these values are treated as negative (moved to dropped matrix).
#   POINT_3:  33 = "dislike" (lowest of 3 options)
#   All others: 40 (≤4/10 in anime culture is clearly negative)
#
# Weight uses a shifted scale: (score - threshold) / (100 - threshold)
# so scores just above the threshold are weak positives (~0) and 100 → 1.0.
# Bonuses (favorite +0.2, repeat +0.1 * min(n,3)) are added, capped at 1.0.
# PAUSED and PLANNING statuses are excluded (ambiguous / no signal).


# ---------------------------------------------------------------------------
# SQL: preference + confidence, single-pass pre-filter
# ---------------------------------------------------------------------------

_POSITIVE_SQL = """
WITH scored AS (
    SELECT
        um.anilist_user_id,
        um.anilist_media_id,
        a.id                    AS anime_id,
        um.status,
        um.updated_at,
        um.score_normalized_100,
        COALESCE(au.score_format, 'POINT_10') AS score_format,
        COALESCE(um.repeat_count, 0) AS repeat_count,
        CASE WHEN f.anilist_media_id IS NOT NULL THEN TRUE ELSE FALSE END AS is_favorite,
        CASE
            WHEN COALESCE(au.score_format, 'POINT_10') = 'POINT_3' THEN 33
            ELSE 40
        END AS neg_threshold
    FROM anilist_user_media um
    JOIN anime a ON a.anilist_id = um.anilist_media_id
    JOIN anilist_users au ON au.anilist_user_id = um.anilist_user_id
    LEFT JOIN anilist_user_favorites f
        ON  f.anilist_user_id  = um.anilist_user_id
        AND f.anilist_media_id = um.anilist_media_id
        AND f.media_type       = 'ANIME'
    WHERE um.media_type = 'ANIME'
      AND um.status IN ('COMPLETED', 'CURRENT', 'REPEATING')
      AND NOT um.private
),
-- Users who gave 10+ scored anime all the same score (no ranking info)
flat_raters AS (
    SELECT anilist_user_id
    FROM scored
    WHERE score_normalized_100 > 0
    GROUP BY 1
    HAVING COUNT(*) >= 10 AND COUNT(DISTINCT score_normalized_100) = 1
),
-- Filter out negative-preference scores (moved to dropped query)
positive AS (
    SELECT *
    FROM scored
    WHERE NOT (score_normalized_100 > 0 AND score_normalized_100 <= neg_threshold)
),
-- Compute weight (signal strength for BPR ranking).
-- Scored items: shifted scale (score - threshold) / (100 - threshold) so
-- near-threshold scores are weak positives and 100 maps to 1.0.
-- Unscored/flat-rater items: status-based weight reflects engagement level.
-- Capped at 1.0 after bonuses.
weighted AS (
    SELECT
        p.anilist_user_id,
        p.anilist_media_id,
        p.anime_id,
        p.updated_at,
        LEAST(
            CASE
                WHEN p.score_normalized_100 > 0 AND fr.anilist_user_id IS NULL
                    THEN (p.score_normalized_100 - p.neg_threshold)::float
                         / (100.0 - p.neg_threshold)
                ELSE
                    CASE p.status
                        WHEN 'REPEATING' THEN 0.8
                        WHEN 'COMPLETED' THEN 0.5
                        WHEN 'CURRENT'   THEN 0.4
                        ELSE 0.3
                    END
            END
            + CASE WHEN p.is_favorite THEN 0.2 ELSE 0 END
            + 0.1 * LEAST(p.repeat_count, 3),
            1.0
        ) AS weight
    FROM positive p
    LEFT JOIN flat_raters fr USING (anilist_user_id)
),
active_users AS (
    SELECT anilist_user_id
    FROM weighted
    GROUP BY 1
    HAVING COUNT(*) >= %s
),
active_items AS (
    SELECT anime_id
    FROM weighted
    GROUP BY 1
    HAVING COUNT(*) >= %s
)
SELECT w.anilist_user_id,
       w.anilist_media_id,
       w.anime_id,
       w.weight
FROM weighted w
JOIN active_users au USING (anilist_user_id)
JOIN active_items ai USING (anime_id)
ORDER BY w.anilist_user_id, w.updated_at ASC
"""

_DROPPED_SQL = """
SELECT um.anilist_user_id, a.id AS anime_id
FROM anilist_user_media um
JOIN anime a ON a.anilist_id = um.anilist_media_id
JOIN anilist_users au ON au.anilist_user_id = um.anilist_user_id
WHERE um.media_type = 'ANIME'
  AND NOT um.private
  AND (
    -- Explicitly dropped
    um.status = 'DROPPED'
    -- Or scored below threshold (negative preference regardless of status)
    OR (
      um.score_normalized_100 > 0
      AND um.status IN ('COMPLETED', 'CURRENT', 'REPEATING')
      AND (
        (COALESCE(au.score_format, 'POINT_10') = 'POINT_3' AND um.score_normalized_100 <= 33)
        OR (COALESCE(au.score_format, 'POINT_10') != 'POINT_3' AND um.score_normalized_100 <= 40)
      )
    )
  )
"""

# ---------------------------------------------------------------------------
# Streaming helpers
# ---------------------------------------------------------------------------
_CURSOR_BATCH = 50_000


def _iter_server_cursor(conn, name, sql, params=None):
    """Yield rows from a named (server-side) cursor in batches."""
    cur = conn.cursor(name=name)
    cur.itersize = _CURSOR_BATCH
    cur.execute(sql, params)
    while True:
        rows = cur.fetchmany(_CURSOR_BATCH)
        if not rows:
            break
        yield from rows
    cur.close()


# ---------------------------------------------------------------------------
# Chunked numpy ingestion
# ---------------------------------------------------------------------------
_CHUNK = 1_000_000  # rows per numpy chunk


def _stream_to_arrays(conn):
    """Stream positive interactions into compact numpy arrays.

    Returns (user_ids, media_ids, anime_ids, weights) as numpy arrays,
    plus the media_to_anime and anime_to_media dicts.
    """
    uid_chunks = []
    mid_chunks = []
    aid_chunks = []
    w_chunks = []

    buf_uid = np.empty(_CHUNK, dtype=np.int64)
    buf_mid = np.empty(_CHUNK, dtype=np.int64)
    buf_aid = np.empty(_CHUNK, dtype=np.int32)
    buf_w = np.empty(_CHUNK, dtype=np.float32)
    pos = 0
    total = 0

    for row in _iter_server_cursor(
        conn, "pos_cursor", _POSITIVE_SQL,
        (MIN_USER_INTERACTIONS, MIN_ITEM_INTERACTIONS),
    ):
        buf_uid[pos] = row[0]
        buf_mid[pos] = row[1]
        buf_aid[pos] = row[2]
        buf_w[pos] = row[3]
        pos += 1

        if pos == _CHUNK:
            uid_chunks.append(buf_uid[:pos].copy())
            mid_chunks.append(buf_mid[:pos].copy())
            aid_chunks.append(buf_aid[:pos].copy())
            w_chunks.append(buf_w[:pos].copy())
            total += pos
            pos = 0
            print(f"\r  Streamed {total:,} rows...", end="", flush=True)

    # Flush remaining
    if pos > 0:
        uid_chunks.append(buf_uid[:pos].copy())
        mid_chunks.append(buf_mid[:pos].copy())
        aid_chunks.append(buf_aid[:pos].copy())
        w_chunks.append(buf_w[:pos].copy())
        total += pos

    print(f"\r  Streamed {total:,} rows total.")

    if total == 0:
        return (np.array([], dtype=np.int64),
                np.array([], dtype=np.int64),
                np.array([], dtype=np.int32),
                np.array([], dtype=np.float32),
                {}, {})

    user_ids = np.concatenate(uid_chunks)
    media_ids = np.concatenate(mid_chunks)
    anime_ids = np.concatenate(aid_chunks)
    weights = np.concatenate(w_chunks)

    # Free chunk lists
    del uid_chunks, mid_chunks, aid_chunks, w_chunks

    # Build ID mappings from the arrays
    media_to_anime = {}
    anime_to_media = {}
    for i in range(len(media_ids)):
        m, a = int(media_ids[i]), int(anime_ids[i])
        media_to_anime[m] = a
        anime_to_media[a] = m

    return user_ids, media_ids, anime_ids, weights, media_to_anime, anime_to_media


# ---------------------------------------------------------------------------
# K-core pruning on numpy arrays
# ---------------------------------------------------------------------------

def _kcore_mask(user_ids, anime_ids, min_user, min_item):
    """Iterative k-core pruning using boolean masks on numpy arrays.

    Fully vectorized: np.unique for counting, bool indexing for filtering.
    Returns a boolean mask over the input arrays indicating surviving edges.
    """
    mask = np.ones(len(user_ids), dtype=bool)

    iteration = 0
    while True:
        prev_count = mask.sum()

        # Get surviving edges
        m_uids = user_ids[mask]
        m_aids = anime_ids[mask]

        # Count per user/item using np.unique (avoids Python-level iteration)
        u_unique, u_inv, u_counts = np.unique(m_uids, return_inverse=True, return_counts=True)
        i_unique, i_inv, i_counts = np.unique(m_aids, return_inverse=True, return_counts=True)

        # Which surviving edges have both user and item meeting thresholds?
        edge_ok = (u_counts[u_inv] >= min_user) & (i_counts[i_inv] >= min_item)

        # Write back into full mask
        new_mask = np.zeros_like(mask)
        new_mask[mask] = edge_ok
        mask = new_mask

        removed = prev_count - mask.sum()
        iteration += 1
        print(f"    k-core iteration {iteration}: {mask.sum():,} edges ({removed:,} removed)")

        if removed == 0:
            break

    return mask


# ---------------------------------------------------------------------------
# Export
# ---------------------------------------------------------------------------

def export():
    conn = connect()

    # ------------------------------------------------------------------
    # 1. Positive interactions (streamed into numpy arrays)
    # ------------------------------------------------------------------
    print("Querying positive interactions (server-side)...")

    user_ids, media_ids, anime_ids, weights, media_to_anime, anime_to_media = \
        _stream_to_arrays(conn)

    print(f"  Positive interactions: {len(user_ids):,}")

    if len(user_ids) == 0:
        print("  No interactions found. Exiting.")
        conn.close()
        return {"num_users": 0, "num_items": 0, "num_interactions": 0}

    # Optional strict-eval hook. Defaults to off, so normal exports are unchanged.
    # The CSV is produced by create_no_leak_split_manifest.py and contains
    # (anilist_user_id, anime_id) pairs that must not enter CF training.
    exclude_path = os.getenv("RECSYS_EXCLUDE_INTERACTIONS_CSV", "").strip()
    if exclude_path:
        excluded = set()
        with open(exclude_path, newline="") as f:
            reader = csv.DictReader(f)
            for row in reader:
                excluded.add((int(row["anilist_user_id"]), int(row["anime_id"])))
        if excluded:
            keep = np.fromiter(
                ((int(u), int(a)) not in excluded for u, a in zip(user_ids, anime_ids)),
                dtype=bool,
                count=len(user_ids),
            )
            removed = int((~keep).sum())
            user_ids = user_ids[keep]
            media_ids = media_ids[keep]
            anime_ids = anime_ids[keep]
            weights = weights[keep]
            print(f"  Excluded {removed:,} held-out interactions from {exclude_path}")

    # Iterative k-core pruning
    mask = _kcore_mask(user_ids, anime_ids, MIN_USER_INTERACTIONS, MIN_ITEM_INTERACTIONS)

    user_ids = user_ids[mask]
    anime_ids = anime_ids[mask]
    weights = weights[mask]
    # media_ids no longer needed after this point
    del media_ids

    unique_users = np.unique(user_ids)
    unique_items = np.unique(anime_ids)

    print(f"  After k-core: {len(user_ids):,} interactions, "
          f"{len(unique_users):,} users, {len(unique_items):,} items")

    # Cap user density (drop cataloger/scraper accounts).
    if MAX_USER_DENSITY_RATIO > 0:
        n_items = len(unique_items)
        cap = int(n_items * MAX_USER_DENSITY_RATIO)
        u_unique, u_counts = np.unique(user_ids, return_counts=True)
        dense_users = set(u_unique[u_counts > cap].tolist())
        if dense_users:
            keep = np.fromiter(
                (int(u) not in dense_users for u in user_ids),
                dtype=bool,
                count=len(user_ids),
            )
            removed = int((~keep).sum())
            user_ids = user_ids[keep]
            anime_ids = anime_ids[keep]
            weights = weights[keep]
            unique_users = np.unique(user_ids)
            unique_items = np.unique(anime_ids)
            print(
                f"  Density cap: dropped {len(dense_users)} users "
                f"(>{cap} items each), removed {removed:,} interactions; "
                f"now {len(user_ids):,} interactions, {len(unique_users):,} users, "
                f"{len(unique_items):,} items"
            )
        else:
            print(f"  Density cap ({cap} items): no users exceeded threshold")

    # Build dense index mappings
    user_to_idx = {int(uid): idx for idx, uid in enumerate(sorted(unique_users))}
    item_to_idx = {int(aid): idx for idx, aid in enumerate(sorted(unique_items))}

    # Map to dense indices and build sparse matrix
    dense_rows = np.array([user_to_idx[int(u)] for u in user_ids], dtype=np.int32)
    dense_cols = np.array([item_to_idx[int(a)] for a in anime_ids], dtype=np.int32)

    interactions = sparse.coo_matrix(
        (weights, (dense_rows, dense_cols)),
        shape=(len(unique_users), len(unique_items)),
    )

    # Item popularity (before freeing dense arrays)
    item_pop = np.zeros(len(unique_items), dtype=np.int32)
    for c in dense_cols:
        item_pop[c] += 1

    # Free large arrays
    del user_ids, anime_ids, weights, dense_rows, dense_cols, mask

    # ------------------------------------------------------------------
    # 2. Dropped items — hard negatives (streamed)
    # ------------------------------------------------------------------
    print("Querying dropped interactions (server-side)...")

    drop_rows, drop_cols = [], []
    for row in _iter_server_cursor(conn, "drop_cursor", _DROPPED_SQL):
        uid, anime_id = row
        uidx = user_to_idx.get(uid)
        iidx = item_to_idx.get(anime_id)
        if uidx is not None and iidx is not None:
            drop_rows.append(uidx)
            drop_cols.append(iidx)

    dropped_mat = sparse.coo_matrix(
        (np.ones(len(drop_rows), dtype=np.float32),
         (np.array(drop_rows), np.array(drop_cols))),
        shape=(len(unique_users), len(unique_items)),
    ) if drop_rows else sparse.coo_matrix(
        (len(unique_users), len(unique_items)), dtype=np.float32,
    )
    print(f"  Dropped edges: {dropped_mat.nnz}")

    conn.close()

    # ------------------------------------------------------------------
    # 4. Write outputs
    # ------------------------------------------------------------------
    os.makedirs(OUTPUT_DIR, exist_ok=True)

    sparse.save_npz(os.path.join(OUTPUT_DIR, "interactions.npz"), interactions)
    sparse.save_npz(os.path.join(OUTPUT_DIR, "dropped.npz"), dropped_mat)


    sorted_users = sorted(user_to_idx.items(), key=lambda x: x[1])
    with open(os.path.join(OUTPUT_DIR, "user_index.csv"), "w", newline="") as f:
        w = csv.writer(f)
        w.writerow(["anilist_user_id", "train_idx"])
        for uid, idx in sorted_users:
            w.writerow([uid, idx])

    sorted_items = sorted(item_to_idx.items(), key=lambda x: x[1])
    with open(os.path.join(OUTPUT_DIR, "item_index.csv"), "w", newline="") as f:
        w = csv.writer(f)
        w.writerow(["anilist_media_id", "anime_id", "train_idx"])
        for anime_id, idx in sorted_items:
            media_id = anime_to_media.get(anime_id, "")
            w.writerow([media_id, anime_id, idx])

    np.save(os.path.join(OUTPUT_DIR, "item_popularity.npy"), item_pop)

    num_users = len(unique_users)
    num_items = len(unique_items)

    print(f"\nExport complete -> {OUTPUT_DIR}/")
    print(f"  interactions.npz: {interactions.nnz} edges")
    print(f"  dropped.npz: {dropped_mat.nnz} edges")
    print(f"  user_index.csv: {num_users} users")
    print(f"  item_index.csv: {num_items} items")

    return {
        "num_users": num_users,
        "num_items": num_items,
        "num_interactions": interactions.nnz,
    }


if __name__ == "__main__":
    export()
