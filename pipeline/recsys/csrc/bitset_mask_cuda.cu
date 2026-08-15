#include <cstdint>

namespace {

__device__ inline uint64_t splitmix64(uint64_t x) {
  x += 0x9e3779b97f4a7c15ULL;
  x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9ULL;
  x = (x ^ (x >> 27)) * 0x94d049bb133111ebULL;
  return x ^ (x >> 31);
}

__global__ void bitset_collision_mask_kernel(
    const int64_t* users,
    const int64_t* negatives,
    const int64_t* seen_bitset,
    bool* output,
    int64_t batch_size,
    int64_t num_negatives,
    int64_t n_words) {
  int64_t idx = static_cast<int64_t>(blockIdx.x) * blockDim.x + threadIdx.x;
  int64_t total = batch_size * num_negatives;
  if (idx >= total) {
    return;
  }

  int64_t row = idx / num_negatives;
  int64_t col = idx % num_negatives;
  int64_t user = users[row];
  int64_t item = negatives[idx];

  int64_t word_idx = item >> 6;
  int64_t bit_idx = item & 63;
  int64_t word = seen_bitset[user * n_words + word_idx];
  output[idx] = ((word >> bit_idx) & 1LL) != 0;
}

__global__ void repair_invalid_negatives_kernel(
    const int64_t* users,
    int64_t* negatives,
    const int64_t* seen_bitset,
    int64_t batch_size,
    int64_t num_negatives,
    int64_t n_words,
    int64_t num_items,
    int64_t max_rounds,
    uint64_t seed) {
  int64_t idx = static_cast<int64_t>(blockIdx.x) * blockDim.x + threadIdx.x;
  int64_t total = batch_size * num_negatives;
  if (idx >= total) {
    return;
  }

  int64_t row = idx / num_negatives;
  int64_t user = users[row];
  int64_t item = negatives[idx];

  for (int64_t round = 0; round < max_rounds; ++round) {
    int64_t word_idx = item >> 6;
    int64_t bit_idx = item & 63;
    int64_t word = seen_bitset[user * n_words + word_idx];
    bool invalid = ((word >> bit_idx) & 1LL) != 0;
    if (!invalid) {
      negatives[idx] = item;
      return;
    }

    uint64_t r = splitmix64(seed ^ static_cast<uint64_t>(idx) ^ (static_cast<uint64_t>(round) << 32));
    item = static_cast<int64_t>(r % static_cast<uint64_t>(num_items));
  }

  negatives[idx] = item;
}

// Fused kernel: generate + validate + repair negatives in one launch.
// Each thread independently samples a random item, checks the bitset, and
// resamples until it finds a valid (unseen) negative.  No CPU sync needed.
__global__ void sample_valid_negatives_kernel(
    const int64_t* users,
    int64_t* output,
    const int64_t* seen_bitset,
    int64_t batch_size,
    int64_t n_words,
    int64_t num_items,
    uint64_t seed) {
  int64_t idx = static_cast<int64_t>(blockIdx.x) * blockDim.x + threadIdx.x;
  if (idx >= batch_size) {
    return;
  }

  int64_t user = users[idx];
  const int64_t* user_bitset = seen_bitset + user * n_words;

  // Per-thread PRNG state — mix in thread index for uniqueness.
  uint64_t state = splitmix64(seed ^ static_cast<uint64_t>(idx));

  // Safety cap to avoid infinite loops (should never be reached in practice:
  // with typical sparsity < 5%, expected attempts ≈ 1.05).
  for (int round = 0; round < 1024; ++round) {
    state = splitmix64(state);
    int64_t item = static_cast<int64_t>(state % static_cast<uint64_t>(num_items));

    int64_t word_idx = item >> 6;
    int64_t bit_idx = item & 63;
    bool collision = ((user_bitset[word_idx] >> bit_idx) & 1LL) != 0;

    if (!collision) {
      output[idx] = item;
      return;
    }
  }

  // Fallback: write last candidate even if still colliding (astronomically
  // unlikely — would require a user who has seen >99.9% of all items).
  state = splitmix64(state);
  output[idx] = static_cast<int64_t>(state % static_cast<uint64_t>(num_items));
}

}  // namespace

void bitset_collision_mask_launch(
    const int64_t* users,
    const int64_t* negatives,
    const int64_t* seen_bitset,
    bool* output,
    int64_t batch_size,
    int64_t num_negatives,
    int64_t n_words) {
  const int64_t total = batch_size * num_negatives;

  constexpr int threads = 256;
  const int blocks = static_cast<int>((total + threads - 1) / threads);

  bitset_collision_mask_kernel<<<
      blocks,
      threads>>>(
      users,
      negatives,
      seen_bitset,
      output,
      batch_size,
      num_negatives,
      n_words);
}

void sample_valid_negatives_launch(
    const int64_t* users,
    int64_t* output,
    const int64_t* seen_bitset,
    int64_t batch_size,
    int64_t n_words,
    int64_t num_items,
    uint64_t seed) {
  constexpr int threads = 256;
  const int blocks = static_cast<int>((batch_size + threads - 1) / threads);

  sample_valid_negatives_kernel<<<
      blocks,
      threads>>>(
      users,
      output,
      seen_bitset,
      batch_size,
      n_words,
      num_items,
      seed);
}

void repair_invalid_negatives_launch(
    const int64_t* users,
    int64_t* negatives,
    const int64_t* seen_bitset,
    int64_t batch_size,
    int64_t num_negatives,
    int64_t n_words,
    int64_t num_items,
    int64_t max_rounds,
    uint64_t seed) {
  const int64_t total = batch_size * num_negatives;

  constexpr int threads = 256;
  const int blocks = static_cast<int>((total + threads - 1) / threads);

  repair_invalid_negatives_kernel<<<
      blocks,
      threads>>>(
      users,
      negatives,
      seen_bitset,
      batch_size,
      num_negatives,
      n_words,
      num_items,
      max_rounds,
      seed);
}
