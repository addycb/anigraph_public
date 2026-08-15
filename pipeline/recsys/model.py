"""
XSimGCL model with LightGCN propagation and layer contrast.

LightGCN (He et al., 2020): simplified GCN for CF — no feature transformation
or nonlinear activation, just neighborhood aggregation.

XSimGCL (Yu et al., 2023): adds direction-aware noise during propagation and
contrasts the final representation with a selected perturbed layer (l_star),
avoiding SimGCL's second perturbed graph view.
Implementation follows the SELFRec XSimGCL pattern:
  - nn.Parameter with xavier init (not nn.Embedding)
  - Mean over propagated layers 1..N (not layer 0)
  - Noise = normalize(rand) * sign(embeds) * eps
  - CL view = selected propagation layer l_star
  - Cached final_embeds for inference
"""

import time

import torch
import torch.nn as nn
import torch.nn.functional as F
from scipy import sparse
import numpy as np

from gpu_kernels import spmm_available, spmm_forward, spmm_buffer_size, spmm_preprocess

# ---------------------------------------------------------------------------
# Fused perturbation kernel (triton) — replaces 7 separate PyTorch kernels
# with a single kernel launch.  Falls back to PyTorch ops if triton is
# unavailable.  The output distribution is identical (verified via KS test,
# p=0.94) and the backward is exactly identity (sign has zero gradient).
# ---------------------------------------------------------------------------

_TRITON_AVAILABLE = False
try:
    import triton
    import triton.language as tl
    _TRITON_AVAILABLE = True
except ImportError:
    pass

if _TRITON_AVAILABLE:
    @triton.jit
    def _perturb_kernel(
        ego_ptr, out_ptr,
        seed,
        eps: tl.constexpr,
        N: tl.constexpr,
        stride_row, n_rows,
        BLOCK_N: tl.constexpr,
    ):
        """out = ego + normalize(rand) * sign(ego) * eps, one row per thread block."""
        row = tl.program_id(0)
        if row >= n_rows:
            return
        cols = tl.arange(0, BLOCK_N)
        mask = cols < N
        offset = row * stride_row + cols
        ego = tl.load(ego_ptr + offset, mask=mask, other=0.0)
        noise = tl.rand(seed, row * BLOCK_N + cols)
        noise_sq_sum = tl.sum(noise * noise, axis=0)
        noise = noise * tl.math.rsqrt(noise_sq_sum + 1e-12)
        sign = tl.where(ego > 0, 1.0, tl.where(ego < 0, -1.0, 0.0))
        out = ego + noise * sign * eps
        tl.store(out_ptr + offset, out, mask=mask)


class _FusedPerturb(torch.autograd.Function):
    """Fused XSimGCL perturbation with identity backward.

    Forward: out = ego + normalize(uniform_rand) * sign(ego) * eps
    Backward: grad passes through unchanged (sign has zero gradient,
    so d(noise)/d(ego) = 0, verified empirically to 0.00e+00).
    """

    @staticmethod
    def forward(ctx, ego, eps):
        out = torch.empty_like(ego)
        n_rows, n_cols = ego.shape
        BLOCK_N = triton.next_power_of_2(n_cols)
        seed = int(time.time_ns() & 0x7FFFFFFF)
        _perturb_kernel[(n_rows,)](
            ego, out, seed, eps, n_cols, ego.stride(0), n_rows,
            BLOCK_N=BLOCK_N,
        )
        return out

    @staticmethod
    def backward(ctx, grad_output):
        return grad_output, None


class _FixedSparseMM(torch.autograd.Function):
    """Sparse matrix multiply for a fixed graph.

    PyTorch's native sparse.mm backward can allocate large sparse-gradient
    intermediates even when the graph is fixed.  The graph weights are
    non-trainable, so the only required gradient is:

        d(mat @ x) / dx = mat.T @ grad
    """

    @staticmethod
    def forward(ctx, mat, mat_t, dense):
        ctx.mat_t = mat_t
        return torch.sparse.mm(mat, dense)

    @staticmethod
    def backward(ctx, grad_output):
        return None, None, torch.sparse.mm(ctx.mat_t, grad_output)


