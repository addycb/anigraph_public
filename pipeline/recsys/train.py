"""
XSimGCL training loop.

BPR loss on final perturbed LightGCN embeddings + InfoNCE contrastive loss
between final embeddings and a selected perturbed layer (l_star).  Follows the
SELFRec XSimGCL pattern:
  - 1 perturbed forward pass per batch
  - CL on unique users/items in the batch
  - Simple 1-negative BPR
  - L2 regularization on batch embeddings

Time-split validation with early stopping on NDCG@20.
"""

import contextlib
import gc
import os
import resource
import sys
import time

import numpy as np
import torch
import torch.nn.functional as F
from scipy import sparse

from gpu_kernels import bitset_collision_mask, repair_invalid_negatives, sample_valid_negatives

from config import (
    BATCH_SIZE,
    CL_EPS,
    CL_LAYER,
    CL_RATE,
    CL_TEMP,
    CACHE_NDCG_ON_DEVICE,
    EMBEDDING_DIM,
    GRAPH_PROPAGATION,
    L2_REG,
    LEARNING_RATE,
    MAX_TRAIN_BATCHES,
    N_GCN_LAYERS,
    NEG_SAMPLE_CHUNK_SIZE,
    NDCG_K,
    NUM_EPOCHS,
    OUTPUT_DIR,
    PATIENCE,
    STAGE_CPU_SAMPLER_EPOCH_ON_DEVICE,
    USE_AMP_BF16,
    USE_GPU_NEGATIVE_SAMPLER,
    VALIDATE_EVERY,
    VALIDATION_RATIO,
)
from eval_utils import time_split_validation, ndcg_at_k, prepare_ndcg_cache
from model import XSimGCL, build_adj_matrix, build_bipartite_matrices, build_csr_graph


def _mem_gb():
    return resource.getrusage(resource.RUSAGE_SELF).ru_maxrss / 1_048_576


def _gpu_mem_gb(device):
    if device.type != "cuda" or not torch.cuda.is_available():
        return None
    try:
        free_bytes, total_bytes = torch.cuda.mem_get_info(device)
        return {
            "allocated": torch.cuda.memory_allocated(device) / 1e9,
            "reserved": torch.cuda.memory_reserved(device) / 1e9,
            "peak_allocated": torch.cuda.max_memory_allocated(device) / 1e9,
            "free": free_bytes / 1e9,
            "total": total_bytes / 1e9,
        }
    except RuntimeError:
        return None


# ---------------------------------------------------------------------------
# Loss functions (following SSLRec loss_utils)
# ---------------------------------------------------------------------------

def bpr_loss(anc_emb, pos_emb, neg_emb):
    """BPR pairwise loss. Returns sum (not mean) — divided by batch size in caller."""
    pos_scores = (anc_emb * pos_emb).sum(-1)
    neg_scores = (anc_emb * neg_emb).sum(-1)
    return torch.sum(F.softplus(neg_scores - pos_scores))


def infonce_loss(embeds1, embeds2, temp):
    """Batch InfoNCE loss used by XSimGCL."""
    normed1 = F.normalize(embeds1, p=2, dim=-1)
    normed2 = F.normalize(embeds2, p=2, dim=-1)
    logits = normed1 @ normed2.T / temp
    labels = torch.arange(logits.size(0), device=logits.device)
    return F.cross_entropy(logits, labels, reduction="mean")




# ---------------------------------------------------------------------------
# Negative sampling
# ---------------------------------------------------------------------------

def _mark_seen_pairs_sorted_users(users, items, indptr, indices):
    """Return True where (user, item) exists in train CSR.

    The exported training COO is user-sorted, so chunked users are usually
    contiguous by user.  This keeps exact rejection sampling without building
    a massive DOK dictionary for tens of millions of interactions.
    """
    invalid = np.zeros(len(users), dtype=bool)
    if len(users) == 0:
        return invalid

    boundaries = np.flatnonzero(users[1:] != users[:-1]) + 1
    starts = np.concatenate(([0], boundaries))
    ends = np.concatenate((boundaries, [len(users)]))

    for start, end in zip(starts, ends):
        user = int(users[start])
        seen = indices[indptr[user]:indptr[user + 1]]
        invalid[start:end] = np.isin(items[start:end], seen, assume_unique=False)
    return invalid


