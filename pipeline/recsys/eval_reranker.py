"""Eval harness for Phase 2 reranker.

Produces NDCG@20, Recall@50, coverage@20, tail_rate@20 against the current
fold-in retriever. Later runs plug a reranker in and compare.

Scoring reproduces backend/internal/api/cfcache/cfcache.go:FoldInUser + TopN:
  fold_in_emb = L2norm( sum(item_emb[a] * w[a]) / sum(w) )
  candidates  = argsort_desc( item_emb @ fold_in_emb ) with train items excluded

Split: per-user temporal via anilist_user_media.updated_at when >=80% of the
user's qualifying entries carry a nonzero timestamp, random 20% holdout else.

Qualifying entry: media_type='ANIME', not private, status in
(COMPLETED,CURRENT,REPEATING), score_normalized_100 in [60,100],
anilist_media_id resolvable via cf_item_index.anime_id.

Usage:
  python eval_reranker.py                      # baseline on 2000 users
  python eval_reranker.py --num-users 5000     # larger sample
  python eval_reranker.py --output out.json    # custom output path
"""

from __future__ import annotations

import argparse
import json
import os
import time
from dataclasses import dataclass
from typing import Callable

import numpy as np
import psycopg2
import psycopg2.extras

from db import connect


MIN_SCORE = 60.0
MAX_SCORE = 100.0
QUALIFYING_STATUSES = ("COMPLETED", "CURRENT", "REPEATING")
MIN_QUALIFYING = 10        # users below this are skipped (overridable via --min-qualifying)
HOLDOUT_FRACTION = 0.20

# Buckets are based on the *train-split* size — that is what the model sees
# at serve time as the user's available signal.
BUCKETS: list[tuple[str, int, int]] = [
    ("1-2", 1, 2),
    ("3-4", 3, 4),
    ("5-9", 5, 9),
    ("10-19", 10, 19),
    ("20+", 20, 10**9),
]


def bucket_for(n: int) -> str:
    for name, lo, hi in BUCKETS:
        if lo <= n <= hi:
            return name
    return "0"
TEMPORAL_COVERAGE_MIN = 0.80
K_NDCG = 20
K_RECALL = 50
TOPN_CANDIDATES = 200       # Phase 2 reranker will rescore this many


def load_item_embeddings(cur) -> tuple[np.ndarray, np.ndarray, dict[int, int]]:
    cur.execute(
        "SELECT model_version, anime_id, embedding FROM cf_item_embedding "
        "WHERE model_version = (SELECT MAX(model_version) FROM cf_item_embedding) "
        "ORDER BY anime_id"
    )
    rows = cur.fetchall()
    if not rows:
        raise RuntimeError("cf_item_embedding is empty")
    model_version = rows[0][0]
    anime_ids = np.array([r[1] for r in rows], dtype=np.int64)
    embs = np.asarray([r[2] for r in rows], dtype=np.float32)
    id_to_idx = {int(a): i for i, a in enumerate(anime_ids.tolist())}
    print(f"[items] {len(anime_ids)} embeddings, dim={embs.shape[1]}, model_version={model_version}")
    return anime_ids, embs, id_to_idx


def load_item_popularity(cur, id_to_idx: dict[int, int]) -> np.ndarray:
    """Interaction count per item (for tail rate)."""
    pop_path = "output/item_popularity.npy"
    index_path = "output/item_index.csv"
    if os.path.exists(pop_path) and os.path.exists(index_path):
        pop_by_train_idx = np.load(pop_path)
        pop = np.zeros(len(id_to_idx), dtype=np.int64)
        with open(index_path) as f:
            f.readline()  # header
            for line in f:
                parts = line.rstrip("\n").split(",")
                if len(parts) < 3:
                    continue
                anime_id = int(parts[1])
                train_idx = int(parts[2])
                idx = id_to_idx.get(anime_id)
                if idx is not None and train_idx < len(pop_by_train_idx):
                    pop[idx] = int(pop_by_train_idx[train_idx])
        print(f"[items] loaded popularity from {pop_path}")
        return pop

    cur.execute("""
        SELECT ci.anime_id, COUNT(*)
        FROM anilist_user_media aum
        JOIN cf_item_index ci ON ci.anilist_media_id = aum.anilist_media_id
        WHERE aum.media_type = 'ANIME' AND NOT aum.private
          AND ci.anime_id IS NOT NULL
        GROUP BY ci.anime_id
    """)
    pop = np.zeros(len(id_to_idx), dtype=np.int64)
    for aid, cnt in cur.fetchall():
        idx = id_to_idx.get(int(aid))
        if idx is not None:
            pop[idx] = cnt
    return pop


