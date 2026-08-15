"""
EASE^R baseline (Steck 2019): Embarrassingly Shallow Autoencoders for
Sparse Data.

Closed-form item-item weight matrix: B = (X'X + λI)^{-1}, diag zeroed.
Scores = X @ B.  No training loop, no embeddings, no hyperparameter tuning
beyond λ.  Produces NDCG@K on the same time-split validation used by the
learned models so results are directly comparable.

Usage:
    python ease.py                     # default λ=500
    python ease.py --lambda-reg 200    # try a different λ
    python ease.py --sweep             # sweep λ values
"""

import argparse
import os
import time

import numpy as np
from scipy import sparse
from sklearn.decomposition import TruncatedSVD

from cluster_export import export_cluster_artifacts
from config import CLUSTER_TOP_K, EMBEDDING_DIM, NDCG_K, OUTPUT_DIR, VALIDATION_RATIO
from eval_utils import time_split_validation


def _compute_gram(train_csr):
    """Compute X'X once (reusable across lambda values)."""
    num_items = train_csr.shape[1]
    print(f"  Computing X'X ({num_items} x {num_items})...")
    t0 = time.time()
    G = (train_csr.T @ train_csr).toarray().astype(np.float32)
    mem_gb = G.nbytes / 1e9
    print(f"    X'X: {time.time() - t0:.1f}s ({mem_gb:.1f} GB)")
    return G


def ease(G, lambda_reg):
    """Compute EASE^R item-item weight matrix from precomputed X'X.

    B = (X'X + λI)^{-1}, then zero the diagonal.
    Uses Cholesky solve instead of full inversion to reduce peak memory.
    Returns B as a dense (num_items, num_items) float32 array.
    """
    from scipy.linalg import cho_factor, cho_solve

    G_reg = G + lambda_reg * np.eye(G.shape[0], dtype=np.float32)

    print(f"  Solving via Cholesky (λ={lambda_reg})...")
    t0 = time.time()
    cho, low = cho_factor(G_reg, overwrite_a=True)
    B = cho_solve((cho, low), np.eye(G.shape[0], dtype=np.float32), overwrite_b=True)
    del cho
    print(f"    solve: {time.time() - t0:.1f}s")

    # Zero diagonal (EASE^R constraint: item can't reconstruct itself)
    diag = np.diag(B).copy()
    B /= -diag[None, :]
    np.fill_diagonal(B, 0.0)

    return B


def ndcg_at_k(train_csr, B, val_dict, k):
    """Compute NDCG@K using EASE^R scores: scores = X @ B (batched)."""
    all_val_users = list(val_dict.keys())
    if len(all_val_users) > 50_000:
        rng = np.random.RandomState(42)
        val_users = np.array(rng.choice(all_val_users, 50_000, replace=False))
    else:
        val_users = np.array(all_val_users)

    n_val = len(val_users)
    discounts = 1.0 / np.log2(np.arange(2, k + 2))
    ndcg_all = np.zeros(n_val)

    batch_sz = 4096
    print(f"    Evaluating {n_val} val users in batches of {batch_sz}...")
    t0 = time.time()

    for batch_start in range(0, n_val, batch_sz):
        batch_end = min(batch_start + batch_sz, n_val)
        batch_users = val_users[batch_start:batch_end]

        scores = train_csr[batch_users] @ B

        for i, u in enumerate(batch_users):
            start, end = train_csr.indptr[u], train_csr.indptr[u + 1]
            if end > start:
                scores[i, train_csr.indices[start:end]] = -1e9

        topk_indices = np.argpartition(-scores, k, axis=1)[:, :k]
        topk_scores = np.take_along_axis(scores, topk_indices, axis=1)
        order = np.argsort(-topk_scores, axis=1)
        topk_indices = np.take_along_axis(topk_indices, order, axis=1)
        del scores, topk_scores, order

        for i, u in enumerate(batch_users):
            val_items = val_dict[u]
            sv = np.sort(np.fromiter(val_items, dtype=np.int64))
            idx = np.searchsorted(sv, topk_indices[i])
            np.clip(idx, 0, max(len(sv) - 1, 0), out=idx)
            hits = sv[idx] == topk_indices[i] if len(sv) > 0 else np.zeros(k, dtype=bool)
            dcg = (hits * discounts).sum()
            idcg = discounts[:min(len(val_items), k)].sum()
            ndcg_all[batch_start + i] = dcg / idcg if idcg > 0 else 0.0

    print(f"    NDCG eval: {time.time() - t0:.1f}s")
    return ndcg_all.mean()