def sample_epoch_negatives(train_users, train_csr, num_items, chunk_size):
    """Uniform one-negative-per-positive sampling with exact seen-item rejection."""
    indptr = train_csr.indptr
    indices = train_csr.indices
    negs = np.empty(len(train_users), dtype=np.int64)

    for start in range(0, len(train_users), chunk_size):
        end = min(start + chunk_size, len(train_users))
        users = train_users[start:end]
        sampled = np.random.randint(num_items, size=end - start, dtype=np.int64)

        while True:
            invalid = _mark_seen_pairs_sorted_users(users, sampled, indptr, indices)
            invalid_count = int(invalid.sum())
            if invalid_count == 0:
                break
            sampled[invalid] = np.random.randint(num_items, size=invalid_count, dtype=np.int64)

        negs[start:end] = sampled

    return negs


class GPUNegativeSampler:
    """Uniform 1-negative sampler with exact GPU bitset rejection."""

    def __init__(self, train_csr, num_items, device):
        self.num_items = num_items
        self.device = device
        self.seen_bitset_t = self._build_seen_bitset(train_csr, num_items, device)

    @staticmethod
    def _build_seen_bitset(train_csr, num_items, device):
        n_users = train_csr.shape[0]
        n_words = (num_items + 63) // 64
        print(f"  Building GPU seen-item bitset ({n_users} x {n_words} words)...", flush=True)
        t0 = time.time()

        bitset = np.zeros((n_users, n_words), dtype=np.int64)
        indptr = train_csr.indptr
        indices = train_csr.indices
        one = np.int64(1)
        for user in range(n_users):
            start = indptr[user]
            end = indptr[user + 1]
            items = indices[start:end]
            if len(items) == 0:
                continue
            word_idx = items >> 6
            bit_idx = items & 63
            np.bitwise_or.at(bitset[user], word_idx, np.left_shift(one, bit_idx))

        bitset_t = torch.from_numpy(bitset).to(device)
        del bitset
        gc.collect()
        print(
            f"    Seen-item bitset: {time.time() - t0:.1f}s, "
            f"{bitset_t.numel() * bitset_t.element_size() / 1e9:.2f} GB on device",
            flush=True,
        )
        return bitset_t

    def collision_mask(self, users_t, negatives_t):
        custom_mask = bitset_collision_mask(users_t, negatives_t, self.seen_bitset_t)
        if custom_mask is not None:
            return custom_mask

        word_idx = torch.bitwise_right_shift(negatives_t, 6)
        bit_idx = torch.bitwise_and(negatives_t, 63)
        masks = torch.bitwise_left_shift(
            torch.ones_like(word_idx, dtype=torch.int64, device=self.device),
            bit_idx,
        )
        seen_words = self.seen_bitset_t[users_t].gather(1, word_idx)
        return torch.bitwise_and(seen_words, masks) != 0

    def sample(self, users_t):
        """Sample one exact negative per user. Returns shape (batch_size,).

        Uses a fused GPU kernel that generates, validates, and resamples
        negatives entirely on-device — zero CPU syncs in the hot path.
        Falls back to the iterative Python path if the extension is unavailable.
        """
        fused = sample_valid_negatives(
            users_t,
            self.seen_bitset_t,
            self.num_items,
            int(time.time_ns() & 0x7FFFFFFF),
        )
        if fused is not None:
            return fused

        # Fallback: iterative sample-and-verify (requires CPU sync per pass).
        negatives_t = torch.randint(
            0,
            self.num_items,
            size=(users_t.size(0), 1),
            device=self.device,
            dtype=torch.int64,
        )

        repaired = repair_invalid_negatives(
            users_t,
            negatives_t,
            self.seen_bitset_t,
            self.num_items,
            16,
            int(time.time_ns() & 0x7FFFFFFF),
        )
        if repaired is not None:
            negatives_t = repaired

        repair_passes = 0
        while True:
            invalid = self.collision_mask(users_t, negatives_t)
            invalid_count = int(invalid.sum().item())
            if invalid_count == 0:
                return negatives_t.squeeze(1)

            repair_passes += 1
            if repair_passes > 100:
                # Stuck users have near-100% seen density (e.g., user who rated
                # 20836/21027 items). Random resampling can't beat (191/21027)^100
                # → fall back to exact unseen-item lookup for stuck positions.
                self._exact_unseen_repair(users_t, negatives_t, invalid)
                continue

            negatives_t[invalid] = torch.randint(
                0,
                self.num_items,
                size=(invalid_count,),
                device=self.device,
                dtype=torch.int64,
            )

    def _exact_unseen_repair(self, users_t, negatives_t, invalid):
        """For each stuck position, pick a uniformly random unseen item directly.
        O(num_items) per stuck position; only invoked for super-dense users."""
        invalid_idx = invalid.squeeze(1).nonzero(as_tuple=True)[0]
        stuck_users = users_t[invalid_idx]
        # Move to CPU once for the per-user bitset scan.
        stuck_users_cpu = stuck_users.cpu().numpy()
        seen_words_cpu = self.seen_bitset_t[stuck_users].cpu().numpy()
        n_words = seen_words_cpu.shape[1]
        new_negs = np.empty(len(stuck_users_cpu), dtype=np.int64)
        for i in range(len(stuck_users_cpu)):
            words = seen_words_cpu[i]
            unseen = []
            for w_idx in range(n_words):
                w = words[w_idx]
                base = w_idx * 64
                for b in range(64):
                    item = base + b
                    if item >= self.num_items:
                        break
                    if not (w >> b) & 1:
                        unseen.append(item)
            if not unseen:
                # User has seen literally every item. Pick item 0 — BPR signal
                # is degenerate for them anyway.
                new_negs[i] = 0
            else:
                new_negs[i] = unseen[np.random.randint(len(unseen))]
        negatives_t[invalid] = torch.from_numpy(new_negs).to(self.device)


