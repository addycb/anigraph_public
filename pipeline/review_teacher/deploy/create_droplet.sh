#!/usr/bin/env bash
# Provision a DigitalOcean MI300X droplet for the review-teacher pipeline.
#
# Requires `doctl` authenticated (https://docs.digitalocean.com/reference/doctl/).
# All DO-specific values are parameterized via env vars so nothing is hardcoded.
#
# Required env:
#   DO_SSH_KEY_ID    fingerprint or id of the SSH key to load on the droplet
# Optional env:
#   DO_REGION        default: atl1  (MI300X capacity is gated; ATL1 is the
#                    documented region. If `doctl compute droplet create` errors
#                    with "size not available in this region", your account
#                    hasn't been allocated MI300X capacity yet — email support.)
#   DO_SIZE          default: gpu-mi300x1-192gb  (verified 2026-04 via API)
#   DO_IMAGE         default: amd-pytorchrocm7  (DO's "PyTorch (ROCm7) 2.6.0
#                    on Ubuntu 24.04" image — ships torch+ROCm preinstalled,
#                    skipping the slowest part of setup_mi300x.sh. Verified
#                    2026-04 via API, 77GB, needs the 720GB MI300X boot disk.)
#                    Alternative: gpu-amd-base (bare ROCm; we pip-install torch).
#   DO_NAME          default: review-teacher-mi300x
#   USER_DATA_FILE   default: pipeline/review_teacher/deploy/cloud-init.yaml
#
# Auth: the script uses `doctl`, which reads DIGITALOCEAN_ACCESS_TOKEN or
# the doctl context. NEVER commit tokens to this repo. A local env file at
# ~/.config/do/anigraph.env (chmod 600) is a good home for the token:
#   source ~/.config/do/anigraph.env
#
# Usage:
#   source ~/.config/do/anigraph.env
#   DO_SSH_KEY_ID=xx:xx:... ./create_droplet.sh

set -euo pipefail

: "${DO_SSH_KEY_ID:?set DO_SSH_KEY_ID (doctl compute ssh-key list)}"

DO_REGION="${DO_REGION:-atl1}"
DO_SIZE="${DO_SIZE:-gpu-mi300x1-192gb}"
DO_IMAGE="${DO_IMAGE:-amd-pytorchrocm7}"
DO_NAME="${DO_NAME:-review-teacher-mi300x}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
USER_DATA_FILE="${USER_DATA_FILE:-$SCRIPT_DIR/cloud-init.yaml}"

echo "[create] name=$DO_NAME region=$DO_REGION size=$DO_SIZE image=$DO_IMAGE"
echo "[create] user-data=$USER_DATA_FILE"

doctl compute droplet create "$DO_NAME" \
  --region "$DO_REGION" \
  --image "$DO_IMAGE" \
  --size "$DO_SIZE" \
  --ssh-keys "$DO_SSH_KEY_ID" \
  --user-data-file "$USER_DATA_FILE" \
  --wait \
  --format ID,Name,PublicIPv4,Status \
  --no-header

echo
echo "[create] once status=active, ssh in and run:"
echo "  tail -f /var/log/review-teacher-bootstrap.log"
