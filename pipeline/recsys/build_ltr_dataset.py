"""Build the LTR training set for Phase 2 reranker.

For each sampled user:
  1. Same per-user split as eval_reranker.py (temporal when >=80% coverage,
     random 20% holdout otherwise).
  2. Reconstruct fold-in embedding from the train set (score-weighted).
  3. Score all items via dot product, exclude train set, take top-200 candidates.
  4. Compute features for each (user, candidate) pair.
  5. Label by held-out score: 60-69 -> 1, 70-79 -> 2, 80-89 -> 3, 90-100 -> 4,
     not held-out -> 0.
  6. Emit LibSVM lines grouped by user:   label qid:N f1:v1 f2:v2 ...

Features (14):
   1  foldin_cf_dot             dot(fold_emb, item_emb[c])
   2  foldin_cf_rank_inv        1 / (1 + rank in top-200)
   3  ease_agg_score            sum over train j of ease_score(j, c)
   4  tag_cosine                user_tag_profile . anime_tag_vector (L2-normed)
   5  tag_jaccard_top10         |top10(user) n top10(c)| / 10
   6  studio_overlap            |studios(train) n studios(c)| / max(1,|studios(c)|)
   7  staff_weighted_overlap    sum_{s in staff(c)} user_staff_weight[s] * weight(c,s)
   8  log_interaction_count     log1p(pop[c])
   9  mean_score                anime.mean_score (global-mean imputed)
   10 year_gap                  |median(train years) - candidate_year|
   11 user_list_size_log        log1p(|train|)
   12 user_mean_score           mean(train scores)
   13 user_score_std            std(train scores)
   14 user_tag_entropy          shannon entropy of user_tag_profile weights
   15 franchise_match           1 if candidate.franchise_id in train_franchises

Output:  output/ltr_train.svm, output/ltr_val.svm (80/20 user split)
         output/ltr_feature_names.json
"""

from __future__ import annotations

import argparse
import csv
import json
import math
import os
import sys
import time
from dataclasses import dataclass

import numpy as np
from scipy import sparse

from db import connect
from eval_reranker import (
    HOLDOUT_FRACTION,
    MIN_QUALIFYING,
    MIN_SCORE,
    MAX_SCORE,
    QUALIFYING_STATUSES,
    TEMPORAL_COVERAGE_MIN,
    TOPN_CANDIDATES,
    UserEntries,
    foldin_embedding,
    load_item_embeddings,
    load_item_popularity,
    sample_users,
    split_user,
)


FEATURE_NAMES = [
    "foldin_cf_dot",
    "foldin_cf_rank_inv",
    "ease_agg_score",
    "tag_cosine",
    "tag_jaccard_top10",
    "studio_overlap",
    "staff_weighted_overlap",
    "log_interaction_count",
    "mean_score",
    "year_gap",
    "user_list_size_log",
    "user_mean_score",
    "user_score_std",
    "user_tag_entropy",
    "franchise_match",
]


def score_to_label(score: float) -> int:
    if score < 70:
        return 1
    if score < 80:
        return 2
    if score < 90:
        return 3
    return 4


@dataclass
class ItemStatics:
    anime_ids: np.ndarray                  # (n_items,) int64, aligned with item_embs
    id_to_idx: dict[int, int]
    pop: np.ndarray                        # (n_items,) int64
    mean_score: np.ndarray                 # (n_items,) float32, NaN-imputed global mean
    year: np.ndarray                       # (n_items,) float32, NaN for missing
    franchise_id: np.ndarray               # (n_items,) int64, -1 for NULL
    top10_tags: list[set[int]]             # per item, top-10 tag_ids by rank
    tag_matrix: sparse.csr_matrix          # (n_items, n_tags) L2-normalized weights
    studio_set: list[frozenset[int]]       # per item
    staff_matrix: sparse.csr_matrix        # (n_items, n_staff) weights, L1-normalized per item
    ease_B: sparse.csr_matrix              # (n_items, n_items) item-item EASE scores


