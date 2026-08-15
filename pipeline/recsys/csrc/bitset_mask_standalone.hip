#include "hip/hip_runtime.h"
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
  int64_t item = negatives[idx];
  int64_t word_idx = item >> 6;
  int64_t bit_idx = item & 63;
  int64_t word = seen_bitset[users[row] * n_words + word_idx];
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
  uint64_t state = splitmix64(seed ^ static_cast<uint64_t>(idx));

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

  state = splitmix64(state);
  output[idx] = static_cast<int64_t>(state % static_cast<uint64_t>(num_items));
}

inline hipStream_t as_stream(uint64_t stream_int) {
  return reinterpret_cast<hipStream_t>(stream_int);
}

}  // namespace

extern "C" int bitset_collision_mask_hip(
    const int64_t* users,
    const int64_t* negatives,
    const int64_t* seen_bitset,
    bool* output,
    int64_t batch_size,
    int64_t num_negatives,
    int64_t n_words,
    uint64_t stream_int) {
  constexpr int threads = 256;
  const int64_t total = batch_size * num_negatives;
  const int blocks = static_cast<int>((total + threads - 1) / threads);

  hipLaunchKernelGGL(
      bitset_collision_mask_kernel,
      dim3(blocks),
      dim3(threads),
      0,
      as_stream(stream_int),
      users,
      negatives,
      seen_bitset,
      output,
      batch_size,
      num_negatives,
      n_words);
  return static_cast<int>(hipGetLastError());
}

extern "C" int sample_valid_negatives_hip(
    const int64_t* users,
    int64_t* output,
    const int64_t* seen_bitset,
    int64_t batch_size,
    int64_t n_words,
    int64_t num_items,
    uint64_t seed,
    uint64_t stream_int) {
  constexpr int threads = 256;
  const int blocks = static_cast<int>((batch_size + threads - 1) / threads);

  hipLaunchKernelGGL(
      sample_valid_negatives_kernel,
      dim3(blocks),
      dim3(threads),
      0,
      as_stream(stream_int),
      users,
      output,
      seen_bitset,
      batch_size,
      n_words,
      num_items,
      seed);
  return static_cast<int>(hipGetLastError());
}

extern "C" int repair_invalid_negatives_hip(
    const int64_t* users,
    int64_t* negatives,
    const int64_t* seen_bitset,
    int64_t batch_size,
    int64_t num_negatives,
    int64_t n_words,
    int64_t num_items,
    int64_t max_rounds,
    uint64_t seed,
    uint64_t stream_int) {
  constexpr int threads = 256;
  const int64_t total = batch_size * num_negatives;
  const int blocks = static_cast<int>((total + threads - 1) / threads);

  hipLaunchKernelGGL(
      repair_invalid_negatives_kernel,
      dim3(blocks),
      dim3(threads),
      0,
      as_stream(stream_int),
      users,
      negatives,
      seen_bitset,
      batch_size,
      num_negatives,
      n_words,
      num_items,
      max_rounds,
      seed);
  return static_cast<int>(hipGetLastError());
}