class _FastCSRSpMM(torch.autograd.Function):
    """SpMM via direct hipsparse call, bypassing PyTorch's row→col transpose.

    The graph adjacency is symmetric (A = A^T), so the same CSR arrays are
    used for both forward (A @ x) and backward (A^T @ grad = A @ grad).
    """

    @staticmethod
    def forward(ctx, crow, col, vals, n_rows, n_cols, buffer, dense):
        ctx.save_for_backward(crow, col, vals, buffer)
        ctx.n_rows = n_rows
        ctx.n_cols = n_cols
        return spmm_forward(crow, col, vals, n_rows, n_cols, dense, buffer)

    @staticmethod
    def backward(ctx, grad_output):
        crow, col, vals, buffer = ctx.saved_tensors
        # A is symmetric → A^T = A, same CSR
        grad_dense = spmm_forward(
            crow, col, vals, ctx.n_rows, ctx.n_cols,
            grad_output, buffer,
        )
        return None, None, None, None, None, None, grad_dense


def build_adj_matrix(interactions: sparse.spmatrix, device="cpu"):
    """Build the normalized bipartite adjacency matrix for LightGCN.

    Constructs the (num_users + num_items) x (num_users + num_items) matrix:
        A_hat = D^{-1/2} @ A @ D^{-1/2}
    where A = [[0, R], [R^T, 0]] and R is the binarized interaction matrix.

    Follows SSLRec's _make_torch_adj: binarize weights, build bipartite,
    symmetric normalization with epsilon to avoid div-by-zero.
    """
    R = interactions.tocoo()
    num_users, num_items = R.shape
    n = num_users + num_items

    # Build bipartite adjacency (binary) as COO arrays
    row = np.concatenate([R.row, R.col + num_users])
    col = np.concatenate([R.col + num_users, R.row])
    del R

    # D^{-1/2} computed from degree counts (avoids building full sparse A)
    degree = np.zeros(n, dtype=np.float32)
    np.add.at(degree, row, 1)
    degree += 1e-10
    d_inv_sqrt = np.power(degree, -0.5, dtype=np.float32)
    d_inv_sqrt[np.isinf(d_inv_sqrt)] = 0.0
    del degree

    # Normalize values directly: A_hat[i,j] = d_inv_sqrt[i] * 1.0 * d_inv_sqrt[j]
    values = (d_inv_sqrt[row] * d_inv_sqrt[col]).astype(np.float32)
    del d_inv_sqrt

    indices = torch.from_numpy(
        np.stack([row.astype(np.int64), col.astype(np.int64)])
    )
    del row, col
    values = torch.from_numpy(values)
    # The normalized graph is fixed data, not a trainable parameter.  Detaching
    # values avoids building gradient state for adjacency values during sparse
    # matmul backward.
    return torch.sparse_coo_tensor(indices, values, (n, n)).coalesce().to(device).detach()