def load_item_statics(cur, embedding_anime_ids: np.ndarray,
                      id_to_idx: dict[int, int], pop: np.ndarray,
                      ease_csv_path: str) -> ItemStatics:
    n = len(embedding_anime_ids)
    print(f"[items] loading static feature tables for {n} items")

    # Anime metadata
    anime_id_list = embedding_anime_ids.tolist()
    cur.execute(
        "SELECT id, season_year, mean_score, franchise_id "
        "FROM anime WHERE id = ANY(%s)", (anime_id_list,)
    )
    mean_score_raw = np.full(n, np.nan, dtype=np.float32)
    year = np.full(n, np.nan, dtype=np.float32)
    franchise_id = np.full(n, -1, dtype=np.int64)
    for aid, yr, ms, fid in cur.fetchall():
        idx = id_to_idx[int(aid)]
        if yr is not None:
            year[idx] = float(yr)
        if ms is not None:
            mean_score_raw[idx] = float(ms)
        if fid is not None:
            franchise_id[idx] = int(fid)
    global_mean = float(np.nanmean(mean_score_raw)) if np.isfinite(np.nanmean(mean_score_raw)) else 70.0
    mean_score = np.where(np.isnan(mean_score_raw), global_mean, mean_score_raw).astype(np.float32)

    # Tags: top-10 per item + full sparse matrix (from anime_tag_vector for cosine,
    # from anime_tag for top-10-by-rank)
    cur.execute("SELECT anime_id, tag_id, rank FROM anime_tag "
                "WHERE anime_id = ANY(%s) AND rank IS NOT NULL", (anime_id_list,))
    top10_tmp: dict[int, list[tuple[int, int]]] = {}   # anime_id -> [(rank, tag_id)]
    for aid, tid, rk in cur.fetchall():
        top10_tmp.setdefault(int(aid), []).append((int(rk), int(tid)))
    top10_tags: list[set[int]] = [set() for _ in range(n)]
    for aid, lst in top10_tmp.items():
        idx = id_to_idx.get(int(aid))
        if idx is None:
            continue
        lst.sort(key=lambda x: -x[0])
        top10_tags[idx] = {tid for _, tid in lst[:10]}

    # anime_tag_vector: L2-normalized weights as sparse matrix
    cur.execute("SELECT anime_id, tag_vec FROM anime_tag_vector "
                "WHERE anime_id = ANY(%s)", (anime_id_list,))
    rows_i, cols_j, data = [], [], []
    max_tag_id = 0
    for aid, vec in cur.fetchall():
        idx = id_to_idx.get(int(aid))
        if idx is None:
            continue
        if isinstance(vec, str):
            vec = json.loads(vec)
        for tid_s, w in vec.items():
            tid = int(tid_s)
            max_tag_id = max(max_tag_id, tid)
            rows_i.append(idx); cols_j.append(tid); data.append(float(w))
    tag_matrix = sparse.csr_matrix(
        (data, (rows_i, cols_j)), shape=(n, max_tag_id + 1), dtype=np.float32
    )
    print(f"[items] tag matrix: {n} x {max_tag_id+1}, nnz={tag_matrix.nnz}")

    # Studios
    cur.execute("SELECT anime_id, studio_id FROM anime_studio WHERE anime_id = ANY(%s)",
                (anime_id_list,))
    studio_tmp: dict[int, set[int]] = {}
    for aid, sid in cur.fetchall():
        studio_tmp.setdefault(int(aid), set()).add(int(sid))
    studio_set = [frozenset(studio_tmp.get(int(a), ())) for a in anime_id_list]

    # Staff
    cur.execute(
        "SELECT anime_id, staff_id, COALESCE(weight, 1.0) FROM anime_staff "
        "WHERE anime_id = ANY(%s)", (anime_id_list,)
    )
    staff_rows, staff_cols, staff_data = [], [], []
    max_staff_id = 0
    for aid, sid, w in cur.fetchall():
        idx = id_to_idx.get(int(aid))
        if idx is None:
            continue
        sid_i = int(sid)
        max_staff_id = max(max_staff_id, sid_i)
        staff_rows.append(idx); staff_cols.append(sid_i); staff_data.append(float(w))
    staff_matrix = sparse.csr_matrix(
        (staff_data, (staff_rows, staff_cols)),
        shape=(n, max_staff_id + 1), dtype=np.float32
    )
    # L1 normalize each row so staff_overlap is bounded ~[0,1]
    row_sums = np.asarray(staff_matrix.sum(axis=1)).ravel()
    row_sums[row_sums == 0] = 1.0
    inv = sparse.diags(1.0 / row_sums)
    staff_matrix = (inv @ staff_matrix).tocsr()
    print(f"[items] staff matrix: {n} x {max_staff_id+1}, nnz={staff_matrix.nnz}")

    # EASE neighbors → sparse (n_items x n_items) matrix via manual parse
    if os.path.exists(ease_csv_path):
        t0 = time.time()
        rows_e, cols_e, data_e = [], [], []
        with open(ease_csv_path) as f:
            f.readline()  # header
            for line in f:
                p = line.split(",", 3)
                src_idx = id_to_idx.get(int(p[0]))
                if src_idx is None:
                    continue
                dst_idx = id_to_idx.get(int(p[1]))
                if dst_idx is None:
                    continue
                rows_e.append(src_idx); cols_e.append(dst_idx); data_e.append(float(p[2]))
        ease_B = sparse.csr_matrix(
            (data_e, (rows_e, cols_e)), shape=(n, n), dtype=np.float32
        )
        print(f"[items] ease B: {n}x{n}, nnz={ease_B.nnz} ({time.time()-t0:.1f}s)")
    else:
        ease_B = sparse.csr_matrix((n, n), dtype=np.float32)
        print(f"[items] WARN: {ease_csv_path} missing; ease_agg_score will be 0")

    return ItemStatics(embedding_anime_ids, id_to_idx, pop, mean_score, year,
                       franchise_id, top10_tags, tag_matrix, studio_set,
                       staff_matrix, ease_B)


