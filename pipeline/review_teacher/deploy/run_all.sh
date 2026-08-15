#!/usr/bin/env bash
# One-shot local driver: push code+data → (on first run) bootstrap the
# Python/ROCm env → start detached training in tmux → stream the log →
# pull artifacts back when the run finishes.
#
# Assumes cloud-init has finished (use wait_ready.sh after create_droplet.sh).
# cloud-init only installs OS packages; this script runs setup_mi300x.sh on
# the first invocation (idempotent) to create the venv + install torch+deps.
#
# Usage:
#   REMOTE=root@1.2.3.4 bash run_all.sh [--with-semid] [--profile] [--no-sync-back]
#
# Forwards --with-semid / --profile to run_remote.sh. Always passes --skip-build
# since Postgres isn't reachable from the droplet — build corpus locally first.

set -euo pipefail
: "${REMOTE:?set REMOTE=user@host}"

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../../.." && pwd)"
REMOTE_DIR="${REMOTE_DIR:-anigraph}"
SESSION="${TMUX_SESSION:-review-teacher}"
VENV_PATH="${VENV_PATH:-\$HOME/venvs/review_teacher}"
SSH_CONTROL_PATH="${SSH_CONTROL_PATH:-/tmp/review-teacher-%r@%h:%p}"
STREAM_RETRY_DELAY="${STREAM_RETRY_DELAY:-15}"
SYNC_RETRIES="${SYNC_RETRIES:-20}"

# shellcheck disable=SC1091
source "$SCRIPT_DIR/ssh_common.sh"

SYNC_BACK=true
FORWARD=()
for arg in "$@"; do
  case "$arg" in
    --no-sync-back) SYNC_BACK=false ;;
    --with-semid|--profile) FORWARD+=("$arg") ;;
    *) echo "[run_all] unknown arg: $arg" >&2; exit 2 ;;
  esac
done

remote_status() {
  ssh_do "cat $REMOTE_DIR/pipeline/review_teacher/artifacts/remote.status 2>/dev/null || echo running"
}

sync_back_with_retries() {
  local attempt
  for ((attempt = 1; attempt <= SYNC_RETRIES; attempt++)); do
    if REMOTE="$REMOTE" REMOTE_DIR="$REMOTE_DIR" bash "$SCRIPT_DIR/sync_from_remote.sh"; then
      return 0
    fi
    echo "[run_all] sync_from_remote retry $attempt/$SYNC_RETRIES after SSH failure" >&2
    sleep "$STREAM_RETRY_DELAY"
  done
  return 1
}

# --- pre-flight: required local artifacts -------------------------------
CORPUS="$REPO_ROOT/pipeline/review_teacher/artifacts/corpus.jsonl"
if [[ ! -f "$CORPUS" ]]; then
  echo "[run_all] missing $CORPUS — run 'python -m pipeline.review_teacher.build_dataset' locally first" >&2
  exit 1
fi

SUPERVISION=$(cd "$REPO_ROOT" && python -c "from pipeline.review_teacher.config import load; print(load().train.supervision)")
if [[ "$SUPERVISION" == "colist" ]]; then
  POS="$REPO_ROOT/pipeline/review_teacher/artifacts/colist_positives.json"
  if [[ ! -f "$POS" ]]; then
    echo "[run_all] supervision=colist but $POS is missing — run 'python -m pipeline.review_teacher.build_positives' locally first" >&2
    exit 1
  fi
fi

# Reuse one SSH control socket across sync/launch/stream/sync-back. This avoids
# tripping box-level SSH rate limiting and reduces reconnect churn on flaky hosts.
trap close_ssh_master EXIT
open_ssh_master

# --- 1. push ------------------------------------------------------------
echo "[run_all] 1/5 sync_to_remote"
REMOTE="$REMOTE" REMOTE_DIR="$REMOTE_DIR" bash "$SCRIPT_DIR/sync_to_remote.sh"

# --- 2. bootstrap venv+torch on first use (idempotent) ------------------
echo "[run_all] 2/5 ensure python env (setup_mi300x.sh)"
ssh_do "
  set -e
  if [ -d $VENV_PATH ] && $VENV_PATH/bin/python -c 'import torch, transformers' 2>/dev/null; then
    echo '[remote] venv + torch + transformers already installed — skipping bootstrap'
  else
    REPO_DIR=\$HOME/$REMOTE_DIR bash \$HOME/$REMOTE_DIR/pipeline/review_teacher/deploy/setup_mi300x.sh
  fi
"

# --- 3. launch detached -------------------------------------------------
echo "[run_all] 3/5 launch (detached tmux session '$SESSION')"
# shell-quote forwarded args; guard against set -u when FORWARD is empty
FWD=""
if (( ${#FORWARD[@]} > 0 )); then
  printf -v FWD '%q ' "${FORWARD[@]}"
fi
CFG_ENV=""
if [[ -n "${CONFIG:-}" ]]; then
  CFG_ENV="CONFIG=$(printf %q "$CONFIG")"
  echo "[run_all] forwarding CONFIG=$CONFIG"
fi
ssh_do "REPO_DIR=\$HOME/$REMOTE_DIR VENV_DIR=$VENV_PATH $CFG_ENV \
  bash \$HOME/$REMOTE_DIR/pipeline/review_teacher/deploy/run_remote.sh \
  --skip-build --detach $FWD"

# --- 4. stream log ------------------------------------------------------
STATUS="$REMOTE_DIR/pipeline/review_teacher/artifacts/remote.status"
LOG="$REMOTE_DIR/pipeline/review_teacher/artifacts/remote.out"
echo "[run_all] 4/5 streaming $LOG  (Ctrl-C detaches; training continues)"
echo "[run_all]   attach interactively: ssh $REMOTE -t tmux attach -t $SESSION"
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

if [[ "$REMOTE_RC" -ne 0 ]]; then
  echo "[run_all] remote run failed (rc=$REMOTE_RC)" >&2
fi

# --- 5. pull artifacts --------------------------------------------------
if $SYNC_BACK; then
  echo "[run_all] 5/5 sync_from_remote"
  sync_back_with_retries
else
  echo "[run_all] 5/5 skipped (--no-sync-back)"
fi

exit "$REMOTE_RC"