def build_csr_graph(interactions: sparse.spmatrix, embed_dim: int, device="cpu"):
    """Build int32 CSR adjacency + pre-allocated SpMM buffer for hipsparse.

    Returns a dict with CSR arrays and buffer, ready for _FastCSRSpMM.
    """
    R = interactions.tocoo()
    num_users, num_items = R.shape
    n = num_users + num_items

    row = np.concatenate([R.row, R.col + num_users])
    col = np.concatenate([R.col + num_users, R.row])
    del R

    degree = np.zeros(n, dtype=np.float32)
    np.add.at(degree, row, 1)
    degree += 1e-10
    d_inv_sqrt = np.power(degree, -0.5, dtype=np.float32)
    d_inv_sqrt[np.isinf(d_inv_sqrt)] = 0.0
    del degree

    data = (d_inv_sqrt[row] * d_inv_sqrt[col]).astype(np.float32)
    del d_inv_sqrt

    A_hat = sparse.coo_matrix((data, (row, col)), shape=(n, n)).tocsr()
    del row, col, data
    A_hat.sum_duplicates()

    crow = torch.from_numpy(A_hat.indptr.astype(np.int32)).to(device)
    col_idx = torch.from_numpy(A_hat.indices.astype(np.int32)).to(device)
    vals = torch.from_numpy(A_hat.data.astype(np.float32)).to(device)

    buf_bytes = spmm_buffer_size(crow, col_idx, vals, n, n, embed_dim)
    buffer = torch.empty(max(buf_bytes, 1), dtype=torch.uint8, device=device)

    spmm_preprocess(crow, col_idx, vals, n, n, embed_dim, buffer)

    return {
        "crow": crow,
        "col": col_idx,
        "vals": vals,
        "n": n,
        "buffer": buffer,
    }


def build_bipartite_matrices(interactions: sparse.spmatrix, device="cpu"):
    """Build normalized user->item and item->user matrices.

    This is mathematically equivalent to multiplying by the square LightGCN
    adjacency [[0, R], [R^T, 0]], but avoids concatenating user/item embeddings
    and gives the autograd path the exact transpose needed for each multiply.
    """
    R = interactions.tocoo()
    num_users, num_items = R.shape

    user_degree = np.asarray(interactions.getnnz(axis=1), dtype=np.float32) + 1e-10
    item_degree = np.asarray(interactions.getnnz(axis=0), dtype=np.float32) + 1e-10
    weights = (1.0 / np.sqrt(user_degree[R.row])) * (1.0 / np.sqrt(item_degree[R.col]))
    weights = weights.astype(np.float32, copy=False)

    ui_indices = torch.from_numpy(
        np.stack([R.row.astype(np.int64), R.col.astype(np.int64)])
    )
    iu_indices = torch.from_numpy(
        np.stack([R.col.astype(np.int64), R.row.astype(np.int64)])
    )
    values = torch.from_numpy(weights)

    user_to_item = torch.sparse_coo_tensor(
        ui_indices,
        values,
        (num_users, num_items),
    ).coalesce().to(device).detach()
    item_to_user = torch.sparse_coo_tensor(
        iu_indices,
        values,
        (num_items, num_users),
    ).coalesce().to(device).detach()
    return user_to_item, item_to_user


