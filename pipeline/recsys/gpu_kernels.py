"""JIT-loaded custom GPU kernels for ROCm/CUDA hot paths."""

from __future__ import annotations

import os
import subprocess
import ctypes
from pathlib import Path

import torch
from torch.utils import cpp_extension
from torch.utils.cpp_extension import load


_EXTENSION = None
_LOAD_ATTEMPTED = False
_STANDALONE_LIB = None
_STANDALONE_LOAD_ATTEMPTED = False
_SPMM_EXTENSION = None
_SPMM_LOAD_ATTEMPTED = False


def _rocm_search_roots() -> list[str]:
    roots: list[str] = []
    for env_name in ("ROCM_HOME", "ROCM_PATH"):
        root = os.environ.get(env_name)
        if root:
            roots.append(root)
    roots.extend(("/opt/rocm", "/usr"))

    deduped: list[str] = []
    for root in roots:
        if root and root not in deduped:
            deduped.append(root)
    return deduped


def _rocm_include_dirs() -> list[str]:
    """Extra include dirs for JIT compile when ROCm lives under /opt/rocm."""
    dirs = []
    shim_root = Path(__file__).resolve().parent / "csrc" / "rocm_cub_shim"
    if shim_root.is_dir():
        dirs.append(str(shim_root))
    for root in _rocm_search_roots():
        include_root = os.path.join(root, "include")
        if os.path.isdir(include_root) and include_root not in dirs:
            dirs.append(include_root)
    return dirs


def _rocm_home() -> str | None:
    for root in _rocm_search_roots():
        if os.path.isdir(root):
            return root
    return None


def _find_header(relpath: str) -> str | None:
    for root in _rocm_search_roots():
        for candidate in (os.path.join(root, relpath), os.path.join(root, "include", relpath)):
            if os.path.exists(candidate):
                return candidate
    return None


def _required_rocm_headers_present() -> tuple[bool, str | None]:
    for relpath in ("thrust/complex.h",):
        if _find_header(relpath) is None:
            return False, relpath
    return True, None


def _current_stream_handle(device: torch.device) -> int:
    stream = torch.cuda.current_stream(device=device)
    for attr in ("cuda_stream", "hip_stream"):
        value = getattr(stream, attr, None)
        if value is not None:
            return int(value)
    raise RuntimeError("unable to determine current HIP stream handle")


def _standalone_build_paths() -> tuple[Path, Path]:
    root = Path(__file__).resolve().parent
    source = root / "csrc" / "bitset_mask_standalone.hip"
    build_dir = root / "csrc" / "build"
    build_dir.mkdir(parents=True, exist_ok=True)
    lib_path = build_dir / "libanigraph_bitset_mask.so"
    return source, lib_path


