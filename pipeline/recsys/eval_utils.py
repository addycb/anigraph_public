"""Shared validation helpers for fair model comparisons."""

from scipy import sparse
import numpy as np
import os
import torch
from dataclasses import dataclass


@dataclass
class NDCGBatchCache:
    users_t: torch.Tensor
    seen_row_t: torch.Tensor
    seen_col_t: torch.Tensor
    val_items_t: torch.Tensor
    ideal_dcg_t: torch.Tensor


@dataclass
class NDCGCache:
    discounts_t: torch.Tensor
    batches: list[NDCGBatchCache]


def prepare_ndcg_cache(val_dict, train_csr, k, device, val_users=None):
    """Pre-stage validation metadata on device for repeated NDCG evals.

    This is an additive fast path for high-VRAM GPUs. It keeps the fixed
    validation user batches, seen-item masks, and held-out item lists resident
    on device so per-epoch validation avoids repeated CPU assembly/transfers.
    """
    if val_users is None:
        all_val_users = list(val_dict.keys())
        if len(all_val_users) > 50_000:
            rng = np.random.RandomState(42)
            val_users = list(rng.choice(all_val_users, 50_000, replace=False))
        else:
            val_users = all_val_users

    discounts_t = torch.as_tensor(
        1.0 / np.log2(np.arange(2, k + 2)),
        dtype=torch.float32,
        device=device,
    )
    indptr = train_csr.indptr
    indices = train_csr.indices
    batch_sz = int(os.getenv("NDCG_BATCH_SIZE", "128"))
    batches: list[NDCGBatchCache] = []

    for batch_start in range(0, len(val_users), batch_sz):
        batch_end = min(batch_start + batch_sz, len(val_users))
        batch_users = val_users[batch_start:batch_end]
        bs = len(batch_users)

        row_idx = []
        col_idx = []
        max_val = 0
        batch_lists = []
        ideal_dcg = np.zeros(bs, dtype=np.float32)
        for i, u in enumerate(batch_users):
            cols = indices[indptr[u]:indptr[u + 1]]
            if len(cols):
                row_idx.append(np.full(len(cols), i, dtype=np.int32))
                col_idx.append(cols.astype(np.int64, copy=False))
            held = sorted(val_dict[u])
            batch_lists.append(held)
            max_val = max(max_val, len(held))
            capped = min(len(held), k)
            if capped > 0:
                ideal_dcg[i] = float((1.0 / np.log2(np.arange(2, capped + 2))).sum())

        val_items = np.full((bs, max_val if max_val > 0 else 1), -1, dtype=np.int64)
        for i, held in enumerate(batch_lists):
            if held:
                val_items[i, :len(held)] = held

        if row_idx:
            seen_row = np.concatenate(row_idx)
            seen_col = np.concatenate(col_idx)
            seen_row_t = torch.from_numpy(seen_row).long().to(device)
            seen_col_t = torch.from_numpy(seen_col).long().to(device)
        else:
            seen_row_t = torch.empty(0, dtype=torch.long, device=device)
            seen_col_t = torch.empty(0, dtype=torch.long, device=device)

        batches.append(
            NDCGBatchCache(
                users_t=torch.as_tensor(batch_users, dtype=torch.long, device=device),
                seen_row_t=seen_row_t,
                seen_col_t=seen_col_t,
                val_items_t=torch.from_numpy(val_items).long().to(device),
                ideal_dcg_t=torch.from_numpy(ideal_dcg).to(device),
            )
        )

    return NDCGCache(discounts_t=discounts_t, batches=batches)


def time_split_validation(interactions: sparse.coo_matrix, ratio: float):
    """Split interactions by taking the last `ratio` fraction per user as validation."""
    rows = interactions.row
    cols = interactions.col
    data = interactions.data
    n = len(rows)

    unique_users, start_indices = np.unique(rows, return_index=True)
    end_indices = np.empty_like(start_indices)
    end_indices[:-1] = start_indices[1:]
    end_indices[-1] = n

    train_mask = np.ones(n, dtype=bool)
    val_dict = {}

    for i in range(len(unique_users)):
        u = int(unique_users[i])
        start = int(start_indices[i])
        end = int(end_indices[i])
        count = end - start
        n_val = max(1, int(count * ratio))

        val_start = end - n_val
        train_mask[val_start:end] = False
        val_dict[u] = set(cols[val_start:end].tolist())

    train_coo = sparse.coo_matrix(
        (data[train_mask], (rows[train_mask], cols[train_mask])),
        shape=interactions.shape,
    )
    return train_coo, val_dict


