#!/usr/bin/env bash
# rsync the review-teacher module + data artifacts to a remote host.
#
# Usage:
#   REMOTE=root@1.2.3.4 ./sync_to_remote.sh
#
# Two-phase sync so --delete doesn't nuke remote outputs that we'll want
# to pull back later:
#   phase 1 (code): rsync pipeline/review_teacher/ with --delete, EXCLUDING
#                   the artifacts/ subtree entirely. This keeps code + docs +
#                   configs in lockstep with local.
#   phase 2 (data): rsync only the inputs we need (corpus.jsonl +
#                   colist_positives.json if present) into artifacts/.
#                   No --delete, so remote-only outputs (train_log.jsonl,
#                   anime_embeddings.*, remote.*, torch_profile.json)
#                   survive.

set -euo pipefail
: "${REMOTE:?set REMOTE=user@host}"

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REMOTE_DIR="${REMOTE_DIR:-anigraph}"
LOCAL_SRC="$REPO_ROOT/pipeline/review_teacher"
REMOTE_DST="$REMOTE:$REMOTE_DIR/pipeline/review_teacher"

# shellcheck disable=SC1091
source "$SCRIPT_DIR/ssh_common.sh"

# Create the full parent tree before the first rsync; some marketplace
# images do not create $HOME/anigraph for us.
ssh_do "mkdir -p $REMOTE_DIR/pipeline/review_teacher/artifacts"

echo "[sync→] code: $REMOTE_DST  (--delete, excluding artifacts/)"
rsync -avz --delete \
  -e "$(rsync_ssh_cmd)" \
  --exclude '__pycache__' \
  --exclude '/artifacts/' \
  "$LOCAL_SRC/" "$REMOTE_DST/"

echo "[sync→] data inputs"
DATA_FILES=()
[[ -f "$LOCAL_SRC/artifacts/corpus.jsonl" ]] && DATA_FILES+=("$LOCAL_SRC/artifacts/corpus.jsonl")
[[ -f "$LOCAL_SRC/artifacts/colist_positives.json" ]] && DATA_FILES+=("$LOCAL_SRC/artifacts/colist_positives.json")

if (( ${#DATA_FILES[@]} > 0 )); then
  rsync -avz -e "$(rsync_ssh_cmd)" "${DATA_FILES[@]}" "$REMOTE_DST/artifacts/"
else
  echo "[sync→] (no data files found locally — skipping)"
fi
