"""MI300X-oriented wrapper for XSimGCL runs.

This is additive: it sets more aggressive GPU-residency defaults for high-VRAM
AMD boxes, then forwards to the normal `run_pipeline.py` entrypoint.

It does not change the default local workflow unless you choose this file.
"""

from __future__ import annotations

import os
import runpy


DEFAULTS = {
    # Let train.py auto-upgrade square -> csr only when the hipsparse extension
    # actually loaded; forcing csr crashes on droplets without hipsparse-devel.
    "GRAPH_PROPAGATION": "square",
    # Existing fast paths, kept explicit here for clarity.
    "USE_GPU_NEGATIVE_SAMPLER": "1",
    "STAGE_CPU_SAMPLER_EPOCH_ON_DEVICE": "1",
    # New additive fast path: cache validation metadata on device.
    "CACHE_NDCG_ON_DEVICE": "1",
    # MI300X has dedicated bf16 matrix units (~2x fp32 throughput).
    "USE_AMP_BF16": "1",
    # Larger validation batches are practical on MI300X and reduce eval overhead.
    "NDCG_BATCH_SIZE": "1024",
    # MI300X has 192 GB HBM3; observed allocated=11 GB at BATCH_SIZE=32768.
    # 65536 still uses <15 GB and halves step count again with minimal
    # convergence cost at this scale.
    "BATCH_SIZE": "65536",
    # Carried over from prior d=64 tuning; reasonable starting point at d=128.
    "CL_RATE": "0.1",
    "CL_TEMP": "0.3",
}


def main():
    if os.path.isdir("/opt/rocm-7.2.0"):
        os.environ.setdefault("ROCM_HOME", "/opt/rocm-7.2.0")
        os.environ.setdefault("ROCM_PATH", "/opt/rocm-7.2.0")
        os.environ.setdefault("HIP_PATH", "/opt/rocm-7.2.0/hip")
    for key, value in DEFAULTS.items():
        os.environ.setdefault(key, value)
    runpy.run_module("run_pipeline", run_name="__main__")


if __name__ == "__main__":
    main()
