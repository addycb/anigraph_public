#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../../.." && pwd)"

NAME="${DO_DROPLET_NAME:-xsimgcl-mi300x}"
REGION="${DO_REGION:-atl1}"
SIZE="${DO_SIZE:-gpu-mi300x1-192gb}"
IMAGE="${DO_IMAGE:-amd-pytorchrocm7}"
SSH_KEY_ID="${DO_SSH_KEY_ID:?set DO_SSH_KEY_ID to your DigitalOcean SSH key id}"
USER_DATA="${DO_USER_DATA:-$REPO_ROOT/pipeline/recsys/deploy/cloud-init.yaml}"

echo "[create] name=$NAME region=$REGION size=$SIZE image=$IMAGE"
echo "[create] user-data=$USER_DATA"

doctl compute droplet create "$NAME" \
  --region "$REGION" \
  --size "$SIZE" \
  --image "$IMAGE" \
  --ssh-keys "$SSH_KEY_ID" \
  --user-data-file "$USER_DATA" \
  --wait \
  --format ID,Name,PublicIPv4,Status
