/**
 * Custom SpMM that calls hipsparse directly with the fast NT row_split
 * algorithm, avoiding PyTorch's expensive row->column layout conversion.
 *
 * PyTorch's COO sparse.mm path:
 *   1. Transpose dense input to column-major (260ms at 951K x 256)
 *   2. COO->CSR conversion (0.7ms)
 *   3. rocsparse csrmmnt_row_split kernel (217ms)
 *   4. Copy output (small)
 *   Total: ~490ms
 *
 * This extension:
 *   1. Pre-built int32 CSR (no conversion)
 *   2. Direct hipsparse call with pre-allocated buffer + preprocess
 *   3. Output in column-major, returned as a transposed view (no copy)
 *   Total: ~217ms + small overhead
 */

#include <torch/extension.h>
#include <c10/hip/HIPStream.h>
#include <hipsparse/hipsparse.h>

#define CHECK_HIPSPARSE(expr) \
    do { \
        hipsparseStatus_t _st = (expr); \
        TORCH_CHECK(_st == HIPSPARSE_STATUS_SUCCESS, \
            "hipsparse error: ", hipsparseGetErrorString(_st)); \
    } while (0)

// Lazy-initialized handle bound to the current HIP stream.
static hipsparseHandle_t g_handle = nullptr;

static hipsparseHandle_t get_handle() {
    if (!g_handle) {
        CHECK_HIPSPARSE(hipsparseCreate(&g_handle));
    }
    // Bind to PyTorch's current HIP stream so work is ordered correctly.
    CHECK_HIPSPARSE(hipsparseSetStream(
        g_handle, c10::hip::getCurrentHIPStream().stream()));
    return g_handle;
}

// ---------------------------------------------------------------------------
// Persistent descriptor cache for preprocessed SpMM
// ---------------------------------------------------------------------------
// The sparse matrix structure (CSR indices/values) and dimensions are fixed
// across all forward/backward calls.  We create descriptors once, call
// hipsparseSpMM_preprocess to let rocsparse analyse the sparsity pattern,
// and reuse everything.  Only the dense-matrix data pointers change per call
// (updated via hipsparseDnMatSetValues -- no descriptor rebuild needed).

struct CachedSpMM {
    hipsparseSpMatDescr_t matA = nullptr;
    hipsparseDnMatDescr_t matB = nullptr;
    hipsparseDnMatDescr_t matC = nullptr;
    int64_t m = 0, k = 0, n = 0;
    void* buffer_ptr = nullptr;
    bool ready = false;

    void destroy() {
        if (matA) { hipsparseDestroySpMat(matA); matA = nullptr; }
        if (matB) { hipsparseDestroyDnMat(matB); matB = nullptr; }
        if (matC) { hipsparseDestroyDnMat(matC); matC = nullptr; }
        buffer_ptr = nullptr;
        ready = false;
    }
};

static CachedSpMM g_cache;

// ---- Preprocess: call once at graph-build time ----

void csr_spmm_preprocess(
    torch::Tensor crow_indices,   // int32, (rows+1,)
    torch::Tensor col_indices,    // int32, (nnz,)
    torch::Tensor values,         // float32, (nnz,)
    int64_t num_rows,
    int64_t num_cols,
    int64_t embed_dim,
    torch::Tensor buffer          // pre-allocated work buffer
) {
    auto handle = get_handle();
    g_cache.destroy();

    int64_t m = num_rows, k = num_cols, n = embed_dim;
    int64_t nnz = values.size(0);
    float alpha = 1.0f, beta = 0.0f;

    // Persistent CSR descriptor -- data pointers are stable (graph is fixed)
    CHECK_HIPSPARSE(hipsparseCreateCsr(
        &g_cache.matA, m, k, nnz,
        crow_indices.data_ptr<int32_t>(),
        col_indices.data_ptr<int32_t>(),
        values.data_ptr<float>(),
        HIPSPARSE_INDEX_32I, HIPSPARSE_INDEX_32I,
        HIPSPARSE_INDEX_BASE_ZERO, HIP_R_32F));

    // Dense B descriptor: dimensions (n, k) col-major, ld = n.
    // Actual data pointer doesn't matter for preprocess -- updated each call.
    auto dummy_B = torch::empty({k, n}, values.options());
    CHECK_HIPSPARSE(hipsparseCreateDnMat(
        &g_cache.matB, n, k, n,
        dummy_B.data_ptr<float>(), HIP_R_32F, HIPSPARSE_ORDER_COL));

    // Dense C descriptor: (m, n) col-major, ld = m.
    auto dummy_C = torch::empty({n, m}, values.options());
    CHECK_HIPSPARSE(hipsparseCreateDnMat(
        &g_cache.matC, m, n, m,
        dummy_C.data_ptr<float>(), HIP_R_32F, HIPSPARSE_ORDER_COL));

    g_cache.buffer_ptr = buffer.data_ptr();

    // Preprocess: rocsparse analyses sparsity pattern (row partitioning for
    // the merge-path ALG2 kernel) and stores the result in the buffer.
    // Subsequent hipsparseSpMM calls with the same descriptors skip this work.
    CHECK_HIPSPARSE(hipsparseSpMM_preprocess(
        handle,
        HIPSPARSE_OPERATION_NON_TRANSPOSE,
        HIPSPARSE_OPERATION_TRANSPOSE,
        &alpha, g_cache.matA, g_cache.matB, &beta, g_cache.matC,
        HIP_R_32F, HIPSPARSE_SPMM_CSR_ALG2,
        g_cache.buffer_ptr));

    g_cache.m = m;
    g_cache.k = k;
    g_cache.n = n;
    g_cache.ready = true;
}

