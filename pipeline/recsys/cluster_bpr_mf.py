"""Cluster items via joint BPR-MF + L_I training on GPU.

BPR (Bayesian Personalized Ranking) learns user/item embeddings by
maximizing the margin between positive and negative item scores.
The L_I term pulls item embeddings closer to their structural neighbors
from the degree-normalized co-occurrence graph.

Usage:
    python cluster_bpr_mf.py [--clusters 80] [--dim 64] [--epochs 200]
    python cluster_bpr_mf.py --device rocm --dim 64
"""

import argparse
import gc
import json
import os
import subprocess
import sys
import time

import numpy as np
from scipy import sparse

from cluster_export import export_cluster_artifacts
from config import (
    BATCH_SIZE,
    EMBEDDING_DIM,
    LEARNING_RATE,
    NUM_CLUSTERS,
    OUTPUT_DIR,
    PATIENCE,
    ULTRAGCN_GAMMA,
    ULTRAGCN_LAMBDA,
    ULTRAGCN_NEIGHBOR_K,
    VALIDATE_EVERY,
    VALIDATION_RATIO,
)


def _detect_device():
    """Auto-detect the best available device: rocm > cuda > cpu."""
    try:
        out = subprocess.run(
            ["rocminfo"], capture_output=True, text=True, timeout=5,
        )
        if "gfx" in out.stdout:
            os.environ.setdefault("HSA_OVERRIDE_GFX_VERSION", "10.3.0")
            return "rocm"
    except (FileNotFoundError, subprocess.TimeoutExpired):
        pass
    return "auto"


def _ensure_project_venv():
    """Re-exec under the local virtualenv when available.

    This keeps PyTorch/ROCm behavior aligned with the main pipeline even if the
    script was launched with the host interpreter.
    """
    venv_python = os.path.join(os.path.dirname(__file__), ".venv", "bin", "python")
    current_python = os.path.realpath(sys.executable)
    if not os.path.exists(venv_python):
        return
    if current_python == os.path.realpath(venv_python):
        return

    print(f"Re-executing with project virtualenv: {venv_python}", flush=True)
    os.execv(venv_python, [venv_python, *sys.argv])


def _setup_device(device_arg):
    """Configure environment for the requested device. Must be called before
    importing torch."""
    if device_arg == "rocm":
        os.environ["HSA_OVERRIDE_GFX_VERSION"] = "10.3.0"
        print("ROCm: set HSA_OVERRIDE_GFX_VERSION=10.3.0")
    elif device_arg == "auto":
        detected = _detect_device()
        if detected == "rocm":
            print("Auto-detected ROCm, set HSA_OVERRIDE_GFX_VERSION=10.3.0")
    elif device_arg == "cpu":
        os.environ["CUDA_VISIBLE_DEVICES"] = ""


def _precompute_item_neighbors(train_csr, num_items, top_k):
    """Precompute top-K item-item neighbors from degree-normalized co-occurrence (omega)."""
    print(f"  Precomputing item neighbors (top-{top_k})...")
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

    neighbor_ids = np.zeros((num_items, top_k), dtype=np.int64)
    neighbor_weights = np.zeros((num_items, top_k), dtype=np.float32)

    indptr = item_sim.indptr
    indices = item_sim.indices
    data = item_sim.data.astype(np.float32)

    row_nnz = np.diff(indptr)
    has_nbrs = np.where(row_nnz > 0)[0]
    small = has_nbrs[row_nnz[has_nbrs] <= top_k]
    large = has_nbrs[row_nnz[has_nbrs] > top_k]

    for i in small:
        s, e = indptr[i], indptr[i + 1]
        k_actual = e - s
        neighbor_ids[i, :k_actual] = indices[s:e]
        neighbor_weights[i, :k_actual] = data[s:e]

    for i in large:
        s, e = indptr[i], indptr[i + 1]
        vals = data[s:e]
        topk_local = np.argpartition(-vals, top_k)[:top_k]
        neighbor_ids[i] = indices[s + topk_local]
        neighbor_weights[i] = vals[topk_local]

    del item_sim
    gc.collect()

    elapsed = time.time() - t0
    print(f"    Item neighbors: {elapsed:.1f}s, "
          f"arrays: {neighbor_ids.nbytes / 1e6:.0f} MB + {neighbor_weights.nbytes / 1e6:.0f} MB")
    return neighbor_ids, neighbor_weights


