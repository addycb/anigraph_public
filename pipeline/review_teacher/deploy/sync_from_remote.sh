#!/usr/bin/env bash
# Pull trained model + exported embeddings back from the remote MI300X box.
#
# Usage:
#   REMOTE=root@1.2.3.4 ./sync_from_remote.sh

set -euo pipefail
: "${REMOTE:?set REMOTE=user@host}"

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REMOTE_DIR="${REMOTE_DIR:-anigraph}"

# shellcheck disable=SC1091
source "$SCRIPT_DIR/ssh_common.sh"

mkdir -p "$REPO_ROOT/pipeline/review_teacher/artifacts"

echo "[sync←] $REMOTE:$REMOTE_DIR/pipeline/review_teacher/artifacts/ → local"
rsync -avz \
  -e "$(rsync_ssh_cmd)" \
  --exclude '__pycache__' \
  "$REMOTE:$REMOTE_DIR/pipeline/review_teacher/artifacts/" \
  "$REPO_ROOT/pipeline/review_teacher/artifacts/"
