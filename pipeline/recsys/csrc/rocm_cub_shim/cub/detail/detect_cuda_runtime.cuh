#pragma once

#include <thrust/version.h>

// Minimal compatibility shim for ROCm images whose rocThrust package expects
// a top-level CUB include tree that is not actually shipped. Our extension
// does not use CUB directly; we just need enough definitions for Thrust's HIP
// config header to parse.

#ifndef CUB_VERSION
#define CUB_VERSION THRUST_VERSION
#endif

#ifndef CUB_RUNTIME_FUNCTION
#define CUB_RUNTIME_FUNCTION __host__ __device__ inline
#endif

// HIP JIT extensions on this image compile without RDC/CUDART semantics.
#undef CUB_RDC_ENABLED
#undef CUB_RUNTIME_ENABLED

