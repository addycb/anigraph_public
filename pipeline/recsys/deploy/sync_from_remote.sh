#!/usr/bin/env bash
set -euo pipefail
: "${REMOTE:?set REMOTE=user@host}"

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
REMOTE_DIR="${REMOTE_DIR:-anigraph}"
TRIAL_OUTPUT_DIR="${TRIAL_OUTPUT_DIR:?set TRIAL_OUTPUT_DIR (e.g. output_do_xsimgcl_d128)}"

# shellcheck disable=SC1091
source "$REPO_ROOT/pipeline/review_teacher/deploy/ssh_common.sh"

mkdir -p "$REPO_ROOT/pipeline/recsys/$TRIAL_OUTPUT_DIR"

echo "[sync←] $REMOTE:$REMOTE_DIR/pipeline/recsys/$TRIAL_OUTPUT_DIR/ → local"
rsync -avz \
  -e "$(rsync_ssh_cmd)" \
  --exclude '__pycache__' \
  "$REMOTE:$REMOTE_DIR/pipeline/recsys/$TRIAL_OUTPUT_DIR/" \
  "$REPO_ROOT/pipeline/recsys/$TRIAL_OUTPUT_DIR/"
