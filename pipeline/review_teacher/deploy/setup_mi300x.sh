#!/usr/bin/env bash
# Idempotent bootstrap for an AMD MI300X host.
#
# Intent: from a fresh Ubuntu 22.04 / 24.04 image with the MI300X driver
# already present (DigitalOcean's "AI/ML ready" image ships ROCm), get to
# a working Python env for the review-teacher pipeline.
#
# Usage on the remote box:
#   bash setup_mi300x.sh
#
# Re-running is safe.

set -euo pipefail

REPO_DIR="${REPO_DIR:-$HOME/anigraph}"
VENV_DIR="${VENV_DIR:-$HOME/venvs/review_teacher}"
ROCM_WHL_INDEX="${ROCM_WHL_INDEX:-https://download.pytorch.org/whl/rocm6.2}"
APT_WAIT_TIMEOUT="${APT_WAIT_TIMEOUT:-1800}"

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

mkdir -p "$(dirname "$VENV_DIR")"

# Best effort: if the image exposes ROCm torch to host python, inherit it.
# On the DO marketplace image we still expect the bootstrap path to work.
SYSTEM_HAS_TORCH=false
if python3 -c "import torch, sys; assert torch.cuda.is_available(); sys.exit(0)" 2>/dev/null; then
  SYSTEM_HAS_TORCH=true
  TORCH_VERSION=$(python3 -c "import torch; print(torch.__version__)")
  echo "[setup] system python has ROCm torch ($TORCH_VERSION) — venv will inherit it"
fi

if [[ ! -d "$VENV_DIR" ]]; then
  if $SYSTEM_HAS_TORCH; then
    python3 -m venv --system-site-packages "$VENV_DIR"
  else
    python3 -m venv "$VENV_DIR"
  fi
fi
# shellcheck disable=SC1090
source "$VENV_DIR/bin/activate"

pip install --upgrade pip wheel setuptools

if ! python -c "import torch; assert torch.cuda.is_available()" 2>/dev/null; then
  echo "[setup] installing ROCm torch from $ROCM_WHL_INDEX (this is the slow step — 5-10 min)"
  pip install --index-url "$ROCM_WHL_INDEX" torch torchvision torchaudio
fi

pip install -r "$REPO_DIR/pipeline/review_teacher/requirements.txt"

python - <<'PY'
import torch
print("torch:", torch.__version__, "cuda.is_available:", torch.cuda.is_available())
if torch.cuda.is_available():
    print("device:", torch.cuda.get_device_name(0))
PY

echo "[setup] done. activate the env with:"
echo "  source $VENV_DIR/bin/activate"