// ---- The actual SpMM implementation ----

torch::Tensor csr_spmm_forward(
    torch::Tensor crow_indices,   // int32, (rows+1,)
    torch::Tensor col_indices,    // int32, (nnz,)
    torch::Tensor values,         // float32, (nnz,)
    int64_t num_rows,
    int64_t num_cols,
    torch::Tensor dense,          // float32, (num_cols, embed_dim), row-major
    torch::Tensor buffer          // pre-allocated work buffer
) {
    auto handle = get_handle();

    int64_t m = num_rows;
    int64_t k = num_cols;
    int64_t n = dense.size(1);  // embed_dim

    float alpha = 1.0f;
    float beta = 0.0f;

    // Output: (n, m) row-major storage = (m, n) column-major for hipsparse
    auto output_storage = torch::empty({n, m}, dense.options());

    if (g_cache.ready && m == g_cache.m && k == g_cache.k && n == g_cache.n) {
        // Fast path: reuse preprocessed descriptors, just swap dense pointers
        CHECK_HIPSPARSE(hipsparseDnMatSetValues(
            g_cache.matB, dense.data_ptr<float>()));
        CHECK_HIPSPARSE(hipsparseDnMatSetValues(
            g_cache.matC, output_storage.data_ptr<float>()));

        CHECK_HIPSPARSE(hipsparseSpMM(
            handle,
            HIPSPARSE_OPERATION_NON_TRANSPOSE,
            HIPSPARSE_OPERATION_TRANSPOSE,
            &alpha, g_cache.matA, g_cache.matB, &beta, g_cache.matC,
            HIP_R_32F, HIPSPARSE_SPMM_CSR_ALG2,
            g_cache.buffer_ptr));
    } else {
        // Fallback: no cached state or dimension mismatch -- full setup
        int64_t nnz = values.size(0);

        hipsparseSpMatDescr_t matA;
        CHECK_HIPSPARSE(hipsparseCreateCsr(
            &matA, m, k, nnz,
            crow_indices.data_ptr<int32_t>(),
            col_indices.data_ptr<int32_t>(),
            values.data_ptr<float>(),
            HIPSPARSE_INDEX_32I, HIPSPARSE_INDEX_32I,
            HIPSPARSE_INDEX_BASE_ZERO, HIP_R_32F));

        hipsparseDnMatDescr_t matB;
        CHECK_HIPSPARSE(hipsparseCreateDnMat(
            &matB, n, k, n,
            dense.data_ptr<float>(), HIP_R_32F, HIPSPARSE_ORDER_COL));

        hipsparseDnMatDescr_t matC;
        CHECK_HIPSPARSE(hipsparseCreateDnMat(
            &matC, m, n, m,
            output_storage.data_ptr<float>(), HIP_R_32F, HIPSPARSE_ORDER_COL));

        size_t bufferSize = 0;
        CHECK_HIPSPARSE(hipsparseSpMM_bufferSize(
            handle,
            HIPSPARSE_OPERATION_NON_TRANSPOSE,
            HIPSPARSE_OPERATION_TRANSPOSE,
            &alpha, matA, matB, &beta, matC,
            HIP_R_32F, HIPSPARSE_SPMM_CSR_ALG2,
            &bufferSize));

        void* bufferPtr = nullptr;
        if (bufferSize > 0) {
            TORCH_CHECK(
                buffer.defined() && buffer.numel() * buffer.element_size() >= static_cast<int64_t>(bufferSize),
                "SpMM buffer too small: need ", bufferSize, " bytes, got ",
                buffer.numel() * buffer.element_size());
            bufferPtr = buffer.data_ptr();
        }

        CHECK_HIPSPARSE(hipsparseSpMM(
            handle,
            HIPSPARSE_OPERATION_NON_TRANSPOSE,
            HIPSPARSE_OPERATION_TRANSPOSE,
            &alpha, matA, matB, &beta, matC,
            HIP_R_32F, HIPSPARSE_SPMM_CSR_ALG2,
            bufferPtr));

        CHECK_HIPSPARSE(hipsparseDestroySpMat(matA));
        CHECK_HIPSPARSE(hipsparseDestroyDnMat(matB));
        CHECK_HIPSPARSE(hipsparseDestroyDnMat(matC));
    }

    // The output is in (n, m) storage (column-major for hipsparse).
    // Return a contiguous (m, n) copy -- ~2ms on GPU at production scale,
    // but frees the (n, m) buffer immediately and avoids non-contiguous
    // tensors in the autograd graph (saves ~930MB peak memory).
    return output_storage.t().contiguous();
}