@dataclass
class UserEntries:
    anilist_user_id: int
    anime_idx: np.ndarray      # int64, indices into item_embeddings
    scores: np.ndarray         # float32, score_normalized_100
    updated_at: np.ndarray     # int64, unix seconds (0 = missing)


def sample_users(cur, id_to_idx: dict[int, int], num_users: int, seed: int,
                 min_qualifying: int = MIN_QUALIFYING,
                 max_qualifying: int | None = None) -> list[UserEntries]:
    """Pull users sampled uniformly with [min_qualifying, max_qualifying] qualifying entries.

    When min_qualifying < 10 we bypass user_tag_profile (which is itself filtered to
    high-activity users) and source candidates directly from anilist_user_media.
    """
    if min_qualifying < 10:
        # Cold-start path: aggregate counts directly so we can bound by a max as well.
        upper_clause = "AND COUNT(*) <= %s" if max_qualifying is not None else ""
        params: list = [
            list(QUALIFYING_STATUSES), MIN_SCORE, MAX_SCORE, min_qualifying,
        ]
        if max_qualifying is not None:
            params.append(max_qualifying)
        params.extend([str(seed), max(num_users * 4, num_users + 1000)])
        cur.execute(
            f"""
            SELECT anilist_user_id FROM (
                SELECT aum.anilist_user_id
                FROM anilist_user_media aum
                JOIN cf_item_index ci ON ci.anilist_media_id = aum.anilist_media_id
                WHERE aum.media_type = 'ANIME' AND NOT aum.private
                  AND aum.status = ANY(%s)
                  AND aum.score_normalized_100 BETWEEN %s AND %s
                  AND ci.anime_id IS NOT NULL
                GROUP BY aum.anilist_user_id
                HAVING COUNT(*) >= %s {upper_clause}
            ) t
            ORDER BY md5(anilist_user_id::text || %s)
            LIMIT %s
            """,
            tuple(params),
        )
        candidate_user_ids = [int(r[0]) for r in cur.fetchall()]
        if not candidate_user_ids:
            raise RuntimeError("no candidate users found in anilist_user_media")
    else:
        cur.execute(
            """
            SELECT anilist_user_id
            FROM user_tag_profile
            ORDER BY md5(anilist_user_id::text || %s)
            LIMIT %s
            """,
            (str(seed), max(num_users * 4, num_users + 1000)),
        )
        candidate_user_ids = [int(r[0]) for r in cur.fetchall()]
        if not candidate_user_ids:
            raise RuntimeError("no candidate users found in user_tag_profile")

    cur.execute("""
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
    """, (list(QUALIFYING_STATUSES), MIN_SCORE, MAX_SCORE, candidate_user_ids))
    by_user: dict[int, list] = {}
    for uid, aid, score, ts in cur:
        idx = id_to_idx.get(int(aid))
        if idx is None:
            continue
        by_user.setdefault(int(uid), []).append((idx, float(score), int(ts)))

    user_ids = sorted(
        u for u, rows in by_user.items()
        if len(rows) >= min_qualifying
        and (max_qualifying is None or len(rows) <= max_qualifying)
    )
    rng = np.random.default_rng(seed)
    if len(user_ids) < num_users:
        print(f"[users] WARN: requested {num_users}, found {len(user_ids)} eligible sampled users")
    if len(user_ids) > num_users:
        user_ids = rng.choice(user_ids, size=num_users, replace=False).tolist()

    result = []
    for uid in user_ids:
        rows = by_user[uid]
        idxs = np.array([r[0] for r in rows], dtype=np.int64)
        scs = np.array([r[1] for r in rows], dtype=np.float32)
        tss = np.array([r[2] for r in rows], dtype=np.int64)
        result.append(UserEntries(uid, idxs, scs, tss))
    print(f"[users] sampled {len(result)} users with >={min_qualifying} qualifying entries")
    return result


def split_user(u: UserEntries, rng: np.random.Generator) -> tuple[np.ndarray, str]:
    """Return boolean mask: True = train, False = held-out. Also returns split mode."""
    n = len(u.anime_idx)
    ts_coverage = float((u.updated_at > 0).sum()) / n
    # Cap at n-1 so train always has at least 1 entry for fold-in.
    n_holdout = min(n - 1, max(1, int(round(n * HOLDOUT_FRACTION))))
    mask = np.ones(n, dtype=bool)
    if ts_coverage >= TEMPORAL_COVERAGE_MIN:
        order = np.argsort(u.updated_at)         # ascending
        mask[order[-n_holdout:]] = False
        return mask, "temporal"
    holdout = rng.choice(n, size=n_holdout, replace=False)
    mask[holdout] = False
    return mask, "random"


