#!/usr/bin/env bash
set -euo pipefail
: "${REMOTE:?set REMOTE=user@host}"

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../../.." && pwd)"
REMOTE_DIR="${REMOTE_DIR:-anigraph}"
VENV_PATH="${VENV_PATH:-\$HOME/venvs/recsys}"
SSH_CONTROL_PATH="${SSH_CONTROL_PATH:-/tmp/xsimgcl-%r@%h:%p}"
STREAM_RETRY_DELAY="${STREAM_RETRY_DELAY:-15}"
SYNC_RETRIES="${SYNC_RETRIES:-20}"

DIM=""
RESUME=false
PROFILE=false
SYNC_BACK=true

while [[ $# -gt 0 ]]; do
  case "$1" in
    --dim) DIM="$2"; shift 2 ;;
    --resume) RESUME=true; shift ;;
    --profile) PROFILE=true; shift ;;
    --no-sync-back) SYNC_BACK=false; shift ;;
    *) echo "[run_all] unknown arg: $1" >&2; exit 2 ;;
  esac
done

if [[ "$DIM" != "128" && "$DIM" != "256" ]]; then
  echo "[run_all] use --dim 128 or --dim 256" >&2
  exit 2
fi

TRIAL_OUTPUT_DIR="${TRIAL_OUTPUT_DIR:-output_do_xsimgcl_d${DIM}}"
EXPORT_NAME="${EXPORT_NAME:-xsimgcl_do_d${DIM}}"

# shellcheck disable=SC1091
source "$REPO_ROOT/pipeline/review_teacher/deploy/ssh_common.sh"

prepare_local_export() {
  local out_dir="$REPO_ROOT/pipeline/recsys/$TRIAL_OUTPUT_DIR"
  if [[ -f "$out_dir/interactions.npz" && -f "$out_dir/item_index.csv" && -f "$out_dir/user_index.csv" ]]; then
    echo "[run_all] local export already present in $TRIAL_OUTPUT_DIR"
    return 0
  fi
  echo "[run_all] 0/6 prepare local export_data into $TRIAL_OUTPUT_DIR"
  (
    cd "$REPO_ROOT/pipeline/recsys"
    ULTRAGCN_OUTPUT_DIR="$TRIAL_OUTPUT_DIR" \
    EMBEDDING_DIM="$DIM" \
    python run_pipeline.py --skip-train --skip-export-embeddings --device cpu
  )
}

remote_status() {
  ssh_do "cat $REMOTE_DIR/pipeline/recsys/$TRIAL_OUTPUT_DIR/remote.status 2>/dev/null || echo running"
}

sync_back_with_retries() {
  local attempt
  for ((attempt = 1; attempt <= SYNC_RETRIES; attempt++)); do
    if REMOTE="$REMOTE" REMOTE_DIR="$REMOTE_DIR" TRIAL_OUTPUT_DIR="$TRIAL_OUTPUT_DIR" bash "$SCRIPT_DIR/sync_from_remote.sh"; then
      return 0
    fi
    echo "[run_all] sync_from_remote retry $attempt/$SYNC_RETRIES after SSH failure" >&2
    sleep "$STREAM_RETRY_DELAY"
  done
  return 1
}

prepare_local_export

trap close_ssh_master EXIT
open_ssh_master

echo "[run_all] 1/6 sync_to_remote"
RESUME_SYNC=0
if $RESUME; then
  RESUME_SYNC=1
fi
REMOTE="$REMOTE" REMOTE_DIR="$REMOTE_DIR" TRIAL_OUTPUT_DIR="$TRIAL_OUTPUT_DIR" RESUME_SYNC="$RESUME_SYNC" bash "$SCRIPT_DIR/sync_to_remote.sh"

echo "[run_all] 2/6 ensure python env"
ssh_do "
  set -e
  if [ -d $VENV_PATH ] && $VENV_PATH/bin/python -c 'import torch, scipy, sklearn' 2>/dev/null; then
    echo '[remote] venv + deps already installed — skipping bootstrap'
  else
    REPO_DIR=\$HOME/$REMOTE_DIR bash \$HOME/$REMOTE_DIR/pipeline/recsys/deploy/setup_mi300x.sh
  fi
"

echo "[run_all] 3/6 launch detached trial"
REMOTE_ARGS=(--detach)
if $RESUME; then REMOTE_ARGS+=(--resume); fi
if $PROFILE; then REMOTE_ARGS+=(--profile); fi
ssh_do "REPO_DIR=\$HOME/$REMOTE_DIR VENV_DIR=$VENV_PATH DIM=$DIM TRIAL_OUTPUT_DIR=$TRIAL_OUTPUT_DIR EXPORT_NAME=$EXPORT_NAME \
  bash \$HOME/$REMOTE_DIR/pipeline/recsys/deploy/run_remote.sh ${REMOTE_ARGS[*]}"

STATUS="$REMOTE_DIR/pipeline/recsys/$TRIAL_OUTPUT_DIR/remote.status"
LOG="$REMOTE_DIR/pipeline/recsys/$TRIAL_OUTPUT_DIR/remote.out"
echo "[run_all] 4/6 streaming $LOG"
REMOTE_RC=0
STREAM_FROM_START=true
while :; do
  set +e
  if $STREAM_FROM_START; then
    ssh_do "
      until [ -f $LOG ]; do sleep 1; done
      tail -n +1 -F $LOG &
      TAIL_PID=\$!
      while :; do
        s=\$(cat $STATUS 2>/dev/null || echo running)
        if [ \"\$s\" != running ]; then
          sleep 2
          kill \$TAIL_PID 2>/dev/null || true
          echo
          echo \"[remote] status=\$s\"
          [ \"\$s\" = ok ] && exit 0 || exit 1
        fi
        sleep 5
      done
    "
  else
    ssh_do "
      until [ -f $LOG ]; do sleep 1; done
      tail -n 25 -F $LOG &
      TAIL_PID=\$!
      while :; do
        s=\$(cat $STATUS 2>/dev/null || echo running)
        if [ \"\$s\" != running ]; then
          sleep 2
          kill \$TAIL_PID 2>/dev/null || true
          echo
          echo \"[remote] status=\$s\"
          [ \"\$s\" = ok ] && exit 0 || exit 1
        fi
        sleep 5
      done
    "
  fi
  rc=$?
  set -e
  if [[ "$rc" -eq 0 ]]; then
    REMOTE_RC=0
    break
  fi
  status="$(remote_status 2>/dev/null || echo unreachable)"
  if [[ "$status" == "ok" ]]; then
    echo "[run_all] stream disconnected, but remote.status=ok" >&2
    REMOTE_RC=0
    break
  fi
  if [[ "$status" == "failed" ]]; then
    echo "[run_all] remote run failed" >&2
    REMOTE_RC=1
    break
  fi
  echo "[run_all] stream disconnected while remote is still running; reconnecting in ${STREAM_RETRY_DELAY}s" >&2
  STREAM_FROM_START=false
  sleep "$STREAM_RETRY_DELAY"
done

if $SYNC_BACK; then
  echo "[run_all] 5/6 sync_from_remote"
  sync_back_with_retries
else
  echo "[run_all] 5/6 skipped (--no-sync-back)"
fi

echo "[run_all] 6/6 local postprocess hint"
echo "  cd pipeline/recsys && ULTRAGCN_OUTPUT_DIR=$TRIAL_OUTPUT_DIR EMBEDDING_DIM=$DIM python run_pipeline.py --skip-export --skip-train --device cpu"

exit "$REMOTE_RC"