def _load_or_precompute_item_neighbors(train_csr, num_items, top_k):
    meta_path = os.path.join(OUTPUT_DIR, "item_neighbors_meta.json")
    ids_path = os.path.join(OUTPUT_DIR, "item_neighbor_ids.npy")
    weights_path = os.path.join(OUTPUT_DIR, "item_neighbor_weights.npy")

    cache_meta = {
        "num_users": int(train_csr.shape[0]),
        "num_items": int(train_csr.shape[1]),
        "nnz": int(train_csr.nnz),
        "top_k": int(top_k),
    }

    if os.path.exists(meta_path) and os.path.exists(ids_path) and os.path.exists(weights_path):
        try:
            with open(meta_path) as f:
                saved_meta = json.load(f)
            if saved_meta == cache_meta:
                print(f"  Loading cached item neighbors (top-{top_k})...")
                t0 = time.time()
                neighbor_ids = np.load(ids_path)
                neighbor_weights = np.load(weights_path)
                print(f"    Item neighbors cache: {time.time() - t0:.1f}s")
                return neighbor_ids, neighbor_weights
            print("  Item neighbor cache invalidated by train matrix change.")
        except Exception as exc:
            print(f"  Item neighbor cache unreadable, recomputing: {exc}")

    neighbor_ids, neighbor_weights = _precompute_item_neighbors(train_csr, num_items, top_k)
    np.save(ids_path, neighbor_ids)
    np.save(weights_path, neighbor_weights)
    with open(meta_path, "w") as f:
        json.dump(cache_meta, f)
    print("    Item neighbors cached to disk.")
    return neighbor_ids, neighbor_weights


