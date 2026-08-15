#!/usr/bin/env bash
# Full remote run: build_dataset (optional, if Postgres reachable from remote) →
# train → export → eval. Meant to be executed ON the MI300X host.
#
# Usage (on remote):
#   REPO_DIR=$HOME/anigraph VENV_DIR=$HOME/venvs/review_teacher \
#     bash pipeline/review_teacher/deploy/run_remote.sh [--skip-build] [--with-semid] [--profile] [--detach]
#
# When Postgres is NOT reachable from the remote box (the common case for
# a DO GPU droplet), sync `corpus.jsonl` AND (for supervision=colist) also
# `colist_positives.json` in beforehand with sync_to_remote.sh, then pass
# --skip-build.
#
# --with-semid also trains the RQ-VAE Semantic ID quantizer after export.
# --profile passes through to train.py for a torch.profiler trace.
# --detach re-launches this script inside a detached tmux session named
# `review-teacher`, so a dropped ssh connection doesn't kill training.
#   Re-attach with: tmux attach -t review-teacher
#   Status file:   artifacts/remote.status  (running | ok | failed)
#   Stdout log:    artifacts/remote.out

set -euo pipefail

REPO_DIR="${REPO_DIR:-$HOME/anigraph}"
VENV_DIR="${VENV_DIR:-$HOME/venvs/review_teacher}"
CONFIG="${CONFIG:-pipeline/review_teacher/configs/default.yaml}"
SESSION="${TMUX_SESSION:-review-teacher}"

SKIP_BUILD=false
WITH_SEMID=false
PROFILE=false
DETACH=false

PASS_ARGS=()
for arg in "$@"; do
  case "$arg" in
    --skip-build) SKIP_BUILD=true; PASS_ARGS+=("$arg") ;;
    --with-semid) WITH_SEMID=true; PASS_ARGS+=("$arg") ;;
    --profile)    PROFILE=true;    PASS_ARGS+=("$arg") ;;
    --detach)     DETACH=true ;;  # consumed here, not re-passed
  esac
done

ART_DIR="$REPO_DIR/pipeline/review_teacher/artifacts"
MODEL_DIR="$ART_DIR/model"
mkdir -p "$ART_DIR"

normalize_artifacts() {
  local file
  for file in train_log.jsonl train_meta.json torch_profile_summary.txt torch_profile.json; do
    if [[ -f "$MODEL_DIR/$file" ]]; then
      cp -f "$MODEL_DIR/$file" "$ART_DIR/$file"
    fi
  done
}

start_rocm_snapshot_watcher() {
  local watcher_log="$ART_DIR/rocm_smi.txt"
  if ! command -v rocm-smi >/dev/null 2>&1; then
    return 0
  fi
  nohup bash -lc "
    LOG=$(printf %q "$ART_DIR/remote.out")
    STATUS=$(printf %q "$ART_DIR/remote.status")
    OUT=$(printf %q "$watcher_log")
    until [ -f \"\$LOG\" ]; do sleep 1; done
    while :; do
      if grep -q '\\[train\\] profiler on:' \"\$LOG\" || grep -q \"\\[train\\] {'step': 25\" \"\$LOG\"; then
        rocm-smi --showuse --showmemuse --showpower >\"\$OUT\" 2>&1 || true
        exit 0
      fi
      s=\$(cat \"\$STATUS\" 2>/dev/null || echo running)
      [ \"\$s\" != running ] && exit 0
      sleep 2
    done
  " >/dev/null 2>&1 &
}

# --- detach mode: re-exec self inside tmux, return immediately -----------
if $DETACH; then
  if ! command -v tmux >/dev/null; then
    echo "[remote] --detach requires tmux; install with: apt-get install -y tmux" >&2
    exit 1
  fi
  if tmux has-session -t "$SESSION" 2>/dev/null; then
    echo "[remote] tmux session '$SESSION' already exists; attach or kill it first:" >&2
    echo "         tmux attach -t $SESSION   # view" >&2
    echo "         tmux kill-session -t $SESSION" >&2
    exit 1
  fi
  : > "$ART_DIR/remote.out"
  echo "running" > "$ART_DIR/remote.status"
  # shell-quote the forwarded args so spaces survive; guard empty array.
  QUOTED=""
  if (( ${#PASS_ARGS[@]} > 0 )); then
    printf -v QUOTED '%q ' "${PASS_ARGS[@]}"
  fi
  # Force bash inside tmux: process substitution `> >(tee …)` is bash-only.
  tmux new-session -d -s "$SESSION" bash -c \
    "REPO_DIR=$(printf %q "$REPO_DIR") VENV_DIR=$(printf %q "$VENV_DIR") CONFIG=$(printf %q "$CONFIG") \
     bash $(printf %q "$0") ${QUOTED} \
     > >(tee -a $(printf %q "$ART_DIR/remote.out")) 2>&1; \
     ec=\$?; \
     if [ \$ec -eq 0 ]; then echo ok > $(printf %q "$ART_DIR/remote.status"); \
     else echo failed > $(printf %q "$ART_DIR/remote.status"); fi"
  start_rocm_snapshot_watcher
  echo "[remote] launched in tmux session '$SESSION'"
  echo "[remote]   log:    tail -f $ART_DIR/remote.out"
  echo "[remote]   attach: tmux attach -t $SESSION"
  echo "[remote]   status: cat $ART_DIR/remote.status"
  exit 0
fi
# --- normal (foreground) mode --------------------------------------------

cd "$REPO_DIR"
# shellcheck disable=SC1090
source "$VENV_DIR/bin/activate"

SUPERVISION=$(python -c "from pipeline.review_teacher.config import load; print(load('$CONFIG').train.supervision)")
echo "[remote] supervision=$SUPERVISION"

if ! $SKIP_BUILD; then
  echo "[remote] build_dataset"
  python -m pipeline.review_teacher.build_dataset --config "$CONFIG"

  if [ "$SUPERVISION" = "colist" ]; then
    echo "[remote] build_positives (supervision=colist)"
    python -m pipeline.review_teacher.build_positives --config "$CONFIG"
  fi
else
  # --skip-build: we rely on the user having synced these from local.
  if [ ! -f pipeline/review_teacher/artifacts/corpus.jsonl ]; then
    echo "[remote] ERROR: --skip-build set but artifacts/corpus.jsonl is missing; run sync_to_remote.sh first." >&2
    exit 1
  fi
  if [ "$SUPERVISION" = "colist" ] && [ ! -f pipeline/review_teacher/artifacts/colist_positives.json ]; then
    echo "[remote] ERROR: supervision=colist but artifacts/colist_positives.json is missing." >&2
    echo "[remote]        Run 'python -m pipeline.review_teacher.build_positives' locally, then re-sync." >&2
    exit 1
  fi
fi

echo "[remote] train"
TRAIN_ARGS=(--config "$CONFIG")
if $PROFILE; then TRAIN_ARGS+=(--profile); fi
python -m pipeline.review_teacher.train "${TRAIN_ARGS[@]}"
normalize_artifacts

echo "[remote] export"
python -m pipeline.review_teacher.export \
  --config "$CONFIG" \
  --model pipeline/review_teacher/artifacts/model

if $WITH_SEMID; then
  echo "[remote] export_semantic_ids"
  python -m pipeline.review_teacher.export_semantic_ids --config "$CONFIG" || true
fi

echo "[remote] eval"
python -m pipeline.review_teacher.eval --config "$CONFIG" || true

normalize_artifacts
echo "[remote] done. artifacts under pipeline/review_teacher/artifacts/"
