"""Phase 1: build anime_tag_vector and user_tag_profile.

anime_tag_vector: one row per anime with an L2-normalized JSONB {tag_id: rank/100}.
user_tag_profile: one row per AniList user with an L2-normalized JSONB {tag_id:
    sum over scored anime of (score-50)/50 * (rank/100)}. Built only from
    COMPLETED/CURRENT/REPEATING entries with score 60-100.

Run: python build_tag_vectors.py [--anime] [--users] [--min-scored N]
"""

import argparse
import json
import math
import time
from collections import defaultdict

import psycopg2.extras

from db import connect


ANIME_BATCH_UPSERT = """
INSERT INTO anime_tag_vector (anime_id, tag_vec)
VALUES %s
ON CONFLICT (anime_id) DO UPDATE
  SET tag_vec = EXCLUDED.tag_vec, updated_at = CURRENT_TIMESTAMP
"""

USER_BATCH_UPSERT = """
INSERT INTO user_tag_profile (anilist_user_id, tag_vec, scored_entries)
VALUES %s
ON CONFLICT (anilist_user_id) DO UPDATE
  SET tag_vec = EXCLUDED.tag_vec,
      scored_entries = EXCLUDED.scored_entries,
      updated_at = CURRENT_TIMESTAMP
"""


def _l2_normalize(weights: dict[int, float]) -> dict[int, float]:
    norm = math.sqrt(sum(v * v for v in weights.values()))
    if norm == 0:
        return {}
    return {k: v / norm for k, v in weights.items()}


def build_anime_tag_vectors(conn, write_conn, batch_size: int = 2000) -> int:
    cur = conn.cursor(name="anime_tag_cur")
    cur.itersize = 50000
    cur.execute(
        "SELECT anime_id, tag_id, rank FROM anime_tag "
        "WHERE rank IS NOT NULL AND rank > 0 ORDER BY anime_id"
    )

    written = 0
    current_anime: int | None = None
    current_weights: dict[int, float] = {}
    pending: list[tuple[int, str]] = []
    write_cur = write_conn.cursor()

    def flush():
        nonlocal pending
        if not pending:
            return
        psycopg2.extras.execute_values(write_cur, ANIME_BATCH_UPSERT, pending)
        write_conn.commit()
        pending = []

    for anime_id, tag_id, rank in cur:
        if anime_id != current_anime:
            if current_anime is not None and current_weights:
                vec = _l2_normalize(current_weights)
                if vec:
                    pending.append((current_anime, json.dumps(vec)))
                    written += 1
                    if len(pending) >= batch_size:
                        flush()
            current_anime = anime_id
            current_weights = {}
        current_weights[tag_id] = rank / 100.0

    if current_anime is not None and current_weights:
        vec = _l2_normalize(current_weights)
        if vec:
            pending.append((current_anime, json.dumps(vec)))
            written += 1
    flush()
    cur.close()
    write_cur.close()
    return written


