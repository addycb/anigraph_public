"""Build a co-list positive-pair index for contrastive training.

For each anime i we want neighbors j such that many users who rated i
highly also rated j highly. This is the anigraph equivalent of the
co-browse / co-purchase signals used by Rakuten CCE (Fukumoto et al.,
RecSys'25) — the kind of positive a *retrieval* teacher actually wants
to preserve, vs. franchise-sibling pairs which just encode IP structure.

Output:
  <output_dir>/colist_positives.json
    {
      "5093": [12345, 67890, ...],   # top-K co-list neighbors
      ...
    }
  <output_dir>/colist_positives_manifest.json
    {"n_users": ..., "n_items": ..., "mean_neighbors": ..., "min_score": ...,
     "top_k": ..., "elapsed_sec": ...}

Definition of "high-rated": score_normalized_100 >= min_score (default 70,
matching the LTR label threshold used elsewhere in the recsys pipeline).

Score for a candidate neighbor j given source i is the count of users u
who rated both i and j above threshold, with no IDF down-weighting — we
keep it simple; bge/E5 embeddings already capture text-semantic similarity
and this index only needs to supply the *interaction*-side signal.

Usage:
  python -m pipeline.review_teacher.build_positives \\
      [--config ...] [--min-score 70] [--top-k 16] [--max-users 500000]

Safe to re-run; overwrites the two output files. Reads Postgres via the
same env vars as the rest of the pipeline (POSTGRES_HOST / PORT / DB /
USER / PASSWORD).
"""

from __future__ import annotations

import argparse
import json
import sys
import time
from collections import Counter, defaultdict
from pathlib import Path

from .config import Config, load, resolve_output_dir
from .db import connect


_COLIST_SQL = """
SELECT um.anilist_user_id, a.id AS anime_id
FROM anilist_user_media um
JOIN anime a ON a.anilist_id = um.anilist_media_id
WHERE um.media_type = 'ANIME'
  AND NOT um.private
  AND um.status IN ('COMPLETED', 'CURRENT', 'REPEATING')
  AND um.score_normalized_100 >= %s
"""


def _load_user_lists(
    conn, min_score: int, allowed: set[int], max_users: int | None, max_list_size: int
) -> dict[int, list[int]]:
    """Return {user_id: [anime_id, ...]} for users with >=2 high-rated anime
    in the `allowed` set (anime present in the corpus).

    Filtering against `allowed` is done in Python — a hashed set lookup per
    row beats sending a 20k-element `ANY(%s::int[])` to Postgres, which
    tends to plan badly as an index-unfriendly scan.
    """
    cur = conn.cursor(name="colist_cur")
    cur.itersize = 100_000
    cur.execute(_COLIST_SQL, (min_score,))
    lists: dict[int, list[int]] = defaultdict(list)
    n_rows = 0
    n_kept = 0
    t_fetch = time.time()
    for uid, aid in cur:
        n_rows += 1
        aid_i = int(aid)
        if aid_i in allowed:
            lists[int(uid)].append(aid_i)
            n_kept += 1
        if n_rows % 500_000 == 0:
            dt = time.time() - t_fetch
            print(
                f"[build_positives]   fetched {n_rows:,} rows "
                f"(kept {n_kept:,}, {n_rows/max(dt,1e-9):,.0f} rows/s, {dt:.1f}s)",
                flush=True,
            )
    cur.close()
    print(
        f"[build_positives]   total rows={n_rows:,} kept={n_kept:,} "
        f"({time.time() - t_fetch:.1f}s)",
        flush=True,
    )
    out: dict[int, list[int]] = {}
    for uid, items in lists.items():
        if len(items) < 2:
            continue
        if len(items) > max_list_size:
            items = items[:max_list_size]
        out[uid] = items
        if max_users and len(out) >= max_users:
            break
    return out