def load_user_tag_profiles(cur, user_ids: list[int], max_tag_id: int) -> dict[int, sparse.csr_matrix]:
    """Return {anilist_user_id: 1 x (max_tag_id+1) sparse row (L2-normalized)}."""
    profiles: dict[int, sparse.csr_matrix] = {}
    cur.execute("SELECT anilist_user_id, tag_vec FROM user_tag_profile "
                "WHERE anilist_user_id = ANY(%s)", (user_ids,))
    for uid, vec in cur.fetchall():
        if isinstance(vec, str):
            vec = json.loads(vec)
        if not vec:
            continue
        cols = []
        data = []
        for tid_s, w in vec.items():
            tid = int(tid_s)
            if tid > max_tag_id:
                continue
            cols.append(tid); data.append(float(w))
        if not cols:
            continue
        row = sparse.csr_matrix(
            (data, ([0] * len(cols), cols)),
            shape=(1, max_tag_id + 1), dtype=np.float32,
        )
        profiles[int(uid)] = row
    return profiles


def tag_entropy(vec_sparse: sparse.csr_matrix | None) -> float:
    if vec_sparse is None or vec_sparse.nnz == 0:
        return 0.0
    w = np.abs(vec_sparse.data.astype(np.float64))
    total = w.sum()
    if total <= 0:
        return 0.0
    p = w / total
    return float(-(p * np.log(p + 1e-12)).sum())