def _build_standalone_rocm() -> Path | None:
    rocm_home = _rocm_home()
    if rocm_home is None:
        return None

    source, lib_path = _standalone_build_paths()
    if not source.exists():
        return None

    if lib_path.exists() and lib_path.stat().st_mtime >= source.stat().st_mtime:
        return lib_path

    hipcc = os.path.join(rocm_home, "bin", "hipcc")
    if not os.path.isfile(hipcc):
        return None

    arch = os.environ.get("PYTORCH_ROCM_ARCH", "gfx942")
    cmd = [
        hipcc,
        "-shared",
        "-fPIC",
        "-O3",
        f"--offload-arch={arch}",
        str(source),
        "-o",
        str(lib_path),
    ]
    env = os.environ.copy()
    env.setdefault("ROCM_HOME", rocm_home)
    env.setdefault("ROCM_PATH", rocm_home)
    env.setdefault("HIP_PATH", os.path.join(rocm_home, "hip"))
    env["PATH"] = f"{os.path.join(rocm_home, 'bin')}:{env.get('PATH', '')}"
    ld = env.get("LD_LIBRARY_PATH", "")
    env["LD_LIBRARY_PATH"] = ":".join(
        p for p in [os.path.join(rocm_home, "lib"), os.path.join(rocm_home, "lib64"), ld] if p
    )
    subprocess.run(cmd, check=True, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
    return lib_path


def _load_standalone_rocm():
    global _STANDALONE_LIB, _STANDALONE_LOAD_ATTEMPTED
    if _STANDALONE_LOAD_ATTEMPTED:
        return _STANDALONE_LIB
    _STANDALONE_LOAD_ATTEMPTED = True

    if torch.version.hip is None or not torch.cuda.is_available():
        return None

    try:
        lib_path = _build_standalone_rocm()
        if lib_path is None:
            return None
        lib = ctypes.CDLL(str(lib_path))
        int64_p = ctypes.c_void_p
        bool_p = ctypes.c_void_p
        stream_t = ctypes.c_uint64
        i64 = ctypes.c_longlong

        lib.bitset_collision_mask_hip.argtypes = [int64_p, int64_p, int64_p, bool_p, i64, i64, i64, stream_t]
        lib.bitset_collision_mask_hip.restype = ctypes.c_int
        lib.sample_valid_negatives_hip.argtypes = [int64_p, int64_p, int64_p, i64, i64, i64, stream_t, stream_t]
        lib.sample_valid_negatives_hip.restype = ctypes.c_int
        lib.repair_invalid_negatives_hip.argtypes = [int64_p, int64_p, int64_p, i64, i64, i64, i64, i64, stream_t, stream_t]
        lib.repair_invalid_negatives_hip.restype = ctypes.c_int
        _STANDALONE_LIB = lib
    except Exception as exc:
        print(f"Standalone GPU kernel unavailable, falling back to PyTorch ops: {exc}")
        _STANDALONE_LIB = None
    return _STANDALONE_LIB


def _patched_include_paths(original_fn):
    """Filter /usr/include from JIT include paths to avoid host header conflicts."""
    def _filtered(device_type: str = "cpu"):
        paths = original_fn(device_type)
        return [p for p in paths if p != "/usr/include"]
    return _filtered


def _patched_add_compile_flag(original_fn):
    """Skip PyTorch's automatic TORCH_API_INCLUDE_EXTENSION_H define for this extension."""
    def _wrapped(extension, flag):
        if flag == "-DTORCH_API_INCLUDE_EXTENSION_H":
            return
        return original_fn(extension, flag)
    return _wrapped


def _patched_write_ninja_file_to_build_library(original_fn):
    """Strip TORCH_API_INCLUDE_EXTENSION_H when JIT emits the ninja file."""
    def _wrapped(
        path,
        name,
        sources,
        extra_cflags,
        extra_cuda_cflags,
        extra_sycl_cflags,
        extra_ldflags,
        extra_include_paths,
        with_cuda,
        with_sycl,
        is_standalone,
    ):
        extra_cflags = [flag for flag in extra_cflags if flag != "-DTORCH_API_INCLUDE_EXTENSION_H"]
        extra_cuda_cflags = [flag for flag in extra_cuda_cflags if flag != "-DTORCH_API_INCLUDE_EXTENSION_H"]
        return original_fn(
            path,
            name,
            sources,
            extra_cflags,
            extra_cuda_cflags,
            extra_sycl_cflags,
            extra_ldflags,
            extra_include_paths,
            with_cuda,
            with_sycl,
            is_standalone,
        )
    return _wrapped


def _load_extension():
    global _EXTENSION, _LOAD_ATTEMPTED
    if _LOAD_ATTEMPTED:
        return _EXTENSION
    _LOAD_ATTEMPTED = True

    if not torch.cuda.is_available():
        return None

    ok, missing = _required_rocm_headers_present()
    if not ok:
        print(f"Custom GPU kernel unavailable, falling back to PyTorch ops: missing header {missing}")
        return None

    root = Path(__file__).resolve().parent
    sources = [
        str(root / "csrc" / "bitset_mask.cpp"),
        str(root / "csrc" / "bitset_mask_cuda.cu"),
    ]

    try:
        original_include_paths = cpp_extension.include_paths
        original_add_compile_flag = cpp_extension.BuildExtension._add_compile_flag
        original_write_ninja = cpp_extension._write_ninja_file_to_build_library
        cpp_extension.include_paths = _patched_include_paths(original_include_paths)
        cpp_extension.BuildExtension._add_compile_flag = _patched_add_compile_flag(original_add_compile_flag)
        cpp_extension._write_ninja_file_to_build_library = _patched_write_ninja_file_to_build_library(original_write_ninja)
        try:
            old_rocm_arch = os.environ.get("PYTORCH_ROCM_ARCH")
            os.environ["PYTORCH_ROCM_ARCH"] = "gfx942"
            _EXTENSION = load(
                name="anigraph_bitset_mask_ext",
                sources=sources,
                extra_cflags=["-O3"],
                extra_cuda_cflags=["-O3", "--offload-arch=gfx942"],
                extra_include_paths=_rocm_include_dirs(),
                verbose=False,
                is_python_module=False,
            )
        finally:
            if old_rocm_arch is None:
                os.environ.pop("PYTORCH_ROCM_ARCH", None)
            else:
                os.environ["PYTORCH_ROCM_ARCH"] = old_rocm_arch
            cpp_extension.include_paths = original_include_paths
            cpp_extension.BuildExtension._add_compile_flag = original_add_compile_flag
            cpp_extension._write_ninja_file_to_build_library = original_write_ninja
    except Exception as exc:
        print(f"Custom GPU kernel unavailable, falling back to PyTorch ops: {exc}")
        _EXTENSION = None
    return _EXTENSION


def _load_spmm_extension():
    global _SPMM_EXTENSION, _SPMM_LOAD_ATTEMPTED
    if _SPMM_LOAD_ATTEMPTED:
        return _SPMM_EXTENSION
    _SPMM_LOAD_ATTEMPTED = True

    if not torch.cuda.is_available():
        return None

    if _find_header("hipsparse/hipsparse.h") is None:
        print("Custom SpMM unavailable: hipsparse-devel not installed")
        return None

    root = Path(__file__).resolve().parent
    sources = [str(root / "csrc" / "fast_spmm.cpp")]

    try:
        original_include_paths = cpp_extension.include_paths
        cpp_extension.include_paths = _patched_include_paths(original_include_paths)
        try:
            _SPMM_EXTENSION = load(
                name="anigraph_spmm_ext",
                sources=sources,
                extra_cflags=["-O3"],
                extra_include_paths=_rocm_include_dirs(),
                extra_ldflags=[
                    "-lhipsparse",
                    "-lc10_hip",
                    "-ltorch_hip",
                    "-L/opt/rocm/lib",
                    "-Wl,-rpath,/opt/rocm/lib",
                ],
                verbose=False,
                is_python_module=False,
            )
        finally:
            cpp_extension.include_paths = original_include_paths
    except Exception as exc:
        print(f"Custom SpMM unavailable, falling back to PyTorch sparse.mm: {exc}")
        _SPMM_EXTENSION = None

    return _SPMM_EXTENSION


def bitset_collision_mask(users: torch.Tensor, negatives: torch.Tensor, seen_bitset: torch.Tensor):
    lib = _load_standalone_rocm()
    if lib is not None:
        output = torch.empty_like(negatives, dtype=torch.bool)
        err = lib.bitset_collision_mask_hip(
            ctypes.c_void_p(users.data_ptr()),
            ctypes.c_void_p(negatives.data_ptr()),
            ctypes.c_void_p(seen_bitset.data_ptr()),
            ctypes.c_void_p(output.data_ptr()),
            users.size(0),
            negatives.size(1),
            seen_bitset.size(1),
            _current_stream_handle(users.device),
        )
        if err == 0:
            return output

    ext = _load_extension()
    if ext is None:
        return None
    return torch.ops.anigraph_ops.bitset_collision_mask(users, negatives, seen_bitset)


def sample_valid_negatives(
    users: torch.Tensor,
    seen_bitset: torch.Tensor,
    num_items: int,
    seed: int,
):
    """Sample one valid negative per user entirely on GPU. No CPU sync."""
    lib = _load_standalone_rocm()
    if lib is not None:
        output = torch.empty((users.size(0),), device=users.device, dtype=torch.int64)
        err = lib.sample_valid_negatives_hip(
            ctypes.c_void_p(users.data_ptr()),
            ctypes.c_void_p(output.data_ptr()),
            ctypes.c_void_p(seen_bitset.data_ptr()),
            users.size(0),
            seen_bitset.size(1),
            num_items,
            seed,
            _current_stream_handle(users.device),
        )
        if err == 0:
            return output

    ext = _load_extension()
    if ext is None:
        return None
    return torch.ops.anigraph_ops.sample_valid_negatives(
        users, seen_bitset, num_items, seed
    )


def repair_invalid_negatives(
    users: torch.Tensor,
    negatives: torch.Tensor,
    seen_bitset: torch.Tensor,
    num_items: int,
    max_rounds: int,
    seed: int,
):
    lib = _load_standalone_rocm()
    if lib is not None:
        output = negatives.contiguous().clone()
        err = lib.repair_invalid_negatives_hip(
            ctypes.c_void_p(users.data_ptr()),
            ctypes.c_void_p(output.data_ptr()),
            ctypes.c_void_p(seen_bitset.data_ptr()),
            users.size(0),
            output.size(1),
            seen_bitset.size(1),
            num_items,
            max_rounds,
            seed,
            _current_stream_handle(users.device),
        )
        if err == 0:
            return output

    ext = _load_extension()
    if ext is None:
        return None
    return torch.ops.anigraph_ops.repair_invalid_negatives(
        users, negatives, seen_bitset, num_items, max_rounds, seed
    )


# ---------------------------------------------------------------------------
# Custom SpMM (hipsparse direct call — bypasses PyTorch's row→col transpose)
# ---------------------------------------------------------------------------

def spmm_available() -> bool:
    ext = _load_spmm_extension()
    if ext is None:
        return False
    return torch.ops.anigraph_spmm.hipsparse_available()


def spmm_buffer_size(
    crow_indices: torch.Tensor,
    col_indices: torch.Tensor,
    values: torch.Tensor,
    num_rows: int,
    num_cols: int,
    embed_dim: int,
) -> int:
    _load_spmm_extension()
    return torch.ops.anigraph_spmm.csr_spmm_buffer_size(
        crow_indices, col_indices, values, num_rows, num_cols, embed_dim
    )


def spmm_preprocess(
    crow_indices: torch.Tensor,
    col_indices: torch.Tensor,
    values: torch.Tensor,
    num_rows: int,
    num_cols: int,
    embed_dim: int,
    buffer: torch.Tensor,
) -> None:
    """Pre-analyze sparsity pattern for faster subsequent SpMM calls."""
    _load_spmm_extension()
    torch.ops.anigraph_spmm.csr_spmm_preprocess(
        crow_indices, col_indices, values, num_rows, num_cols, embed_dim, buffer
    )


def spmm_forward(
    crow_indices: torch.Tensor,
    col_indices: torch.Tensor,
    values: torch.Tensor,
    num_rows: int,
    num_cols: int,
    dense: torch.Tensor,
    buffer: torch.Tensor,
) -> torch.Tensor:
    _load_spmm_extension()
    return torch.ops.anigraph_spmm.csr_spmm_forward(
        crow_indices, col_indices, values, num_rows, num_cols, dense, buffer
    )
