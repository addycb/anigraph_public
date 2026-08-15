#!/usr/bin/env bash
set -euo pipefail
: "${REMOTE:?set REMOTE=user@host}"

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REMOTE_DIR="${REMOTE_DIR:-anigraph}"
TRIAL_OUTPUT_DIR="${TRIAL_OUTPUT_DIR:?set TRIAL_OUTPUT_DIR (e.g. output_do_xsimgcl_d128)}"
RESUME_SYNC="${RESUME_SYNC:-0}"
LOCAL_SRC="$REPO_ROOT/pipeline/recsys"
REMOTE_DST="$REMOTE:$REMOTE_DIR/pipeline/recsys"
LOCAL_OUT="$LOCAL_SRC/$TRIAL_OUTPUT_DIR"

# shellcheck disable=SC1091
source "$REPO_ROOT/pipeline/review_teacher/deploy/ssh_common.sh"

if [[ ! -d "$LOCAL_OUT" ]]; then
  echo "[sync→] missing local trial dir: $LOCAL_OUT" >&2
  exit 1
fi

ssh_do "mkdir -p $REMOTE_DIR/pipeline/recsys/$TRIAL_OUTPUT_DIR"

echo "[sync→] code: $REMOTE_DST  (--delete, excluding output*/)"
rsync -avz --delete \
  -e "$(rsync_ssh_cmd)" \
  --exclude '__pycache__' \
  --exclude '/.venv/' \
  --exclude '/.venv*/' \
  --exclude '/venv/' \
  --exclude '/venv*/' \
  --exclude '/.mypy_cache/' \
  --exclude '/.pytest_cache/' \
  --exclude '/.ruff_cache/' \
  --exclude '/.cache/' \
  --exclude '/.git/' \
  --exclude '/rust_sampler/target/' \
  --exclude '/rust_sampler/.venv/' \
  --exclude '/rust_sampler/.maturin/' \
  --exclude '*.pyc' \
  --exclude '/output/' \
  --exclude '/output*/' \
  "$LOCAL_SRC/" "$REMOTE_DST/"

echo "[sync→] trial data: $TRIAL_OUTPUT_DIR"
TRIAL_RSYNC_ARGS=(
  -avz
  -e "$(rsync_ssh_cmd)"
  --exclude '__pycache__'
  --include '/interactions.npz'
  --include '/item_index.csv'
  --include '/user_index.csv'
  --include '/item_popularity.npy'
  --include '/dropped.npz'
)

if [[ "$RESUME_SYNC" == "1" ]]; then
  TRIAL_RSYNC_ARGS+=(
    --include '/checkpoint.pt'
    --include '/best_model.pt'
    --include '/best_embeddings.pt'
  )
fi

TRIAL_RSYNC_ARGS+=(
  --exclude '*'
  "$LOCAL_OUT/" "$REMOTE_DST/$TRIAL_OUTPUT_DIR/"
)

rsync "${TRIAL_RSYNC_ARGS[@]}"