def foldin_embedding(train_idxs: np.ndarray, train_scores: np.ndarray,
                     item_embs: np.ndarray) -> np.ndarray | None:
    """Reproduces cfcache.FoldInUser with score-weighted inputs.

    Production weights app-user favorites by positional decay; for anilist users
    we weight scored entries by (score-50)/50, matching Phase 1 user_tag_profile.
    """
    weights = np.clip((train_scores - 50.0) / 50.0, 0.0, 1.0)
    total_w = float(weights.sum())
    if total_w <= 0.0:
        return None
    vec = (item_embs[train_idxs] * weights[:, None]).sum(axis=0) / total_w
    norm = float(np.linalg.norm(vec))
    if norm <= 0.0:
        return None
    return (vec / norm).astype(np.float32)


def dcg(rels: np.ndarray) -> float:
    if len(rels) == 0:
        return 0.0
    discounts = 1.0 / np.log2(np.arange(2, len(rels) + 2))
    return float((rels * discounts).sum())


def ndcg_at_k(top_idxs: np.ndarray, holdout_idx_to_rel: dict[int, float], k: int) -> float:
    rels = np.array([holdout_idx_to_rel.get(int(i), 0.0) for i in top_idxs[:k]], dtype=np.float64)
    ideal = np.sort(np.array(list(holdout_idx_to_rel.values()), dtype=np.float64))[::-1][:k]
    idcg = dcg(ideal)
    return dcg(rels) / idcg if idcg > 0 else 0.0


class BucketAccumulator:
    """Per-bucket metric accumulator. 'overall' is the union of all buckets."""

    def __init__(self, n_items: int, pop: np.ndarray):
        self.n_items = n_items
        self.pop = pop
        self.pop_median = float(np.median(pop[pop > 0])) if (pop > 0).any() else 0.0
        names = [b[0] for b in BUCKETS] + ["overall"]
        self.ndcg_bin: dict[str, list[float]] = {n: [] for n in names}
        self.ndcg_graded: dict[str, list[float]] = {n: [] for n in names}
        self.recalls: dict[str, list[float]] = {n: [] for n in names}
        self.top20_union: dict[str, set[int]] = {n: set() for n in names}
        self.tail_hits: dict[str, int] = {n: 0 for n in names}
        self.tail_total: dict[str, int] = {n: 0 for n in names}
        self.user_counts: dict[str, int] = {n: 0 for n in names}

    def record(self, bucket: str, top_k_ndcg: np.ndarray, top_k_recall: np.ndarray,
               ho_idxs: np.ndarray, ho_scores: np.ndarray) -> None:
        ho_rel_bin = {int(i): 1.0 for i in ho_idxs}
        ho_rel_graded = {
            int(i): float(np.clip((s - 50.0) / 50.0, 0.0, 1.0))
            for i, s in zip(ho_idxs.tolist(), ho_scores.tolist())
        }
        nb = ndcg_at_k(top_k_ndcg, ho_rel_bin, K_NDCG)
        ng = ndcg_at_k(top_k_ndcg, ho_rel_graded, K_NDCG)
        ho_set = set(int(i) for i in ho_idxs.tolist())
        hits = sum(1 for i in top_k_recall.tolist() if int(i) in ho_set)
        rec = hits / len(ho_set)

        for tag in (bucket, "overall"):
            self.ndcg_bin[tag].append(nb)
            self.ndcg_graded[tag].append(ng)
            self.recalls[tag].append(rec)
            self.user_counts[tag] += 1
            for i in top_k_ndcg.tolist():
                self.top20_union[tag].add(int(i))
                self.tail_total[tag] += 1
                if self.pop[int(i)] < self.pop_median:
                    self.tail_hits[tag] += 1

    def report(self) -> dict:
        out = {}
        for name in [b[0] for b in BUCKETS] + ["overall"]:
            n = self.user_counts[name]
            out[name] = {
                "n_users": n,
                "ndcg_at_20_binary": float(np.mean(self.ndcg_bin[name])) if n else 0.0,
                "ndcg_at_20_graded": float(np.mean(self.ndcg_graded[name])) if n else 0.0,
                "recall_at_50": float(np.mean(self.recalls[name])) if n else 0.0,
                "coverage_at_20": len(self.top20_union[name]) / self.n_items,
                "tail_rate_at_20": (self.tail_hits[name] / self.tail_total[name])
                                   if self.tail_total[name] else 0.0,
            }
        return out


