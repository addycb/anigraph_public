#!/usr/bin/env bash
set -euo pipefail

REPO_DIR="${REPO_DIR:-$HOME/anigraph}"
VENV_DIR="${VENV_DIR:-$HOME/venvs/recsys}"
ROCM_WHL_INDEX="${ROCM_WHL_INDEX:-https://download.pytorch.org/whl/rocm7.0}"
APT_WAIT_TIMEOUT="${APT_WAIT_TIMEOUT:-1800}"
ROCM_DEV_ROOT="${ROCM_DEV_ROOT:-/opt/rocm-7.2.0}"

ROCM_DEV_PACKAGES=(
  rocm-core7.2.0
  rocminfo7.2.0
  rocprofiler-register7.2.0
  comgr7.2.0
  hsa-rocr7.2.0
  hsa-rocr-dev7.2.0
  hip-runtime-amd7.2.0
  hip-dev7.2.0
  hipcc7.2.0
  rocprim-dev7.2.0
  hipcub-dev7.2.0
  rocthrust-dev7.2.0
  rocm-llvm7.2.0
  rocm-llvm-dev7.2.0
  rocm-device-libs7.2.0
)

echo "[setup] repo=$REPO_DIR venv=$VENV_DIR"

if command -v sudo >/dev/null && [[ "$(id -u)" -ne 0 ]]; then
  APT=(sudo env DEBIAN_FRONTEND=noninteractive apt-get)
else
  APT=(env DEBIAN_FRONTEND=noninteractive apt-get)
fi

wait_for_apt_idle() {
  local start now
  start=$(date +%s)
  while :; do
    if ! fuser /var/lib/dpkg/lock >/dev/null 2>&1 \
      && ! fuser /var/lib/dpkg/lock-frontend >/dev/null 2>&1; then
      return 0
    fi
    now=$(date +%s)
    if (( now - start > APT_WAIT_TIMEOUT )); then
      echo "[setup] timed out waiting for apt/dpkg to become idle" >&2
      return 1
    fi
    sleep 5
  done
}

apt_install_if_missing() {
  local missing=()
  local pkg
  for pkg in "$@"; do
    if ! dpkg -s "$pkg" >/dev/null 2>&1; then
      missing+=("$pkg")
    fi
  done
  if (( ${#missing[@]} == 0 )); then
    return 0
  fi
  wait_for_apt_idle
  "${APT[@]}" update -y
  "${APT[@]}" install -y "${missing[@]}"
}

ensure_rocm_dev_stack() {
  local pkg
  local missing=()
  for pkg in "${ROCM_DEV_PACKAGES[@]}"; do
    if ! dpkg -s "$pkg" >/dev/null 2>&1; then
      missing+=("$pkg")
    fi
  done
  if (( ${#missing[@]} > 0 )); then
    echo "[setup] installing ROCm dev stack: ${missing[*]}"
    wait_for_apt_idle
    "${APT[@]}" update -y
    "${APT[@]}" install -y "${missing[@]}"
  fi

  if [[ -d "$ROCM_DEV_ROOT" ]]; then
    if [[ ! -e "$ROCM_DEV_ROOT/hip" ]]; then
      ln -sfn "$ROCM_DEV_ROOT" "$ROCM_DEV_ROOT/hip"
    fi
    ln -sfn "$ROCM_DEV_ROOT" /opt/rocm
  fi
}

if ! command -v python3 >/dev/null; then
  apt_install_if_missing python3 python3-pip git rsync build-essential
fi

VENV_PKG="$(python3 - <<'PY'
import sys
print(f"python{sys.version_info.major}.{sys.version_info.minor}-venv")
PY
)"
if ! python3 -c "import ensurepip" >/dev/null 2>&1; then
  apt_install_if_missing "$VENV_PKG" python3-venv
fi

ensure_rocm_dev_stack

mkdir -p "$(dirname "$VENV_DIR")"
if [[ ! -d "$VENV_DIR" ]]; then
  python3 -m venv "$VENV_DIR"
fi
source "$VENV_DIR/bin/activate"

pip install --upgrade pip wheel setuptools

if ! python -c "import torch; assert torch.cuda.is_available()" 2>/dev/null; then
  echo "[setup] installing ROCm torch from $ROCM_WHL_INDEX"
  pip install --index-url "$ROCM_WHL_INDEX" torch torchvision torchaudio
fi

pip install -r "$REPO_DIR/pipeline/recsys/requirements.txt"

python - <<'PY'
import torch
print("torch:", torch.__version__, "cuda.is_available:", torch.cuda.is_available())
if torch.cuda.is_available():
    print("device:", torch.cuda.get_device_name(0))
PY

if [[ -d "$ROCM_DEV_ROOT" ]]; then
  echo "[setup] ROCm dev root: $ROCM_DEV_ROOT"
fi

echo "[setup] done. activate with: source $VENV_DIR/bin/activate"
