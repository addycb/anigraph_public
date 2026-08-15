"""Evaluate cheap validation baselines on the exported split.

Popularity is the default because it does not need a model, graph, or GPU memory.
The untrained XSimGCL baseline is opt-in with RUN_UNTRAINED_XSIM=1.
"""

import gc
import os
import time

import numpy as np
from scipy import sparse

from config import (
    CL_LAYER,
    EMBEDDING_DIM,
    GRAPH_PROPAGATION,
    N_GCN_LAYERS,
    NDCG_K,
    OUTPUT_DIR,
    VALIDATION_RATIO,
)
from eval_utils import ndcg_at_k, time_split_validation


def _env_int(name: str, default: int) -> int:
    value = os.getenv(name)
    return default if value is None else int(value)


def popularity_ndcg_at_k(val_dict, train_csr, k, val_users):
    item_popularity = np.asarray(train_csr.sum(axis=0)).ravel()
    item_order = np.argsort(-item_popularity)
    discounts = 1.0 / np.log2(np.arange(2, k + 2))
    ndcgs = []

    indptr = train_csr.indptr
    indices = train_csr.indices
    for u in val_users:
        seen = set(indices[indptr[u]:indptr[u + 1]].tolist())
        recs = []
        for item in item_order:
            item = int(item)
            if item not in seen:
                recs.append(item)
                if len(recs) == k:
                    break

        val_items = val_dict[u]
        hits = np.array([1.0 if item in val_items else 0.0 for item in recs])
        dcg = float((hits * discounts[:len(hits)]).sum())
        ideal_count = min(len(val_items), k)
        idcg = float(discounts[:ideal_count].sum())
        ndcgs.append(dcg / idcg if idcg > 0 else 0.0)

    return float(np.mean(ndcgs))


def main():
    val_limit = _env_int("VAL_USERS_LIMIT", 50_000)
    seed = _env_int("BASELINE_SEED", 42)
    run_untrained = os.getenv("RUN_UNTRAINED_XSIM", "0") == "1"
    print(f"VAL_USERS_LIMIT={val_limit}, EMBEDDING_DIM={EMBEDDING_DIM}, GRAPH_PROPAGATION={GRAPH_PROPAGATION}")
    print(f"RUN_UNTRAINED_XSIM={int(run_untrained)}")

    interactions = sparse.load_npz(os.path.join(OUTPUT_DIR, "interactions.npz"))
    num_users, num_items = interactions.shape
    print(f"Users: {num_users}, Items: {num_items}, Interactions: {interactions.nnz}")

    t0 = time.time()
    train_coo, val_dict = time_split_validation(interactions, VALIDATION_RATIO)
    del interactions
    gc.collect()
    train_csr = train_coo.tocsr()
    del train_coo
    gc.collect()
    print(f"Split built in {time.time() - t0:.1f}s; train={train_csr.nnz}, val_users={len(val_dict)}")

    all_val_users = list(val_dict.keys())
    if len(all_val_users) > val_limit:
        rng = np.random.RandomState(seed)
        val_users = list(rng.choice(all_val_users, val_limit, replace=False))
    else:
        val_users = all_val_users
    print(f"Evaluating {len(val_users)} validation users")

    t0 = time.time()
    pop_ndcg = popularity_ndcg_at_k(val_dict, train_csr, NDCG_K, val_users)
    print(f"Popularity NDCG@{NDCG_K}: {pop_ndcg:.4f} ({time.time() - t0:.1f}s)")

    if not run_untrained:
        print("Skipping untrained XSimGCL baseline; set RUN_UNTRAINED_XSIM=1 to run it.")
        return

    import torch
    from model import XSimGCL, build_adj_matrix, build_bipartite_matrices

    device = torch.device("cuda" if torch.cuda.is_available() else "cpu")
    print(f"Device: {device}")

    t0 = time.time()
    if GRAPH_PROPAGATION == "square":
        graph = build_adj_matrix(train_csr, device=device)
    elif GRAPH_PROPAGATION == "bipartite":
        graph = build_bipartite_matrices(train_csr, device=device)
    else:
        raise ValueError("GRAPH_PROPAGATION must be 'square' or 'bipartite'")
    print(f"Graph built in {time.time() - t0:.1f}s")

    torch.manual_seed(seed)
    model = XSimGCL(
        num_users,
        num_items,
        EMBEDDING_DIM,
        n_layers=N_GCN_LAYERS,
        cl_layer=CL_LAYER,
    ).to(device)
    model.eval()

    t0 = time.time()
    with torch.no_grad():
        user_emb, item_emb = model(graph, perturb_eps=0.0)
    untrained_ndcg = ndcg_at_k(
        model,
        val_dict,
        train_csr,
        NDCG_K,
        device,
        val_users=val_users,
        user_emb=user_emb,
        item_emb=item_emb,
    )
    print(f"Untrained XSimGCL NDCG@{NDCG_K}: {untrained_ndcg:.4f} ({time.time() - t0:.1f}s)")


if __name__ == "__main__":
    main()