// Query the required buffer size for a given matrix configuration
int64_t csr_spmm_buffer_size(
    torch::Tensor crow_indices,
    torch::Tensor col_indices,
    torch::Tensor values,
    int64_t num_rows,
    int64_t num_cols,
    int64_t embed_dim
) {
    auto handle = get_handle();
    int64_t m = num_rows, k = num_cols, n = embed_dim;
    int64_t nnz = values.size(0);
    float alpha = 1.0f, beta = 0.0f;

    hipsparseSpMatDescr_t matA;
    CHECK_HIPSPARSE(hipsparseCreateCsr(
        &matA, m, k, nnz,
        crow_indices.data_ptr<int32_t>(),
        col_indices.data_ptr<int32_t>(),
        values.data_ptr<float>(),
        HIPSPARSE_INDEX_32I, HIPSPARSE_INDEX_32I,
        HIPSPARSE_INDEX_BASE_ZERO, HIP_R_32F));

    // Dummy dense descriptors for buffer size query
    auto dummy = torch::empty({k, n}, values.options());
    hipsparseDnMatDescr_t matB;
    CHECK_HIPSPARSE(hipsparseCreateDnMat(
        &matB, n, k, n,
        dummy.data_ptr<float>(), HIP_R_32F, HIPSPARSE_ORDER_COL));

    auto dummy_out = torch::empty({n, m}, values.options());
    hipsparseDnMatDescr_t matC;
    CHECK_HIPSPARSE(hipsparseCreateDnMat(
        &matC, m, n, m,
        dummy_out.data_ptr<float>(), HIP_R_32F, HIPSPARSE_ORDER_COL));

    size_t bufferSize = 0;
    CHECK_HIPSPARSE(hipsparseSpMM_bufferSize(
        handle,
        HIPSPARSE_OPERATION_NON_TRANSPOSE,
        HIPSPARSE_OPERATION_TRANSPOSE,
        &alpha, matA, matB, &beta, matC,
        HIP_R_32F, HIPSPARSE_SPMM_CSR_ALG2,
        &bufferSize));

    CHECK_HIPSPARSE(hipsparseDestroySpMat(matA));
    CHECK_HIPSPARSE(hipsparseDestroyDnMat(matB));
    CHECK_HIPSPARSE(hipsparseDestroyDnMat(matC));

    return static_cast<int64_t>(bufferSize);
}

bool hipsparse_available() {
    return true;
}

TORCH_LIBRARY(anigraph_spmm, m) {
    m.def("csr_spmm_forward", &csr_spmm_forward);
    m.def("csr_spmm_buffer_size", &csr_spmm_buffer_size);
    m.def("csr_spmm_preprocess", &csr_spmm_preprocess);
    m.def("hipsparse_available", &hipsparse_available);
}
