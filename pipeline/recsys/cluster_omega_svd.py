"""Cluster items via truncated SVD on the degree-normalized item-item similarity (omega).

Same structural signal as UltraGCN's L_I constraint, but extracted in closed form
via SVD rather than learned through SGD. No training loop needed.

Usage:
    python cluster_omega_svd.py [--clusters 80] [--dim 128]
"""

import argparse
import gc
import os
import time

import numpy as np
from scipy import sparse
from scipy.sparse.linalg import svds

from cluster_export import export_cluster_artifacts
from config import EMBEDDING_DIM, NUM_CLUSTERS, OUTPUT_DIR


def compute_omega(train_csr):
    """Build the degree-normalized item-item similarity matrix (omega).

    omega = D_item^{-1/2} @ R^T @ D_user^{-1} @ R @ D_item^{-1/2}
    """
    print("Computing omega (degree-normalized item-item similarity)...")
    t0 = time.time()

    user_degree = np.diff(train_csr.indptr).astype(np.float64)
    user_degree[user_degree == 0] = 1.0
    d_user_inv = sparse.diags(1.0 / user_degree, format="csr")

    item_degree = np.diff(train_csr.T.tocsr().indptr).astype(np.float64)
    item_degree[item_degree == 0] = 1.0
    d_item_inv_sqrt = sparse.diags(1.0 / np.sqrt(item_degree), format="csr")

    R_norm = d_user_inv @ train_csr
    item_sim = (train_csr.T @ R_norm).tocsr()
    del R_norm
    item_sim = (d_item_inv_sqrt @ item_sim @ d_item_inv_sqrt).tocsr()
    del d_user_inv, d_item_inv_sqrt

    item_sim.setdiag(0)
    item_sim.eliminate_zeros()

    print(f"  omega: {item_sim.shape}, nnz={item_sim.nnz}, {time.time() - t0:.1f}s")
    return item_sim


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--clusters", type=int, default=NUM_CLUSTERS)
    parser.add_argument("--dim", type=int, default=EMBEDDING_DIM)
    args = parser.parse_args()

    interactions = sparse.load_npz(os.path.join(OUTPUT_DIR, "interactions.npz"))
    num_users, num_items = interactions.shape
    print(f"Users: {num_users}, Items: {num_items}, Interactions: {interactions.nnz}")

    train_csr = interactions.tocsr()
    del interactions
    gc.collect()

    omega = compute_omega(train_csr)
    del train_csr
    gc.collect()

    # Truncated SVD on the sparse omega matrix
    svd_dim = min(args.dim, num_items - 2)
    print(f"Running truncated SVD (k={svd_dim}) on omega ({num_items} x {num_items})...")
    t0 = time.time()
    U, S, Vt = svds(omega, k=svd_dim)
    del omega
    gc.collect()

    # Item embeddings = U @ diag(sqrt(S)) — scale by sqrt of singular values
    # so that dimensions with more variance have proportionally more weight
    item_emb = U * np.sqrt(S)[np.newaxis, :]
    print(f"  SVD done: {time.time() - t0:.1f}s, embeddings shape: {item_emb.shape}")

    export_cluster_artifacts(
        user_emb=None,
        item_emb=item_emb,
        user_output_name="omega_svd_user_embeddings.csv",
        item_output_name="omega_svd_item_embeddings.csv",
        cluster_output_name="omega_svd_clusters.csv",
        num_clusters=args.clusters,
    )


if __name__ == "__main__":
    main()