# ---------------------------------------------------------------------------
# Training
# ---------------------------------------------------------------------------

def train(
    patience_override=None,
    profile=False,
    profile_wait=10,
    profile_warmup=5,
    profile_active=8,
    resume=False,
    resume_best_ndcg=None,
):
    torch.set_float32_matmul_precision("high")
    device = torch.device("cuda" if torch.cuda.is_available() else "cpu")
    print(f"Device: {device}")

    interactions = sparse.load_npz(os.path.join(OUTPUT_DIR, "interactions.npz"))
    num_users, num_items = interactions.shape
    print(f"Users: {num_users}, Items: {num_items}, Interactions: {interactions.nnz}")

    # Time-split validation
    print(f"  [mem] before time_split: {_mem_gb():.1f} GB")
    train_coo, val_dict = time_split_validation(interactions, VALIDATION_RATIO)
    del interactions
    gc.collect()

    train_csr = train_coo.tocsr()
    train_users = train_coo.row.copy()
    train_items = train_coo.col.copy()
    print(f"Train: {train_coo.nnz}, Val users: {len(val_dict)}")
    del train_coo
    gc.collect()

    # Build normalized propagation graph from training data.  The square
    # adjacency is faster on the current ROCm sparse backend; bipartite remains
    # available for memory experiments.
    # Use fast CSR path when hipsparse extension is available
    effective_propagation = GRAPH_PROPAGATION
    if GRAPH_PROPAGATION == "square" and device.type == "cuda":
        from gpu_kernels import spmm_available as _spmm_avail
        if _spmm_avail():
            effective_propagation = "csr"
            print("  hipsparse SpMM available — using fast CSR propagation")

    print(f"Building propagation graph ({effective_propagation})...")
    t0 = time.time()
    if effective_propagation == "csr":
        graph = build_csr_graph(train_csr, EMBEDDING_DIM, device=device)
        graph_nnz = graph["vals"].size(0)
    elif effective_propagation == "square":
        graph = build_adj_matrix(train_csr, device=device)
        graph_nnz = graph._nnz()
    elif effective_propagation == "bipartite":
        graph = build_bipartite_matrices(train_csr, device=device)
        graph_nnz = graph[0]._nnz() + graph[1]._nnz()
    else:
        raise ValueError("GRAPH_PROPAGATION must be 'square' or 'bipartite'")
    print(f"  Propagation graph: {time.time() - t0:.1f}s, nnz={graph_nnz}")

    gpu_sampler = None
    train_users_t_full = None
    train_items_t_full = None
    use_gpu_sampler = USE_GPU_NEGATIVE_SAMPLER and device.type == "cuda"
    if use_gpu_sampler:
        try:
            gpu_sampler = GPUNegativeSampler(train_csr, num_items, device)
            train_users_t_full = torch.from_numpy(train_users.astype(np.int64, copy=False)).to(device)
            train_items_t_full = torch.from_numpy(train_items.astype(np.int64, copy=False)).to(device)
            print(
                f"  Training indices on device: "
                f"{(train_users_t_full.numel() * train_users_t_full.element_size() + train_items_t_full.numel() * train_items_t_full.element_size()) / 1e9:.2f} GB",
                flush=True,
            )
        except RuntimeError as exc:
            print(f"  GPU negative sampler unavailable, falling back to CPU CSR sampler: {exc}", flush=True)
            gpu_sampler = None
            train_users_t_full = None
            train_items_t_full = None
            if device.type == "cuda":
                torch.cuda.empty_cache()
    else:
        print("  Negative sampler: CPU CSR exact rejection", flush=True)

    # Model + optimizer
    model = XSimGCL(
        num_users,
        num_items,
        EMBEDDING_DIM,
        n_layers=N_GCN_LAYERS,
        cl_layer=CL_LAYER,
    ).to(device)
    optimizer = torch.optim.Adam(
        model.parameters(),
        lr=LEARNING_RATE,
        weight_decay=0,  # L2 applied manually on raw embeddings only
        fused=True,
    )
    print(f"  [mem] after model + optimizer: {_mem_gb():.1f} GB")

    # Validation user subset (fixed for consistency)
    all_val_users = list(val_dict.keys())
    if len(all_val_users) > 50_000:
        rng = np.random.RandomState(42)
        val_users = list(rng.choice(all_val_users, 50_000, replace=False))
    else:
        val_users = all_val_users
    print(f"  Validation users: {len(val_users)}")

    ndcg_cache = None
    if CACHE_NDCG_ON_DEVICE and device.type == "cuda":
        cache_t0 = time.time()
        try:
            ndcg_cache = prepare_ndcg_cache(val_dict, train_csr, NDCG_K, device, val_users=val_users)
            batch_count = len(ndcg_cache.batches)
            print(
                f"  Validation cache staged on device: {batch_count} batches "
                f"({time.time() - cache_t0:.1f}s)",
                flush=True,
            )
        except RuntimeError as exc:
            print(f"  Validation cache staging failed, falling back to host-driven eval: {exc}", flush=True)
            ndcg_cache = None
            if torch.cuda.is_available():
                torch.cuda.empty_cache()

    best_ndcg = 0.0
    saved_best = False
    patience_counter = 0
    patience = patience_override if patience_override is not None else PATIENCE
    start_epoch = 0
    total_batches = (len(train_users) + BATCH_SIZE - 1) // BATCH_SIZE
    epoch_batches = min(total_batches, MAX_TRAIN_BATCHES) if MAX_TRAIN_BATCHES > 0 else total_batches
    epoch_examples = min(len(train_users), epoch_batches * BATCH_SIZE)

    # Resume from checkpoint
    checkpoint_path = os.path.join(OUTPUT_DIR, "checkpoint.pt")
    best_model_path = os.path.join(OUTPUT_DIR, "best_model.pt")
    if resume and os.path.exists(checkpoint_path):
        ckpt = torch.load(checkpoint_path, map_location=device, weights_only=False)
        model.load_state_dict(ckpt["model"])
        optimizer.load_state_dict(ckpt["optimizer"])
        start_epoch = ckpt["epoch"] + 1
        best_ndcg = ckpt["best_ndcg"]
        patience_counter = ckpt["patience_counter"]
        print(f"\n  Resumed from checkpoint: epoch {start_epoch}, best NDCG={best_ndcg:.4f}, patience={patience_counter}/{patience}")
        del ckpt
    elif resume and os.path.exists(best_model_path):
        model.load_state_dict(torch.load(best_model_path, map_location=device, weights_only=True))
        if resume_best_ndcg is not None:
            best_ndcg = resume_best_ndcg
        print(f"\n  Resumed from best_model.pt (no optimizer state). best_ndcg floor={best_ndcg:.4f}")
        print(f"  WARNING: optimizer starts cold -- expect ~2-3 noisy epochs.")
    elif resume:
        print(f"\n  --resume specified but no checkpoint or best_model.pt found, starting fresh.")

    print(f"\nStarting XSimGCL training: {epoch_batches}/{total_batches} batches/epoch, "
          f"batch_size={BATCH_SIZE}, patience={patience}")
    print(f"  n_layers={N_GCN_LAYERS}, cl_layer={CL_LAYER}, cl_rate={CL_RATE}, cl_temp={CL_TEMP}, "
          f"cl_eps={CL_EPS}, l2_reg={L2_REG}\n", flush=True)

    if device.type == "cuda" and torch.cuda.is_available():
        torch.cuda.reset_peak_memory_stats(device)

    profiler = None
    prof_stop_after = None
    if profile:
        print(f"  PyTorch profiler: wait={profile_wait}, warmup={profile_warmup}, active={profile_active}")

    for epoch in range(start_epoch, NUM_EPOCHS):
        if profile and profiler is None and epoch == 0:
            activities = [torch.profiler.ProfilerActivity.CPU]
            if device.type == "cuda":
                activities.append(torch.profiler.ProfilerActivity.CUDA)
            profiler = torch.profiler.profile(
                activities=activities,
                schedule=torch.profiler.schedule(
                    wait=profile_wait, warmup=profile_warmup,
                    active=profile_active, repeat=1,
                ),
                record_shapes=True, profile_memory=True, with_stack=False,
                on_trace_ready=torch.profiler.tensorboard_trace_handler(OUTPUT_DIR),
            )
            profiler.start()
            prof_stop_after = profile_wait + profile_warmup + profile_active

        model.train()
        epoch_t0 = time.time()
        perm = None
        perm_np = None
        epoch_train_users = None
        epoch_train_items = None
        all_negs = None
        epoch_users_t = None
        epoch_pos_items_t = None
        epoch_neg_items_t = None

        if gpu_sampler is not None:
            perm = torch.randperm(len(train_users), device=device)[:epoch_examples]
        else:
            # Pre-sample all negatives for the epoch (SSLRec pattern: resample each epoch)
            sampler_t0 = time.time()
            all_negs = sample_epoch_negatives(
                train_users,
                train_csr,
                num_items,
                NEG_SAMPLE_CHUNK_SIZE,
            )
            print(f"  Epoch {epoch + 1}: negative sampling {time.time() - sampler_t0:.1f}s", flush=True)
            perm_np = torch.randperm(len(train_users), device="cpu").numpy()[:epoch_examples]
            epoch_train_users = train_users[perm_np]
            epoch_train_items = train_items[perm_np]
            epoch_negs = all_negs[perm_np]
            del all_negs
            all_negs = epoch_negs
            if STAGE_CPU_SAMPLER_EPOCH_ON_DEVICE and device.type == "cuda":
                stage_t0 = time.time()
                try:
                    epoch_users_t = torch.from_numpy(
                        epoch_train_users.astype(np.int64, copy=False)
                    ).to(device)
                    epoch_pos_items_t = torch.from_numpy(
                        epoch_train_items.astype(np.int64, copy=False)
                    ).to(device)
                    epoch_neg_items_t = torch.from_numpy(
                        all_negs.astype(np.int64, copy=False)
                    ).to(device)
                    print(
                        f"  Epoch {epoch + 1}: staged CPU-sampler epoch on device "
                        f"({time.time() - stage_t0:.1f}s)",
                        flush=True,
                    )
                except RuntimeError as exc:
                    print(
                        f"  Epoch {epoch + 1}: device staging failed, using per-batch copies: {exc}",
                        flush=True,
                    )
                    epoch_users_t = None
                    epoch_pos_items_t = None
                    epoch_neg_items_t = None
                    if torch.cuda.is_available():
                        torch.cuda.empty_cache()

        epoch_bpr_loss = 0.0
        epoch_cl_loss = 0.0
        epoch_reg_loss = 0.0
        epoch_bpr_loss_t = torch.zeros((), device=device)
        epoch_cl_loss_t = torch.zeros((), device=device)
        epoch_reg_loss_t = torch.zeros((), device=device)
        num_batches = 0

        for batch_start in range(0, epoch_examples, BATCH_SIZE):
            if MAX_TRAIN_BATCHES > 0 and num_batches >= MAX_TRAIN_BATCHES:
                break
            batch_end = min(batch_start + BATCH_SIZE, epoch_examples)
            bs = batch_end - batch_start

            if gpu_sampler is not None:
                batch_idx = perm[batch_start:batch_end]
                users_t = train_users_t_full[batch_idx]
                pos_items_t = train_items_t_full[batch_idx]
                neg_items_t = gpu_sampler.sample(users_t)
                cl_users = torch.unique(users_t)
                cl_items = torch.unique(pos_items_t)
            else:
                batch_users_np = epoch_train_users[batch_start:batch_end]
                batch_items_np = epoch_train_items[batch_start:batch_end]
                if epoch_users_t is not None:
                    users_t = epoch_users_t[batch_start:batch_end]
                    pos_items_t = epoch_pos_items_t[batch_start:batch_end]
                    neg_items_t = epoch_neg_items_t[batch_start:batch_end]
                else:
                    users_t = torch.from_numpy(batch_users_np).long().to(device)
                    pos_items_t = torch.from_numpy(batch_items_np).long().to(device)
                    neg_items_t = torch.from_numpy(all_negs[batch_start:batch_end]).long().to(device)
                cl_users = torch.unique(users_t)
                cl_items = torch.unique(pos_items_t)

            amp_ctx = (
                torch.autocast(device_type="cuda", dtype=torch.bfloat16)
                if USE_AMP_BF16 and device.type == "cuda"
                else contextlib.nullcontext()
            )
            with amp_ctx:
                user_emb, item_emb, user_cl_emb, item_cl_emb = model(
                    graph,
                    perturb_eps=CL_EPS,
                    return_cl=True,
                )

                # BPR loss on final perturbed embeddings
                anc = user_emb[users_t]
                pos = item_emb[pos_items_t]
                neg = item_emb[neg_items_t]
                loss_bpr = bpr_loss(anc, pos, neg) / bs

                # XSimGCL contrastive loss: final representation vs selected layer.
                loss_cl = (
                    infonce_loss(user_emb[cl_users], user_cl_emb[cl_users], CL_TEMP)
                    + infonce_loss(item_emb[cl_items], item_cl_emb[cl_items], CL_TEMP)
                )

                # L2 on raw (ego) embeddings, squared norm (SSLRec reference)
                loss_reg = L2_REG * (
                    model.user_embeds[users_t].norm(2).pow(2)
                    + model.item_embeds[pos_items_t].norm(2).pow(2)
                ) / bs

                loss = loss_bpr + CL_RATE * loss_cl + loss_reg

            optimizer.zero_grad(set_to_none=True)
            loss.backward()
            optimizer.step()

            epoch_bpr_loss_t = epoch_bpr_loss_t + loss_bpr.detach()
            epoch_cl_loss_t = epoch_cl_loss_t + loss_cl.detach()
            epoch_reg_loss_t = epoch_reg_loss_t + loss_reg.detach()
            num_batches += 1

            if profiler is not None:
                profiler.step()
                if num_batches == prof_stop_after:
                    profiler.stop()
                    profiler = None
                    print("  PyTorch profiler trace captured.", flush=True)

            if num_batches == 1 and epoch == 0 and not profile:
                gpu_mem = _gpu_mem_gb(device)
                if gpu_mem is not None:
                    print(
                        f"    gpu mem after first batch: allocated={gpu_mem['allocated']:.1f} GB "
                        f"reserved={gpu_mem['reserved']:.1f} GB peak={gpu_mem['peak_allocated']:.1f} GB "
                        f"free={gpu_mem['free']:.1f}/{gpu_mem['total']:.1f} GB",
                        flush=True,
                    )

            if num_batches == 1 or num_batches % 100 == 0:
                epoch_bpr_loss = float(epoch_bpr_loss_t.item())
                epoch_cl_loss = float(epoch_cl_loss_t.item())
                epoch_reg_loss = float(epoch_reg_loss_t.item())
                elapsed = time.time() - epoch_t0
                bps = num_batches / elapsed
                eta = (epoch_batches - num_batches) / bps
                print(
                    f"  Epoch {epoch + 1}: batch {num_batches}/{epoch_batches} "
                    f"bpr={epoch_bpr_loss / num_batches:.4f} "
                    f"cl={epoch_cl_loss / num_batches:.4f} "
                    f"({bps:.1f} batch/s, ETA {eta:.0f}s)",
                    flush=True,
                )

        epoch_bpr_loss = float(epoch_bpr_loss_t.item())
        epoch_cl_loss = float(epoch_cl_loss_t.item())
        epoch_reg_loss = float(epoch_reg_loss_t.item())
        avg_bpr = epoch_bpr_loss / max(num_batches, 1)
        avg_cl = epoch_cl_loss / max(num_batches, 1)
        avg_reg = epoch_reg_loss / max(num_batches, 1)
        train_elapsed = time.time() - epoch_t0
        del epoch_bpr_loss_t, epoch_cl_loss_t, epoch_reg_loss_t
        del epoch_users_t, epoch_pos_items_t, epoch_neg_items_t
        del epoch_train_users, epoch_train_items, all_negs, perm, perm_np
        if torch.cuda.is_available():
            torch.cuda.empty_cache()

        if (epoch + 1) % VALIDATE_EVERY != 0:
            print(
                f"Epoch {epoch + 1:3d}/{NUM_EPOCHS} | "
                f"BPR: {avg_bpr:.4f} CL: {avg_cl:.4f} Reg: {avg_reg:.4f} | "
                f"Time: {train_elapsed:.1f}s | validation skipped",
                flush=True,
            )
            continue

        # Validation — use propagated embeddings (not raw params)
        model.eval()
        with torch.no_grad():
            val_user_emb, val_item_emb = model(graph, perturb_eps=0.0)
        val_ndcg = ndcg_at_k(model, val_dict, train_csr, NDCG_K, device,
                             val_users=val_users, user_emb=val_user_emb, item_emb=val_item_emb,
                             cache=ndcg_cache)
        elapsed = time.time() - epoch_t0

        print(
            f"Epoch {epoch + 1:3d}/{NUM_EPOCHS} | "
            f"BPR: {avg_bpr:.4f} CL: {avg_cl:.4f} Reg: {avg_reg:.4f} | "
            f"NDCG@{NDCG_K}: {val_ndcg:.4f} | Time: {elapsed:.1f}s"
        )

        if val_ndcg > best_ndcg:
            best_ndcg = val_ndcg
            saved_best = True
            patience_counter = 0
            torch.save(model.state_dict(), os.path.join(OUTPUT_DIR, "best_model.pt"))
            torch.save(
                {"user_emb": val_user_emb.cpu(), "item_emb": val_item_emb.cpu()},
                os.path.join(OUTPUT_DIR, "best_embeddings.pt"),
            )
            print("  -> New best! Saved model.")
        else:
            patience_counter += 1
            if patience_counter >= patience:
                print(f"  Early stopping at epoch {epoch + 1} (patience {patience})")
                break

        # Save full checkpoint for resume
        torch.save({
            "epoch": epoch,
            "model": model.state_dict(),
            "optimizer": optimizer.state_dict(),
            "best_ndcg": best_ndcg,
            "patience_counter": patience_counter,
        }, os.path.join(OUTPUT_DIR, "checkpoint.pt"))

    best_model_path = os.path.join(OUTPUT_DIR, "best_model.pt")
    if not saved_best:
        torch.save(model.state_dict(), best_model_path)
        print("  Validation did not run; saved final model for this run.")
    model.load_state_dict(torch.load(best_model_path, map_location=device, weights_only=True))
    print(f"\nTraining complete. Best NDCG@{NDCG_K}: {best_ndcg:.4f}")
    return model


if __name__ == "__main__":
    if not torch.cuda.is_available() and "HSA_OVERRIDE_GFX_VERSION" not in os.environ:
        import subprocess as _sp
        try:
            out = _sp.run(["rocminfo"], capture_output=True, text=True, timeout=5)
            if "gfx" in out.stdout:
                print(
                    "WARNING: ROCm detected but HSA_OVERRIDE_GFX_VERSION not set. "
                    "Use run_pipeline.py --device rocm or export "
                    "HSA_OVERRIDE_GFX_VERSION=10.3.0 before running.",
                    file=sys.stderr,
                )
        except (FileNotFoundError, _sp.TimeoutExpired):
            pass
    train()