def train_bpr_mf(
    train_csr,
    num_users,
    num_items,
    embedding_dim,
    lr,
    epochs,
    batch_size,
    num_negatives,
    lam,
    gamma,
    nbr_k,
    patience,
    validate_every,
    val_ratio,
    device,
    profile=False,
    profile_wait=1000,
    profile_warmup=2,
    profile_active=8,
):
    """Train BPR-MF + L_I jointly and return (user_embeddings, item_embeddings) as numpy."""
    import torch
    import torch.nn.functional as F
    from eval_utils import time_split_validation
    from model import EmbeddingModel

    # Time-split validation
    train_mat, val_dict = time_split_validation(train_csr.tocoo(), val_ratio)
    train_coo = train_mat.tocoo()
    users_np = train_coo.row.astype(np.int64)
    items_np = train_coo.col.astype(np.int64)
    num_interactions = len(users_np)
    print(f"Training: {num_interactions} interactions, val users: {len(val_dict)}")

    # Precompute item neighbors for L_I
    neighbor_ids, neighbor_weights = _load_or_precompute_item_neighbors(
        train_mat.tocsr(), num_items, nbr_k
    )
    nbr_ids_t = torch.from_numpy(neighbor_ids).to(device)
    nbr_weights_t = torch.from_numpy(neighbor_weights).to(device)

    # Dense embeddings + Adam (works on ROCm, no SparseAdam issues)
    model = EmbeddingModel(num_users, num_items, embedding_dim, sparse=False).to(device)
    use_fused = device.type == "cuda"
    try:
        optimizer = torch.optim.Adam(model.parameters(), lr=lr, fused=use_fused)
        if use_fused:
            print("Using fused Adam optimizer")
    except (TypeError, RuntimeError) as exc:
        optimizer = torch.optim.Adam(model.parameters(), lr=lr)
        if use_fused:
            print(f"Fused Adam unavailable, falling back to standard Adam: {exc}")

    def _forward_and_loss(batch_users, batch_pos, batch_neg):
        bs = batch_users.size(0)

        u_emb = F.embedding(batch_users, model.user_embedding.weight)
        pos_emb = F.embedding(batch_pos, model.item_embedding.weight)

        pos_scores = (u_emb * pos_emb).sum(dim=-1, keepdim=True)

        neg_emb = F.embedding(
            batch_neg.reshape(-1), model.item_embedding.weight
        ).view(bs, num_negatives, -1)
        neg_scores = torch.bmm(neg_emb, u_emb.unsqueeze(2)).squeeze(2)

        bpr_loss = -F.logsigmoid(pos_scores - neg_scores).mean()

        nbr_ids_batch = nbr_ids_t[batch_pos]
        nbr_w_batch = nbr_weights_t[batch_pos]
        nbr_emb = F.embedding(
            nbr_ids_batch.reshape(-1), model.item_embedding.weight
        ).view(bs, nbr_k, -1)
        nbr_scores = torch.bmm(nbr_emb, u_emb.unsqueeze(2)).squeeze(2)
        ii_loss = -(nbr_w_batch * F.logsigmoid(nbr_scores)).sum() / bs

        l2_loss = gamma * (
            u_emb.pow(2).sum() + pos_emb.pow(2).sum() + neg_emb.pow(2).sum()
        ) / bs
        loss = bpr_loss + lam * ii_loss + l2_loss
        return loss, bpr_loss, ii_loss

    try:
        compiled_forward = torch.compile(_forward_and_loss, mode="default")
        print("torch.compile enabled for cluster BPR-MF forward/loss path")
    except Exception as exc:
        compiled_forward = _forward_and_loss
        print(f"torch.compile unavailable, using eager mode: {exc}")

    # Move training data to GPU once
    users_t = torch.from_numpy(users_np).to(device)
    items_t = torch.from_numpy(items_np).to(device)

    best_ndcg = -1.0
    best_epoch = 0
    best_state = None

    # Profiler setup (matches run_pipeline / train.py pattern)
    profiler = None
    prof_step = 0
    prof_stop_after = profile_wait + profile_warmup + profile_active
    if profile:
        print(
            f"  PyTorch profiler deferred to epoch 1: "
            f"wait={profile_wait}, warmup={profile_warmup}, active={profile_active}"
        )

    for epoch in range(1, epochs + 1):
        if profile and profiler is None and epoch == 1:
            activities = [torch.profiler.ProfilerActivity.CPU]
            if device.type == "cuda":
                activities.append(torch.profiler.ProfilerActivity.CUDA)
            profiler = torch.profiler.profile(
                activities=activities,
                schedule=torch.profiler.schedule(
                    wait=profile_wait,
                    warmup=profile_warmup,
                    active=profile_active,
                    repeat=1,
                ),
                record_shapes=True,
                profile_memory=True,
                with_stack=False,
                on_trace_ready=torch.profiler.tensorboard_trace_handler(OUTPUT_DIR),
            )
            profiler.start()
            print("  Profiler started.")

        model.train()
        t0 = time.time()

        perm = torch.randperm(num_interactions, device=device)
        epoch_bpr_t = torch.zeros(1, device=device)
        epoch_ii_t = torch.zeros(1, device=device)
        num_batches = 0

        for start in range(0, num_interactions, batch_size):
            end = min(start + batch_size, num_interactions)
            idx = perm[start:end]

            batch_users = users_t[idx]
            batch_pos = items_t[idx]
            batch_neg = torch.randint(
                0, num_items, (batch_users.size(0), num_negatives), device=device
            )

            loss, bpr_loss, ii_loss = compiled_forward(batch_users, batch_pos, batch_neg)

            optimizer.zero_grad(set_to_none=True)
            loss.backward()
            optimizer.step()

            epoch_bpr_t += bpr_loss.detach()
            epoch_ii_t += ii_loss.detach()
            num_batches += 1

            if profiler is not None:
                profiler.step()
                prof_step += 1
                if prof_step >= prof_stop_after:
                    profiler.stop()
                    profiler = None
                    print("  PyTorch profiler trace captured.", flush=True)

            if num_batches == 1 or num_batches % 100 == 0:
                elapsed_so_far = time.time() - t0
                batches_per_sec = num_batches / elapsed_so_far
                total_batches = (num_interactions + batch_size - 1) // batch_size
                eta = (total_batches - num_batches) / max(batches_per_sec, 1e-9)
                avg_so_far = epoch_bpr_t.item() / num_batches
                print(
                    f"  Epoch {epoch}: batch {num_batches}/{total_batches} "
                    f"avg_bpr={avg_so_far:.4f} "
                    f"({batches_per_sec:.1f} batch/s, ETA {eta:.0f}s)",
                    flush=True,
                )

        elapsed = time.time() - t0
        avg_bpr = epoch_bpr_t.item() / num_batches
        avg_ii = epoch_ii_t.item() / num_batches

        if epoch % validate_every == 0 and val_dict:
            from eval_utils import ndcg_at_k
            ndcg = ndcg_at_k(model, val_dict, train_mat.tocsr(), 20, device)
            marker = ""
            if ndcg > best_ndcg:
                best_ndcg = ndcg
                best_epoch = epoch
                best_state = {k: v.cpu().clone() for k, v in model.state_dict().items()}
                marker = " *"
            elif epoch - best_epoch >= patience * validate_every:
                print(f"Early stopping at epoch {epoch} (best NDCG@20={best_ndcg:.4f} at epoch {best_epoch})")
                break
            print(
                f"Epoch {epoch:4d} | BPR={avg_bpr:.4f} II={avg_ii:.4f} | "
                f"NDCG@20={ndcg:.4f}{marker} | {elapsed:.1f}s"
            )
        else:
            print(
                f"Epoch {epoch:4d} | BPR={avg_bpr:.4f} II={avg_ii:.4f} | {elapsed:.1f}s"
            )

    if best_state is not None:
        model.load_state_dict(best_state)
        print(f"Restored best model from epoch {best_epoch} (NDCG@20={best_ndcg:.4f})")

    model.eval()
    with torch.no_grad():
        user_emb = model.user_embedding.weight.cpu().numpy()
        item_emb = model.item_embedding.weight.cpu().numpy()

    return user_emb, item_emb


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--clusters", type=int, default=NUM_CLUSTERS)
    parser.add_argument("--dim", type=int, default=64)
    parser.add_argument("--epochs", type=int, default=500)
    parser.add_argument("--lr", type=float, default=LEARNING_RATE)
    parser.add_argument("--batch-size", type=int, default=BATCH_SIZE)
    parser.add_argument("--num-negatives", type=int, default=64)
    parser.add_argument("--lam", type=float, default=ULTRAGCN_LAMBDA)
    parser.add_argument("--gamma", type=float, default=ULTRAGCN_GAMMA)
    parser.add_argument("--nbr-k", type=int, default=ULTRAGCN_NEIGHBOR_K)
    parser.add_argument("--patience", type=int, default=PATIENCE)
    parser.add_argument("--validate-every", type=int, default=VALIDATE_EVERY)
    parser.add_argument("--val-ratio", type=float, default=VALIDATION_RATIO)
    parser.add_argument("--device", choices=["auto", "cpu", "cuda", "rocm"], default="auto",
                        help="Device for training (default: auto-detect)")
    parser.add_argument("--profile", action="store_true",
                        help="Run a short PyTorch profiler window during training")
    parser.add_argument("--profile-wait", type=int, default=1000)
    parser.add_argument("--profile-warmup", type=int, default=2)
    parser.add_argument("--profile-active", type=int, default=8)
    args = parser.parse_args()

    _ensure_project_venv()

    # Must happen before torch import
    _setup_device(args.device)

    import torch
    torch.set_float32_matmul_precision("high")

    device = torch.device("cuda" if torch.cuda.is_available() else "cpu")
    print(f"Device: {device}")

    interactions = sparse.load_npz(os.path.join(OUTPUT_DIR, "interactions.npz"))
    num_users, num_items = interactions.shape
    print(f"Users: {num_users}, Items: {num_items}, Interactions: {interactions.nnz}")

    train_csr = interactions.tocsr()
    del interactions
    gc.collect()

    user_emb, item_emb = train_bpr_mf(
        train_csr=train_csr,
        num_users=num_users,
        num_items=num_items,
        embedding_dim=args.dim,
        lr=args.lr,
        epochs=args.epochs,
        batch_size=args.batch_size,
        num_negatives=args.num_negatives,
        lam=args.lam,
        gamma=args.gamma,
        nbr_k=args.nbr_k,
        patience=args.patience,
        validate_every=args.validate_every,
        val_ratio=args.val_ratio,
        device=device,
        profile=args.profile,
        profile_wait=args.profile_wait,
        profile_warmup=args.profile_warmup,
        profile_active=args.profile_active,
    )

    del train_csr
    gc.collect()

    export_cluster_artifacts(
        user_emb=user_emb,
        item_emb=item_emb,
        user_output_name="bpr_mf_user_embeddings.csv",
        item_output_name="bpr_mf_item_embeddings.csv",
        cluster_output_name="bpr_mf_clusters.csv",
        num_clusters=args.clusters,
    )

    # Auto-enrich
    from enrich_clusters import enrich
    enrich("bpr_mf_clusters.csv")


if __name__ == "__main__":
    main()