def export_ease_clusters(train_csr, B, embedding_dim):
    """Derive compact EASE item/user embeddings and export cluster artifacts.

    EASE is an item-item linear model, so we derive dense vectors for clustering
    via truncated SVD of the learned item-item matrix B. Users are projected by
    summing the embeddings of their interacted items.
    """
    print(f"\nDeriving EASE embeddings via TruncatedSVD(dim={embedding_dim})...")
    t0 = time.time()
    svd = TruncatedSVD(n_components=embedding_dim, random_state=42)
    item_emb = svd.fit_transform(B).astype(np.float32, copy=False)
    user_emb = train_csr @ item_emb
    user_emb = np.asarray(user_emb, dtype=np.float32)
    print(f"  SVD + user projection: {time.time() - t0:.1f}s")

    export_cluster_artifacts(
        user_emb,
        item_emb,
        user_output_name="ease_user_embeddings.csv",
        item_output_name="ease_item_embeddings.csv",
        cluster_output_name="ease_cluster_recommendations.csv",
    )


def export_ease_item_recommendations(B, top_k):
    """Export direct item-item EASE neighbors from the learned weight matrix."""
    from cluster_export import _load_index_maps

    _, _, item_anime_map = _load_index_maps()
    output_path = os.path.join(OUTPUT_DIR, "ease_item_recommendations.csv")

    print(f"\nExporting direct EASE item-item neighbors (top_k={top_k})...")
    t0 = time.time()
    with open(output_path, "w", newline="") as f:
        import csv

        writer = csv.writer(f)
        writer.writerow(["anime_id", "recommended_anime_id", "score", "rank"])

        for item_idx in range(B.shape[0]):
            row = B[item_idx]
            ranked = np.argpartition(-row, top_k)[:top_k]
            ranked = ranked[np.argsort(-row[ranked])]
            source_anime_id = item_anime_map[item_idx]

            for rank, rec_idx in enumerate(ranked):
                writer.writerow([
                    source_anime_id,
                    item_anime_map[int(rec_idx)],
                    f"{float(row[rec_idx]):.6f}",
                    rank,
                ])
    print(f"  direct neighbors export: {time.time() - t0:.1f}s")
    print(f"  ease_item_recommendations.csv: {B.shape[0] * top_k} rows")


def main():
    parser = argparse.ArgumentParser(description="EASE^R baseline")
    parser.add_argument("--lambda-reg", type=float, default=500.0,
                        help="L2 regularization (default: 500)")
    parser.add_argument("--sweep", action="store_true",
                        help="Sweep lambda values")
    parser.add_argument("--export-clusters", action="store_true",
                        help="Export EASE-derived embeddings and item clusters")
    parser.add_argument("--export-item-recs", action="store_true",
                        help="Export direct EASE item-item recommendations")
    args = parser.parse_args()

    interactions = sparse.load_npz(os.path.join(OUTPUT_DIR, "interactions.npz"))
    num_users, num_items = interactions.shape
    print(f"Users: {num_users}, Items: {num_items}, Interactions: {interactions.nnz}")

    train_coo, val_dict = time_split_validation(interactions, VALIDATION_RATIO)
    del interactions
    train_csr = train_coo.tocsr()
    del train_coo
    print(f"Train: {train_csr.nnz}, Val users: {len(val_dict)}")

    G = _compute_gram(train_csr)

    if args.sweep:
        lambdas = [50, 100, 200, 500, 1000, 2000, 5000]
        print(f"\nSweeping λ: {lambdas}")
        for lam in lambdas:
            t0 = time.time()
            B = ease(G, lam)
            val_ndcg = ndcg_at_k(train_csr, B, val_dict, NDCG_K)
            elapsed = time.time() - t0
            print(f"  λ={lam:>5.0f} | NDCG@{NDCG_K}: {val_ndcg:.4f} | Time: {elapsed:.1f}s")
            del B
    else:
        t0 = time.time()
        print(f"\nEASE^R with λ={args.lambda_reg}")
        B = ease(G, args.lambda_reg)
        print(f"  B shape: {B.shape}, computing NDCG@{NDCG_K}...")
        val_ndcg = ndcg_at_k(train_csr, B, val_dict, NDCG_K)
        if args.export_clusters:
            export_ease_clusters(train_csr, B, EMBEDDING_DIM)
        if args.export_item_recs:
            export_ease_item_recommendations(B, CLUSTER_TOP_K)
        elapsed = time.time() - t0
        print(f"\nEASE^R | NDCG@{NDCG_K}: {val_ndcg:.4f} | Time: {elapsed:.1f}s")


if __name__ == "__main__":
    main()
