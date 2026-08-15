#include <ATen/ATen.h>
#include <torch/library.h>

void bitset_collision_mask_launch(
    const int64_t* users,
    const int64_t* negatives,
    const int64_t* seen_bitset,
    bool* output,
    int64_t batch_size,
    int64_t num_negatives,
    int64_t n_words);
void repair_invalid_negatives_launch(
    const int64_t* users,
    int64_t* negatives,
    const int64_t* seen_bitset,
    int64_t batch_size,
    int64_t num_negatives,
    int64_t n_words,
    int64_t num_items,
    int64_t max_rounds,
    uint64_t seed);
void sample_valid_negatives_launch(
    const int64_t* users,
    int64_t* output,
    const int64_t* seen_bitset,
    int64_t batch_size,
    int64_t n_words,
    int64_t num_items,
    uint64_t seed);

at::Tensor bitset_collision_mask(
    const at::Tensor& users,
    const at::Tensor& negatives,
    const at::Tensor& seen_bitset) {
  TORCH_CHECK(users.is_cuda(), "users must be a CUDA/HIP tensor");
  TORCH_CHECK(negatives.is_cuda(), "negatives must be a CUDA/HIP tensor");
  TORCH_CHECK(seen_bitset.is_cuda(), "seen_bitset must be a CUDA/HIP tensor");
  TORCH_CHECK(users.scalar_type() == at::kLong, "users must be int64");
  TORCH_CHECK(negatives.scalar_type() == at::kLong, "negatives must be int64");
  TORCH_CHECK(seen_bitset.scalar_type() == at::kLong, "seen_bitset must be int64");
  TORCH_CHECK(users.dim() == 1, "users must be 1D");
  TORCH_CHECK(negatives.dim() == 2, "negatives must be 2D");
  TORCH_CHECK(seen_bitset.dim() == 2, "seen_bitset must be 2D");
  TORCH_CHECK(users.size(0) == negatives.size(0), "users and negatives must align");

  auto users_contig = users.contiguous();
  auto negatives_contig = negatives.contiguous();
  auto seen_bitset_contig = seen_bitset.contiguous();

  auto output = at::empty(
      negatives_contig.sizes(),
      negatives_contig.options().dtype(at::kBool));

  bitset_collision_mask_launch(
      users_contig.data_ptr<int64_t>(),
      negatives_contig.data_ptr<int64_t>(),
      seen_bitset_contig.data_ptr<int64_t>(),
      output.data_ptr<bool>(),
      users_contig.size(0),
      negatives_contig.size(1),
      seen_bitset_contig.size(1));
  return output;
}

at::Tensor repair_invalid_negatives(
    const at::Tensor& users,
    const at::Tensor& negatives,
    const at::Tensor& seen_bitset,
    int64_t num_items,
    int64_t max_rounds,
    int64_t seed) {
  TORCH_CHECK(users.is_cuda(), "users must be a CUDA/HIP tensor");
  TORCH_CHECK(negatives.is_cuda(), "negatives must be a CUDA/HIP tensor");
  TORCH_CHECK(seen_bitset.is_cuda(), "seen_bitset must be a CUDA/HIP tensor");
  TORCH_CHECK(users.scalar_type() == at::kLong, "users must be int64");
  TORCH_CHECK(negatives.scalar_type() == at::kLong, "negatives must be int64");
  TORCH_CHECK(seen_bitset.scalar_type() == at::kLong, "seen_bitset must be int64");
  TORCH_CHECK(users.dim() == 1, "users must be 1D");
  TORCH_CHECK(negatives.dim() == 2, "negatives must be 2D");
  TORCH_CHECK(seen_bitset.dim() == 2, "seen_bitset must be 2D");
  TORCH_CHECK(users.size(0) == negatives.size(0), "users and negatives must align");
  TORCH_CHECK(num_items > 0, "num_items must be positive");
  TORCH_CHECK(max_rounds > 0, "max_rounds must be positive");

  auto users_contig = users.contiguous();
  auto negatives_contig = negatives.contiguous().clone();
  auto seen_bitset_contig = seen_bitset.contiguous();

  repair_invalid_negatives_launch(
      users_contig.data_ptr<int64_t>(),
      negatives_contig.data_ptr<int64_t>(),
      seen_bitset_contig.data_ptr<int64_t>(),
      users_contig.size(0),
      negatives_contig.size(1),
      seen_bitset_contig.size(1),
      num_items,
      max_rounds,
      static_cast<uint64_t>(seed));
  return negatives_contig;
}

at::Tensor sample_valid_negatives(
    const at::Tensor& users,
    const at::Tensor& seen_bitset,
    int64_t num_items,
    int64_t seed) {
  TORCH_CHECK(users.is_cuda(), "users must be a CUDA/HIP tensor");
  TORCH_CHECK(seen_bitset.is_cuda(), "seen_bitset must be a CUDA/HIP tensor");
  TORCH_CHECK(users.scalar_type() == at::kLong, "users must be int64");
  TORCH_CHECK(seen_bitset.scalar_type() == at::kLong, "seen_bitset must be int64");
  TORCH_CHECK(users.dim() == 1, "users must be 1D");
  TORCH_CHECK(seen_bitset.dim() == 2, "seen_bitset must be 2D");
  TORCH_CHECK(num_items > 0, "num_items must be positive");

  auto users_contig = users.contiguous();
  auto seen_bitset_contig = seen_bitset.contiguous();

  auto output = at::empty(
      {users_contig.size(0)},
      users_contig.options().dtype(at::kLong));

  sample_valid_negatives_launch(
      users_contig.data_ptr<int64_t>(),
      output.data_ptr<int64_t>(),
      seen_bitset_contig.data_ptr<int64_t>(),
      users_contig.size(0),
      seen_bitset_contig.size(1),
      num_items,
      static_cast<uint64_t>(seed));
  return output;
}

TORCH_LIBRARY(anigraph_ops, m) {
  m.def("bitset_collision_mask(Tensor users, Tensor negatives, Tensor seen_bitset) -> Tensor");
  m.def("repair_invalid_negatives(Tensor users, Tensor negatives, Tensor seen_bitset, int num_items, int max_rounds, int seed) -> Tensor");
  m.def("sample_valid_negatives(Tensor users, Tensor seen_bitset, int num_items, int seed) -> Tensor");
}

TORCH_LIBRARY_IMPL(anigraph_ops, CUDA, m) {
  m.impl("bitset_collision_mask", &bitset_collision_mask);
  m.impl("repair_invalid_negatives", &repair_invalid_negatives);
  m.impl("sample_valid_negatives", &sample_valid_negatives);
}