def evaluate(users: list[UserEntries], item_embs: np.ndarray, pop: np.ndarray,
             scorer: Callable[..., np.ndarray | tuple[np.ndarray, np.ndarray]] | None = None,
             seed: int = 42) -> dict:
    """scorer(u, train_idxs, train_scores, ho_idxs, ho_scores, candidate_idxs)
    -> score vector for candidates, or (candidate_idxs, score vector).
    If None, uses fold-in + dot product (the baseline).
    """
    rng = np.random.default_rng(seed)
    acc = BucketAccumulator(int(item_embs.shape[0]), pop)
    split_counts = {"temporal": 0, "random": 0}
    skipped = 0

    t0 = time.time()
    for u in users:
        mask, mode = split_user(u, rng)
        split_counts[mode] += 1
        train_idxs = u.anime_idx[mask]
        train_scores = u.scores[mask]
        ho_idxs = u.anime_idx[~mask]
        ho_scores = u.scores[~mask]
        if len(train_idxs) == 0 or len(ho_idxs) == 0:
            skipped += 1
            continue

        fold_emb = foldin_embedding(train_idxs, train_scores, item_embs)
        if fold_emb is None:
            skipped += 1
            continue

        scores = item_embs @ fold_emb
        scores[train_idxs] = -np.inf

        if scorer is not None:
            topn = np.argpartition(-scores, TOPN_CANDIDATES)[:TOPN_CANDIDATES]
            topn = topn[np.argsort(-scores[topn])]
            scored = scorer(u, train_idxs, train_scores, ho_idxs, ho_scores, topn)
            if isinstance(scored, tuple):
                topn, rerank = scored
            else:
                rerank = scored
            order = np.argsort(-rerank)
            top_k_recall = topn[order[:K_RECALL]]
            top_k_ndcg = topn[order[:K_NDCG]]
        else:
            top_k_recall = np.argpartition(-scores, K_RECALL)[:K_RECALL]
            top_k_recall = top_k_recall[np.argsort(-scores[top_k_recall])]
            top_k_ndcg = top_k_recall[:K_NDCG]

        acc.record(bucket_for(len(train_idxs)), top_k_ndcg, top_k_recall, ho_idxs, ho_scores)

    elapsed = time.time() - t0
    n = len(users) - skipped
    by_bucket = acc.report()
    overall = by_bucket.pop("overall")
    metrics = {
        "n_users_evaluated": n,
        "n_users_skipped": skipped,
        "n_items": int(item_embs.shape[0]),
        "split": split_counts,
        "pop_median": acc.pop_median,
        "ndcg_at_20_binary": overall["ndcg_at_20_binary"],
        "ndcg_at_20_graded": overall["ndcg_at_20_graded"],
        "recall_at_50": overall["recall_at_50"],
        "coverage_at_20": overall["coverage_at_20"],
        "tail_rate_at_20": overall["tail_rate_at_20"],
        "by_bucket": by_bucket,
        "elapsed_seconds": elapsed,
    }
    return metrics