def compute_features_for_user(
    u: UserEntries,
    train_idxs: np.ndarray,
    train_scores: np.ndarray,
    ho_idxs: np.ndarray,
    ho_scores: np.ndarray,
    item_embs: np.ndarray,
    items: ItemStatics,
    user_tag_vec: sparse.csr_matrix | None,
    user_top10_tags: set[int],
) -> tuple[np.ndarray, np.ndarray, np.ndarray, np.ndarray]:
    """Returns (labels[200], qid_array[200], features[200,15], candidates[200])."""
    fold_emb = foldin_embedding(train_idxs, train_scores, item_embs)
    if fold_emb is None:
        return (
            np.empty(0, dtype=np.int32),
            np.empty(0, dtype=np.int64),
            np.empty((0, len(FEATURE_NAMES)), dtype=np.float32),
            np.empty(0, dtype=np.int64),
        )

    scores = item_embs @ fold_emb
    scores[train_idxs] = -np.inf
    cand_unsorted = np.argpartition(-scores, TOPN_CANDIDATES)[:TOPN_CANDIDATES]
    order = np.argsort(-scores[cand_unsorted])
    candidates = cand_unsorted[order]
    cand_scores = scores[candidates]
    n_cand = len(candidates)

    # f1 foldin_cf_dot, f2 foldin_cf_rank_inv
    f_foldin_dot = cand_scores.astype(np.float32)
    f_rank_inv = (1.0 / (1.0 + np.arange(n_cand))).astype(np.float32)

    # f3 ease_agg_score: user_train_indicator @ B_ease, sliced at candidates
    if items.ease_B.nnz > 0:
        # CSR column slice is fast when we work on B.T; equivalently slice rows of B^T.
        # But simpler: sum rows of B for train items (rows), then pick candidate cols.
        train_rows = items.ease_B[train_idxs]          # (n_train, n_items)
        agg = np.asarray(train_rows.sum(axis=0)).ravel()  # (n_items,)
        f_ease = agg[candidates].astype(np.float32)
    else:
        f_ease = np.zeros(n_cand, dtype=np.float32)

    # f4 tag_cosine
    f_tag_cos = np.zeros(n_cand, dtype=np.float32)
    if user_tag_vec is not None and user_tag_vec.nnz > 0:
        if user_tag_vec.shape[1] != items.tag_matrix.shape[1]:
            # pad narrower matrix on the right to match the wider one
            if user_tag_vec.shape[1] < items.tag_matrix.shape[1]:
                user_tag_vec = sparse.hstack([
                    user_tag_vec,
                    sparse.csr_matrix((1, items.tag_matrix.shape[1] - user_tag_vec.shape[1]), dtype=np.float32)
                ]).tocsr()
            else:
                utv = user_tag_vec[:, :items.tag_matrix.shape[1]]
                user_tag_vec = utv
        prods = items.tag_matrix[candidates] @ user_tag_vec.T
        f_tag_cos = np.asarray(prods.todense()).ravel().astype(np.float32)

    # f5 tag_jaccard_top10
    f_jac = np.zeros(n_cand, dtype=np.float32)
    if user_top10_tags:
        for i, c in enumerate(candidates.tolist()):
            inter = len(user_top10_tags & items.top10_tags[c])
            f_jac[i] = inter / 10.0

    # f6 studio_overlap
    train_studios: set[int] = set()
    for t in train_idxs.tolist():
        train_studios.update(items.studio_set[t])
    f_studio = np.zeros(n_cand, dtype=np.float32)
    for i, c in enumerate(candidates.tolist()):
        cs = items.studio_set[c]
        if cs:
            inter = len(train_studios & cs)
            f_studio[i] = inter / len(cs)

    # f7 staff_weighted_overlap
    user_staff = np.asarray(items.staff_matrix[train_idxs].sum(axis=0)).ravel()  # (n_staff,)
    if user_staff.sum() > 0:
        user_staff /= user_staff.sum()
    cand_staff = items.staff_matrix[candidates]          # (n_cand, n_staff)
    f_staff = (cand_staff @ user_staff).astype(np.float32)

    # f8 log_interaction_count
    f_log_pop = np.log1p(items.pop[candidates].astype(np.float32)).astype(np.float32)

    # f9 mean_score
    f_mean_score = items.mean_score[candidates].astype(np.float32)

    # f10 year_gap
    train_years = items.year[train_idxs]
    train_years = train_years[~np.isnan(train_years)]
    median_year = float(np.median(train_years)) if len(train_years) > 0 else 2010.0
    cand_years = items.year[candidates]
    f_year_gap = np.where(np.isnan(cand_years), 10.0, np.abs(cand_years - median_year)).astype(np.float32)

    # f11-14 user scalars (broadcast across candidates)
    f_size = np.full(n_cand, math.log1p(len(train_idxs)), dtype=np.float32)
    f_umean = np.full(n_cand, float(train_scores.mean()), dtype=np.float32)
    f_ustd = np.full(n_cand, float(train_scores.std()) if len(train_scores) > 1 else 0.0, dtype=np.float32)
    f_ent = np.full(n_cand, tag_entropy(user_tag_vec), dtype=np.float32)

    # f15 franchise_match
    train_franchises = {int(fid) for fid in items.franchise_id[train_idxs].tolist() if fid >= 0}
    cand_franchises = items.franchise_id[candidates]
    f_franchise = np.fromiter(
        (1.0 if (f >= 0 and int(f) in train_franchises) else 0.0 for f in cand_franchises.tolist()),
        dtype=np.float32, count=n_cand,
    )

    feats = np.stack([
        f_foldin_dot, f_rank_inv, f_ease, f_tag_cos, f_jac, f_studio, f_staff,
        f_log_pop, f_mean_score, f_year_gap, f_size, f_umean, f_ustd, f_ent, f_franchise,
    ], axis=1)

    # Labels
    ho_rel_score = {int(i): float(s) for i, s in zip(ho_idxs.tolist(), ho_scores.tolist())}
    labels = np.zeros(n_cand, dtype=np.int32)
    for i, c in enumerate(candidates.tolist()):
        s = ho_rel_score.get(int(c))
        if s is not None:
            labels[i] = score_to_label(s)

    qid = np.full(n_cand, u.anilist_user_id, dtype=np.int64)
    return labels, qid, feats, candidates