def _accumulate_pairs(
    user_lists: dict[int, list[int]], allowed: set[int], top_k: int
) -> dict[int, list[int]]:
    """Co-occurrence top-K via sparse matmul.

    Build a user×item CSR M with 1.0 at high-rated entries, compute
    C = M.T @ M (item×item, C[i,j] = #users who rated both i and j above
    threshold), zero the diagonal, and argpartition each row to get top-K.

    This is ~50-100× faster than the Python pair-enumeration loop on the
    anigraph workload (~1M users × ~20k items) and bounded by BLAS, not
    interpreter overhead.
    """
    import numpy as np
    from scipy.sparse import csr_matrix

    t0 = time.time()
    item_ids = sorted(allowed)
    item_to_col = {a: j for j, a in enumerate(item_ids)}
    n_items = len(item_ids)

    # Build the sparse indicator matrix in COO form, then convert to CSR.
    # Pre-allocating arrays is faster than Python list .append in a tight loop.
    total_nnz = sum(len(v) for v in user_lists.values())
    rows = np.empty(total_nnz, dtype=np.int32)
    cols = np.empty(total_nnz, dtype=np.int32)
    k = 0
    for u, items in enumerate(user_lists.values()):
        m = len(items)
        rows[k : k + m] = u
        for idx, a in enumerate(items):
            cols[k + idx] = item_to_col[a]
        k += m
    data = np.ones(total_nnz, dtype=np.int32)
    M = csr_matrix((data, (rows, cols)), shape=(len(user_lists), n_items))
    print(
        f"[build_positives] user×item matrix: {M.shape}, nnz={M.nnz:,}  "
        f"({time.time() - t0:.1f}s)",
        flush=True,
    )

    t1 = time.time()
    C = (M.T @ M).tocsr()  # item×item co-occurrence, int32 counts
    C.setdiag(0)
    C.eliminate_zeros()
    print(
        f"[build_positives] co-occurrence matmul done  (nnz={C.nnz:,}, "
        f"{time.time() - t1:.1f}s)",
        flush=True,
    )

    # Top-K per row via argpartition over the row's nonzero entries only.
    t2 = time.time()
    indptr, indices, values = C.indptr, C.indices, C.data
    top: dict[int, list[int]] = {}
    for j, aid in enumerate(item_ids):
        start, end = indptr[j], indptr[j + 1]
        n = end - start
        if n == 0:
            continue
        row_vals = values[start:end]
        row_cols = indices[start:end]
        if n <= top_k:
            order = np.argsort(-row_vals)
        else:
            part = np.argpartition(-row_vals, top_k)[:top_k]
            order = part[np.argsort(-row_vals[part])]
        top[aid] = [int(item_ids[row_cols[i]]) for i in order]
    print(f"[build_positives] top-{top_k} selection done  ({time.time() - t2:.1f}s)", flush=True)
    return top


def run(cfg: Config, min_score: int, top_k: int, max_users: int | None) -> Path:
    out_dir = resolve_output_dir(cfg)
    corpus_path = out_dir / "corpus.jsonl"
    if not corpus_path.is_file():
        raise SystemExit(
            f"[build_positives] expected {corpus_path} to exist. "
            f"Run build_dataset.py first."
        )

    # Restrict neighbors to anime that are actually in the corpus (so the
    # sampler can index them directly).
    allowed: set[int] = set()
    with open(corpus_path) as f:
        for line in f:
            if not line.strip():
                continue
            allowed.add(int(json.loads(line)["anime_id"]))

    t0 = time.time()
    print(
        f"[build_positives] connecting to postgres "
        f"(min_score={min_score}, corpus_items={len(allowed):,})…",
        flush=True,
    )
    conn = connect()
    try:
        user_lists = _load_user_lists(
            conn, min_score, allowed, max_users, max_list_size=500
        )
    finally:
        conn.close()
    print(
        f"[build_positives] loaded {len(user_lists):,} user lists "
        f"({time.time() - t0:.1f}s)",
        flush=True,
    )

    top = _accumulate_pairs(user_lists, allowed, top_k)
    print(
        f"[build_positives] {len(top):,} anime with co-list neighbors "
        f"(mean={sum(len(v) for v in top.values()) / max(1, len(top)):.1f})",
        flush=True,
    )

    out_path = out_dir / "colist_positives.json"
    with open(out_path, "w") as f:
        json.dump({str(k): v for k, v in top.items()}, f)

    manifest = {
        "n_users": len(user_lists),
        "n_items": len(top),
        "mean_neighbors": sum(len(v) for v in top.values()) / max(1, len(top)),
        "min_score": min_score,
        "top_k": top_k,
        "elapsed_sec": round(time.time() - t0, 2),
    }
    (out_dir / "colist_positives_manifest.json").write_text(json.dumps(manifest, indent=2))
    print(f"[build_positives] wrote {out_path}", flush=True)
    return out_path


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--config", default=None)
    ap.add_argument("--min-score", type=int, default=70)
    ap.add_argument("--top-k", type=int, default=16)
    ap.add_argument("--max-users", type=int, default=None)
    args = ap.parse_args(argv)
    cfg = load(args.config)
    run(cfg, args.min_score, args.top_k, args.max_users)
    return 0


if __name__ == "__main__":
    sys.exit(main())