def evaluate_batched_reranker(
    users: list[UserEntries],
    item_embs: np.ndarray,
    pop: np.ndarray,
    build_features: Callable[..., tuple[np.ndarray, np.ndarray]],
    predict_batch: Callable[[np.ndarray], np.ndarray],
    seed: int = 42,
    batch_users: int = 250,
) -> dict:
    rng = np.random.default_rng(seed)
    acc = BucketAccumulator(int(item_embs.shape[0]), pop)
    split_counts = {"temporal": 0, "random": 0}
    skipped = 0
    pending: list[dict] = []

    def flush_pending():
        if not pending:
            return
        feats = np.vstack([p["feats"] for p in pending]).astype(np.float32, copy=False)
        preds = predict_batch(feats)
        offset = 0
        for p in pending:
            n = len(p["candidates"])
            rerank = preds[offset:offset + n]
            offset += n
            candidates = p["candidates"]
            order = np.argsort(-rerank)
            top_k_recall = candidates[order[:K_RECALL]]
            top_k_ndcg = candidates[order[:K_NDCG]]
            acc.record(p["bucket"], top_k_ndcg, top_k_recall, p["ho_idxs"], p["ho_scores"])
        pending.clear()

    t0 = time.time()
    for i, u in enumerate(users):
        mask, mode = split_user(u, rng)
        split_counts[mode] += 1
        train_idxs = u.anime_idx[mask]
        train_scores = u.scores[mask]
        ho_idxs = u.anime_idx[~mask]
        ho_scores = u.scores[~mask]
        if len(train_idxs) == 0 or len(ho_idxs) == 0:
            skipped += 1
            continue

        candidates, feats = build_features(u, train_idxs, train_scores, ho_idxs, ho_scores)
        if len(candidates) == 0:
            skipped += 1
            continue
        pending.append({
            "candidates": candidates,
            "feats": feats,
            "ho_idxs": ho_idxs,
            "ho_scores": ho_scores,
            "bucket": bucket_for(len(train_idxs)),
        })
        if len(pending) >= batch_users:
            flush_pending()
        if (i + 1) % 1000 == 0:
            print(f"  evaluated {i+1}/{len(users)} users, {time.time()-t0:.1f}s elapsed")

    flush_pending()
    n = len(users) - skipped
    by_bucket = acc.report()
    overall = by_bucket.pop("overall")
    return {
        "n_users_evaluated": n,
        "n_users_skipped": skipped,
        "n_items": int(item_embs.shape[0]),
        "split": split_counts,
        "pop_median": acc.pop_median,
        "ndcg_at_20_binary": overall["ndcg_at_20_binary"],
        "ndcg_at_20_graded": overall["ndcg_at_20_graded"],
        "recall_at_50": overall["recall_at_50"],
        "coverage_at_20": overall["coverage_at_20"],
        "tail_rate_at_20": overall["tail_rate_at_20"],
        "by_bucket": by_bucket,
        "elapsed_seconds": time.time() - t0,
    }


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--num-users", type=int, default=2000)
    ap.add_argument("--seed", type=int, default=42)
    ap.add_argument("--output", default="output/baseline_reranker.json")
    ap.add_argument("--model", default="")
    ap.add_argument("--ease-csv", default="output/ease_item_recommendations.csv")
    ap.add_argument("--predict-batch-users", type=int, default=250)
    ap.add_argument("--blend-baseline", type=float, default=0.0)
    ap.add_argument("--tail-penalty", type=float, default=0.0)
    ap.add_argument("--min-qualifying", type=int, default=MIN_QUALIFYING,
                    help="min qualifying entries per user (lower to study cold-start buckets)")
    ap.add_argument("--max-qualifying", type=int, default=None,
                    help="upper bound on qualifying entries (use with --min-qualifying for cold-start)")
    args = ap.parse_args()

    conn = connect()
    conn.set_session(readonly=True)
    with conn.cursor() as cur:
        anime_ids, item_embs, id_to_idx = load_item_embeddings(cur)
        pop = load_item_popularity(cur, id_to_idx)
        users = sample_users(cur, id_to_idx, args.num_users, args.seed,
                             min_qualifying=args.min_qualifying,
                             max_qualifying=args.max_qualifying)
        build_features = None
        predict_batch = None
        if args.model:
            import xgboost as xgb
            from build_ltr_dataset import (
                compute_features_for_user,
                load_item_statics,
                load_user_tag_profiles,
            )

            booster = xgb.Booster()
            booster.load_model(args.model)
            items = load_item_statics(cur, anime_ids, id_to_idx, pop, args.ease_csv)
            profiles = load_user_tag_profiles(
                cur,
                [u.anilist_user_id for u in users],
                items.tag_matrix.shape[1] - 1,
            )

            def build_features(u, train_idxs, train_scores, ho_idxs, ho_scores):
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
                return candidates, feats

            def predict_batch(feats: np.ndarray) -> np.ndarray:
                preds = booster.predict(xgb.DMatrix(feats)).astype(np.float32)
                if args.blend_baseline:
                    preds = preds + args.blend_baseline * feats[:, 0]
                if args.tail_penalty:
                    preds = preds - args.tail_penalty * feats[:, 7]
                return preds
    conn.close()

    retriever = "xgboost_reranker" if args.model else "foldin_dot_baseline"
    print(f"[eval] running {retriever}...")
    if args.model:
        metrics = evaluate_batched_reranker(
            users,
            item_embs,
            pop,
            build_features=build_features,
            predict_batch=predict_batch,
            seed=args.seed,
            batch_users=args.predict_batch_users,
        )
    else:
        metrics = evaluate(users, item_embs, pop, scorer=None, seed=args.seed)
    metrics["retriever"] = retriever
    metrics["num_users_requested"] = args.num_users
    if args.model:
        metrics["model"] = args.model
        metrics["blend_baseline"] = args.blend_baseline
        metrics["tail_penalty"] = args.tail_penalty

    os.makedirs(os.path.dirname(args.output) or ".", exist_ok=True)
    with open(args.output, "w") as f:
        json.dump(metrics, f, indent=2)
    print(json.dumps(metrics, indent=2))
    print(f"[eval] wrote {args.output}")


if __name__ == "__main__":
    main()