def ndcg_at_k(model, val_dict, train_csr, k, device, val_users=None,
              user_emb=None, item_emb=None, cache: NDCGCache | None = None):
    """Compute NDCG@K on validation set.

    If user_emb/item_emb are provided, uses those directly.
    Otherwise falls back to model.user_embeds/model.item_embeds (raw params).
    """
    model.eval()
    if user_emb is None or item_emb is None:
        with torch.no_grad():
            if hasattr(model, 'user_embedding'):
                user_emb = model.user_embedding.weight
                item_emb = model.item_embedding.weight
            else:
                user_emb = model.user_embeds
                item_emb = model.item_embeds

    if cache is not None:
        ndcgs = []
        for batch in cache.batches:
            u_emb = user_emb[batch.users_t]
            scores = u_emb @ item_emb.T
            if batch.seen_row_t.numel() > 0:
                scores[batch.seen_row_t, batch.seen_col_t] = -1e9

            topk_indices = torch.topk(scores, k, dim=1).indices
            hits = (topk_indices.unsqueeze(-1) == batch.val_items_t.unsqueeze(1)).any(dim=2).float()
            dcg = (hits * cache.discounts_t.unsqueeze(0)).sum(dim=1)
            batch_ndcg = torch.where(
                batch.ideal_dcg_t > 0,
                dcg / batch.ideal_dcg_t,
                torch.zeros_like(dcg),
            )
            ndcgs.extend(batch_ndcg.detach().cpu().tolist())
        return np.mean(ndcgs)

    ndcgs = []
    if val_users is None:
        all_val_users = list(val_dict.keys())
        if len(all_val_users) > 50_000:
            rng = np.random.RandomState(42)
            val_users = list(rng.choice(all_val_users, 50_000, replace=False))
        else:
            val_users = all_val_users

    discounts = 1.0 / np.log2(np.arange(2, k + 2))

    val_item_lists = [sorted(val_dict[u]) for u in val_users]
    val_counts = np.array([len(v) for v in val_item_lists], dtype=np.int32)
    max_val = max(val_counts) if len(val_counts) else 0

    indptr = train_csr.indptr
    indices = train_csr.indices

    batch_sz = int(os.getenv("NDCG_BATCH_SIZE", "128"))
    for batch_start in range(0, len(val_users), batch_sz):
        batch_end = min(batch_start + batch_sz, len(val_users))
        batch_users = val_users[batch_start:batch_end]
        bs = len(batch_users)
        u_emb = user_emb[batch_users]
        scores = u_emb @ item_emb.T

        row_idx = []
        col_idx = []
        for i, u in enumerate(batch_users):
            cols = indices[indptr[u]:indptr[u + 1]]
            row_idx.append(np.full(len(cols), i, dtype=np.int32))
            col_idx.append(cols)
        if row_idx:
            row_idx = np.concatenate(row_idx)
            col_idx = np.concatenate(col_idx)
            scores[torch.from_numpy(row_idx).long(), torch.from_numpy(col_idx).long()] = -1e9

        _, topk_indices = torch.topk(scores, k, dim=1)
        topk_np = topk_indices.cpu().numpy()

        batch_val_counts = val_counts[batch_start:batch_end]
        batch_val_padded = np.zeros((bs, max_val), dtype=np.int64)
        for i in range(bs):
            c = batch_val_counts[i]
            batch_val_padded[i, :c] = val_item_lists[batch_start + i][:c]

        hits = np.zeros((bs, k), dtype=np.float64)
        for j in range(k):
            col = topk_np[:, j:j+1]
            hits[:, j] = np.any(col == batch_val_padded[:, :max_val], axis=1)

        dcg = (hits * discounts[np.newaxis, :]).sum(axis=1)
        capped = np.minimum(batch_val_counts, k)
        idcg = np.array([discounts[:c].sum() for c in capped])
        batch_ndcg = np.where(idcg > 0, dcg / idcg, 0.0)
        ndcgs.extend(batch_ndcg.tolist())

    return np.mean(ndcgs)