def write_libsvm_lines(out, labels: np.ndarray, qid: np.ndarray, feats: np.ndarray):
    for i in range(len(labels)):
        parts = [str(int(labels[i])), f"qid:{int(qid[i])}"]
        row = feats[i]
        for j, v in enumerate(row.tolist(), start=1):
            if not math.isfinite(v):
                v = 0.0
            parts.append(f"{j}:{v:.6g}")
        out.write(" ".join(parts))
        out.write("\n")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--num-users", type=int, default=5000)
    ap.add_argument("--seed", type=int, default=42)
    ap.add_argument("--train-fraction", type=float, default=0.8)
    ap.add_argument("--ease-csv", default="output/ease_item_recommendations.csv")
    ap.add_argument("--output-dir", default="output")
    args = ap.parse_args()

    os.makedirs(args.output_dir, exist_ok=True)
    train_path = os.path.join(args.output_dir, "ltr_train.svm")
    val_path = os.path.join(args.output_dir, "ltr_val.svm")
    names_path = os.path.join(args.output_dir, "ltr_feature_names.json")

    conn = connect()
    conn.set_session(readonly=True)
    with conn.cursor() as cur:
        anime_ids, item_embs, id_to_idx = load_item_embeddings(cur)
        pop = load_item_popularity(cur, id_to_idx)
        items = load_item_statics(cur, anime_ids, id_to_idx, pop, args.ease_csv)
        users = sample_users(cur, id_to_idx, args.num_users, args.seed)
        user_ids = [u.anilist_user_id for u in users]
        max_tag_id = items.tag_matrix.shape[1] - 1
        profiles = load_user_tag_profiles(cur, user_ids, max_tag_id)
    conn.close()

    # Split users into train/val groups.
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
            mask, _mode = split_user(u, rng_split)
            train_idxs = u.anime_idx[mask]
            train_scores = u.scores[mask]
            ho_idxs = u.anime_idx[~mask]
            ho_scores = u.scores[~mask]
            if len(train_idxs) == 0 or len(ho_idxs) == 0:
                skipped += 1
                continue

            user_tag_vec = profiles.get(u.anilist_user_id)
            # Derive user top-10 tags from the profile vector (by weight desc).
            user_top10: set[int] = set()
            if user_tag_vec is not None and user_tag_vec.nnz > 0:
                coo = user_tag_vec.tocoo()
                ranking = np.argsort(-coo.data)[:10]
                user_top10 = {int(coo.col[j]) for j in ranking}

            labels, qid, feats, _candidates = compute_features_for_user(
                u, train_idxs, train_scores, ho_idxs, ho_scores,
                item_embs, items, user_tag_vec, user_top10,
            )
            if len(labels) == 0:
                skipped += 1
                continue

            out = ftr if i in train_user_set else fva
            write_libsvm_lines(out, labels, qid, feats)
            n_emitted += len(labels)

            if (i + 1) % 500 == 0:
                print(f"  processed {i+1}/{len(users)} users, {n_emitted} rows, "
                      f"{time.time()-t0:.1f}s elapsed", file=sys.stderr)

    with open(names_path, "w") as f:
        json.dump({"features": FEATURE_NAMES}, f, indent=2)

    print(f"[done] {n_emitted} rows across {len(users)-skipped} users "
          f"(skipped={skipped}) in {time.time()-t0:.1f}s")
    print(f"  train: {train_path}")
    print(f"  val:   {val_path}")
    print(f"  names: {names_path}")


if __name__ == "__main__":
    main()