def build_user_tag_profiles(conn, write_conn, min_scored: int = 5, n_buckets: int = 32) -> int:
    """Aggregate + normalize per user_id hash bucket so progress is observable.

    Each bucket is processed as one INSERT ... SELECT directly into
    user_tag_profile. Progress = buckets done. work_mem per bucket is modest
    since each bucket handles ~1/n_buckets of the data.
    """
    bucket_sql = """
    INSERT INTO user_tag_profile (anilist_user_id, tag_vec, scored_entries)
    WITH qualifying AS (
      SELECT um.anilist_user_id,
             a.id AS anime_id,
             (GREATEST(um.score_normalized_100 - 50, 0) / 50.0)::real AS user_w
      FROM anilist_user_media um
      JOIN anime a ON a.anilist_id = um.anilist_media_id
      WHERE um.media_type = 'ANIME'
        AND um.status IN ('COMPLETED','CURRENT','REPEATING')
        AND um.score_normalized_100 BETWEEN 60 AND 100
        AND um.anilist_user_id >= %s AND um.anilist_user_id < %s
    ),
    user_counts AS (
      SELECT anilist_user_id, COUNT(DISTINCT anime_id) AS n
      FROM qualifying
      GROUP BY anilist_user_id
      HAVING COUNT(DISTINCT anime_id) >= %s
    ),
    raw AS (
      SELECT q.anilist_user_id, at.tag_id,
             SUM(q.user_w * (at.rank / 100.0))::double precision AS w
      FROM qualifying q
      JOIN user_counts u USING (anilist_user_id)
      JOIN anime_tag at ON at.anime_id = q.anime_id
      WHERE at.rank IS NOT NULL AND at.rank > 0
      GROUP BY q.anilist_user_id, at.tag_id
    ),
    norms AS (
      SELECT anilist_user_id, sqrt(SUM(w*w)) AS nrm
      FROM raw
      GROUP BY anilist_user_id
    )
    SELECT r.anilist_user_id,
           jsonb_object_agg(r.tag_id::text, (r.w / n.nrm)::real)::jsonb AS tag_vec,
           u.n AS scored_entries
    FROM raw r
    JOIN norms n USING (anilist_user_id)
    JOIN user_counts u USING (anilist_user_id)
    WHERE n.nrm > 0
    GROUP BY r.anilist_user_id, u.n
    ON CONFLICT (anilist_user_id) DO UPDATE
      SET tag_vec = EXCLUDED.tag_vec,
          scored_entries = EXCLUDED.scored_entries,
          updated_at = CURRENT_TIMESTAMP;
    """
    cur = write_conn.cursor()
    t0 = time.time()
    print(f"  [users] tuning session; processing {n_buckets} buckets...", flush=True)
    cur.execute("SET work_mem = '2GB'")
    cur.execute("SET temp_buffers = '512MB'")
    cur.execute("SET max_parallel_workers_per_gather = 2")

    cur.execute("SELECT COALESCE(MIN(anilist_user_id),0), COALESCE(MAX(anilist_user_id),0)+1 FROM anilist_user_media WHERE media_type='ANIME'")
    lo, hi = cur.fetchone()
    span = max(hi - lo, 1)
    step = (span + n_buckets - 1) // n_buckets
    print(f"  [users] id range [{lo}, {hi}) split into {n_buckets} buckets of ~{step} ids", flush=True)

    total = 0
    for b in range(n_buckets):
        tb = time.time()
        b_lo = lo + b * step
        b_hi = hi if b == n_buckets - 1 else (b_lo + step)
        cur.execute(bucket_sql, (b_lo, b_hi, min_scored))
        write_conn.commit()
        cur.execute("SELECT count(*) FROM user_tag_profile")
        (so_far,) = cur.fetchone()
        elapsed = time.time() - t0
        eta = elapsed / (b + 1) * (n_buckets - b - 1)
        print(
            f"  [users] bucket {b+1}/{n_buckets} done in {time.time()-tb:.1f}s "
            f"| total users: {so_far:,} | elapsed {elapsed:.0f}s | eta {eta:.0f}s",
            flush=True,
        )
        total = so_far
    cur.close()
    return total


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--anime", action="store_true", help="build anime_tag_vector")
    parser.add_argument("--users", action="store_true", help="build user_tag_profile")
    parser.add_argument("--min-scored", type=int, default=5)
    args = parser.parse_args()

    if not args.anime and not args.users:
        args.anime = args.users = True

    read_conn = connect()
    write_conn = connect()
    try:
        if args.anime:
            t0 = time.time()
            n = build_anime_tag_vectors(read_conn, write_conn)
            print(f"anime_tag_vector: wrote {n:,} rows in {time.time()-t0:.1f}s")
        if args.users:
            t0 = time.time()
            n = build_user_tag_profiles(read_conn, write_conn, min_scored=args.min_scored)
            print(f"user_tag_profile: wrote {n:,} rows in {time.time()-t0:.1f}s")
    finally:
        read_conn.close()
        write_conn.close()


if __name__ == "__main__":
    main()