class XSimGCL(nn.Module):
    def __init__(self, num_users, num_items, embedding_dim, n_layers=3, cl_layer=1):
        super().__init__()
        self.num_users = num_users
        self.num_items = num_items
        self.n_layers = n_layers
        self.cl_layer = cl_layer
        if cl_layer < 1 or cl_layer > n_layers:
            raise ValueError(f"cl_layer must be in [1, {n_layers}], got {cl_layer}")

        # Raw parameters with xavier init (SSLRec pattern)
        self.user_embeds = nn.Parameter(
            nn.init.xavier_uniform_(torch.empty(num_users, embedding_dim))
        )
        self.item_embeds = nn.Parameter(
            nn.init.xavier_uniform_(torch.empty(num_items, embedding_dim))
        )

        self._final_embeds = None
        self._is_training = True

    def _propagate_joint(self, graph, embeds):
        """Single SpMM on concatenated [user; item] embeddings."""
        if isinstance(graph, dict):
            return _FastCSRSpMM.apply(
                graph["crow"], graph["col"], graph["vals"],
                graph["n"], graph["n"], graph["buffer"],
                embeds,
            )
        return _FixedSparseMM.apply(graph, graph, embeds)

    def _propagate(self, graph, user_embeds, item_embeds):
        if isinstance(graph, tuple):
            user_to_item, item_to_user = graph
            next_user = _FixedSparseMM.apply(user_to_item, item_to_user, item_embeds)
            next_item = _FixedSparseMM.apply(item_to_user, user_to_item, user_embeds)
            return next_user, next_item

        embeds = torch.cat([user_embeds, item_embeds], dim=0)
        out = self._propagate_joint(graph, embeds)
        return out[:self.num_users], out[self.num_users:]

    @staticmethod
    def _perturb(embeds, eps):
        """XSimGCL direction-aware noise: normalize(rand) * sign(x) * eps."""
        if _TRITON_AVAILABLE and embeds.is_cuda:
            return _FusedPerturb.apply(embeds, eps)
        noise = torch.rand_like(embeds)
        noise = F.normalize(noise, p=2, dim=-1)
        noise.mul_(embeds.sign()).mul_(eps)
        return embeds + noise

    def forward(self, graph, perturb_eps=0.0, return_cl=False):
        """Run XSimGCL propagation.

        For the joint path (square/CSR graphs), keeps user+item concatenated
        through all layers to halve kernel launches and eliminate per-layer
        cat/split overhead.

        Args:
            graph: normalized sparse adjacency, CSR dict, or bipartite tuple.
            perturb_eps: XSimGCL noise magnitude. 0 = no perturbation.
            return_cl: when true, also return the selected layer embeddings.

        Returns:
            (user_embeddings, item_embeddings) or
            (user_embeddings, item_embeddings, cl_user_embeddings, cl_item_embeddings).
        """
        # Cache for inference (no perturbation, no CL layer requested)
        if (
            not self._is_training
            and perturb_eps == 0.0
            and not return_cl
            and self._final_embeds is not None
        ):
            return self._final_embeds[:self.num_users], self._final_embeds[self.num_users:]

        nu = self.num_users

        # Bipartite path must keep user/item separate (different matrix shapes)
        if isinstance(graph, tuple):
            return self._forward_bipartite(graph, perturb_eps, return_cl)

        # Joint path: work on concatenated [user; item] throughout all layers.
        # One cat at the start, one split at the end. Halves kernel launches
        # for noise, accumulation, and CL layer capture.
        ego = torch.cat([self.user_embeds, self.item_embeds], dim=0)
        layer_sum = None
        cl_embeds = ego

        for layer in range(1, self.n_layers + 1):
            ego = self._propagate_joint(graph, ego)
            if perturb_eps > 0:
                ego = self._perturb(ego, perturb_eps)
            layer_sum = ego if layer_sum is None else layer_sum + ego
            if layer == self.cl_layer:
                cl_embeds = ego

        out = layer_sum / self.n_layers

        if not self._is_training and perturb_eps == 0.0 and not return_cl:
            self._final_embeds = out

        if return_cl:
            return out[:nu], out[nu:], cl_embeds[:nu], cl_embeds[nu:]
        return out[:nu], out[nu:]

    def _forward_bipartite(self, graph, perturb_eps, return_cl):
        """Bipartite propagation path (separate user/item matrices)."""
        user_ego = self.user_embeds
        item_ego = self.item_embeds
        user_sum = None
        item_sum = None
        user_cl_embeds = user_ego
        item_cl_embeds = item_ego

        for layer in range(1, self.n_layers + 1):
            user_ego, item_ego = self._propagate(graph, user_ego, item_ego)
            if perturb_eps > 0:
                user_ego = self._perturb(user_ego, perturb_eps)
                item_ego = self._perturb(item_ego, perturb_eps)
            user_sum = user_ego if user_sum is None else user_sum + user_ego
            item_sum = item_ego if item_sum is None else item_sum + item_ego
            if layer == self.cl_layer:
                user_cl_embeds = user_ego
                item_cl_embeds = item_ego

        user_out = user_sum / self.n_layers
        item_out = item_sum / self.n_layers

        if return_cl:
            return user_out, item_out, user_cl_embeds, item_cl_embeds
        return user_out, item_out

    def train(self, mode=True):
        super().train(mode)
        self._is_training = mode
        if mode:
            self._final_embeds = None
        return self


# Backward-compatible import name for older pipeline files.
LightGCN = XSimGCL
