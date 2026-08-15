#!/usr/bin/env bash
# Snapshot a provisioned + bootstrapped droplet so future create_droplet.sh
# runs skip the ~15-20 min ROCm/torch pip install.
#
# Prereqs:
#   - doctl authed (DIGITALOCEAN_ACCESS_TOKEN or `doctl auth init`)
#   - The source droplet has successfully run setup_mi300x.sh
#     (i.e. $HOME/venvs/review_teacher/bin/python -c 'import torch' works)
#
# Usage:
#   bash snapshot.sh <droplet-name-or-id> [snapshot-name]
#   e.g.
#   bash snapshot.sh review-teacher-mi300x
#
# Options via env:
#   SNAPSHOT_NAME   default: review-teacher-mi300x-YYYYMMDD
#   POWEROFF        default: true   (power off before snapshot for consistency;
#                   set POWEROFF=false for a live snapshot — faster but slightly
#                   riskier for files open at snapshot time. For a box that's
#                   only running our Python env, live is usually fine.)
#   POWERBACKON     default: true   (power back on after snapshot)
#
# After snapshot completes, prints the snapshot ID. Use it as DO_IMAGE for
# future create_droplet.sh runs:
#   DO_IMAGE=<id> DO_SSH_KEY_ID=... bash create_droplet.sh

set -euo pipefail

: "${DIGITALOCEAN_ACCESS_TOKEN:?source ~/.config/do/anigraph.env}"
command -v doctl >/dev/null || { echo "doctl not installed" >&2; exit 1; }
command -v jq >/dev/null    || { echo "jq not installed (sudo dnf install jq)" >&2; exit 1; }

DROPLET="${1:?usage: $0 <droplet-name-or-id> [snapshot-name]}"
SNAPSHOT_NAME="${2:-${SNAPSHOT_NAME:-review-teacher-mi300x-$(date -u +%Y%m%d)}}"
POWEROFF="${POWEROFF:-true}"
POWERBACKON="${POWERBACKON:-true}"

# Resolve droplet id (accepts either a name or a numeric id)
if [[ "$DROPLET" =~ ^[0-9]+$ ]]; then
  DROPLET_ID="$DROPLET"
else
  DROPLET_ID=$(doctl compute droplet list --format ID,Name --no-header \
    | awk -v n="$DROPLET" '$2==n {print $1; exit}')
  if [[ -z "$DROPLET_ID" ]]; then
    echo "[snapshot] no droplet named '$DROPLET' found" >&2
    exit 1
  fi
fi
echo "[snapshot] droplet=$DROPLET (id=$DROPLET_ID) → name=$SNAPSHOT_NAME"

# Verify the bootstrap actually ran — otherwise the snapshot is useless.
echo "[snapshot] verifying setup on droplet…"
IP=$(doctl compute droplet get "$DROPLET_ID" --format PublicIPv4 --no-header | tr -d ' ')
if ! ssh -o StrictHostKeyChecking=accept-new -o ConnectTimeout=10 "root@$IP" \
     "\$HOME/venvs/review_teacher/bin/python -c 'import torch, transformers; print(torch.__version__)'" >/dev/null 2>&1; then
  echo "[snapshot] ERROR: the droplet's venv is missing or torch/transformers don't import." >&2
  echo "[snapshot]        Run 'bash deploy/run_all.sh' once to bootstrap before snapshotting." >&2
  exit 1
fi
echo "[snapshot]   venv OK"

if $POWEROFF; then
  echo "[snapshot] powering off (consistent snapshot)…"
  doctl compute droplet-action power-off "$DROPLET_ID" --wait
fi

echo "[snapshot] taking snapshot (this takes ~5-10 min)…"
doctl compute droplet-action snapshot "$DROPLET_ID" \
  --snapshot-name "$SNAPSHOT_NAME" --wait

# Find the snapshot we just created.
SNAP_ID=$(doctl compute snapshot list --format ID,Name --no-header \
  | awk -v n="$SNAPSHOT_NAME" '$2==n {print $1; exit}')

if $POWERBACKON; then
  echo "[snapshot] powering back on…"
  doctl compute droplet-action power-on "$DROPLET_ID" --wait || true
fi

echo
echo "[snapshot] done."
echo "[snapshot] snapshot id: $SNAP_ID"
echo "[snapshot] use with future droplets:"
echo "    DO_IMAGE=$SNAP_ID DO_SSH_KEY_ID=\$DO_SSH_KEY_ID bash pipeline/review_teacher/deploy/create_droplet.sh"
echo
echo "[snapshot] storage cost: ~\$0.06/GB/month while the snapshot exists."
echo "[snapshot] delete later with: doctl compute snapshot delete $SNAP_ID -f"
