#!/usr/bin/env bash
set -euo pipefail

REPO_DIR="${REPO_DIR:-$HOME/anigraph}"
VENV_DIR="${VENV_DIR:-$HOME/venvs/recsys}"
SESSION="${TMUX_SESSION:-xsimgcl}"
DIM="${DIM:?set DIM to 128 or 256}"
TRIAL_OUTPUT_DIR="${TRIAL_OUTPUT_DIR:?set TRIAL_OUTPUT_DIR (e.g. output_do_xsimgcl_d128)}"
DEVICE="${DEVICE:-rocm}"
PATIENCE="${PATIENCE:-15}"
EXPORT_NAME="${EXPORT_NAME:-}"

DETACH=false
RESUME=false
PROFILE=false

PASS_ARGS=()
for arg in "$@"; do
  case "$arg" in
    --detach) DETACH=true ;;
    --resume) RESUME=true; PASS_ARGS+=("$arg") ;;
    --profile) PROFILE=true; PASS_ARGS+=("$arg") ;;
    *) echo "[remote] unknown arg: $arg" >&2; exit 2 ;;
  esac
done

OUT_DIR="$REPO_DIR/pipeline/recsys/$TRIAL_OUTPUT_DIR"
mkdir -p "$OUT_DIR"

if $DETACH; then
  if ! command -v tmux >/dev/null; then
    echo "[remote] --detach requires tmux" >&2
    exit 1
  fi
  if tmux has-session -t "$SESSION" 2>/dev/null; then
    echo "[remote] tmux session '$SESSION' already exists" >&2
    exit 1
  fi
  : > "$OUT_DIR/remote.out"
  echo "running" > "$OUT_DIR/remote.status"
  QUOTED=""
  if (( ${#PASS_ARGS[@]} > 0 )); then
    printf -v QUOTED '%q ' "${PASS_ARGS[@]}"
  fi
  tmux new-session -d -s "$SESSION" bash -c \
    "REPO_DIR=$(printf %q "$REPO_DIR") VENV_DIR=$(printf %q "$VENV_DIR") DIM=$(printf %q "$DIM") \
     TRIAL_OUTPUT_DIR=$(printf %q "$TRIAL_OUTPUT_DIR") DEVICE=$(printf %q "$DEVICE") \
     PATIENCE=$(printf %q "$PATIENCE") EXPORT_NAME=$(printf %q "$EXPORT_NAME") \
     bash $(printf %q "$0") ${QUOTED} \
     > >(tee -a $(printf %q "$OUT_DIR/remote.out")) 2>&1; \
     ec=\$?; \
     if [ \$ec -eq 0 ]; then echo ok > $(printf %q "$OUT_DIR/remote.status"); \
     else echo failed > $(printf %q "$OUT_DIR/remote.status"); fi"
  echo "[remote] launched in tmux session '$SESSION'"
  echo "[remote]   log:    tail -f $OUT_DIR/remote.out"
  echo "[remote]   attach: tmux attach -t $SESSION"
  echo "[remote]   status: cat $OUT_DIR/remote.status"
  exit 0
fi

cd "$REPO_DIR/pipeline/recsys"
source "$VENV_DIR/bin/activate"

if [[ -d /opt/rocm-7.2.0 ]]; then
  export ROCM_HOME=/opt/rocm-7.2.0
  export ROCM_PATH=/opt/rocm-7.2.0
  export HIP_PATH=/opt/rocm-7.2.0/hip
  export PATH=/opt/rocm-7.2.0/bin:$PATH
  export LD_LIBRARY_PATH=/opt/rocm-7.2.0/lib:/opt/rocm-7.2.0/lib64:${LD_LIBRARY_PATH:-}
fi

if [[ ! -f "$OUT_DIR/interactions.npz" ]]; then
  echo "[remote] missing $OUT_DIR/interactions.npz — prepare local export first and sync it up" >&2
  exit 1
fi

echo "[remote] xsimgcl dim=$DIM output=$TRIAL_OUTPUT_DIR device=$DEVICE"
CMD=(python -u run_pipeline_mi300x.py --skip-export --skip-export-embeddings --device "$DEVICE" --patience "$PATIENCE")
if $RESUME; then CMD+=(--resume); fi
if $PROFILE; then CMD+=(--profile); fi
if [[ -n "$EXPORT_NAME" ]]; then CMD+=(--export-name "$EXPORT_NAME"); fi

ULTRAGCN_OUTPUT_DIR="$TRIAL_OUTPUT_DIR" \
EMBEDDING_DIM="$DIM" \
PYTORCH_ROCM_ARCH="${PYTORCH_ROCM_ARCH:-gfx942}" \
"${CMD[@]}"

echo "[remote] done. trial artifacts under pipeline/recsys/$TRIAL_OUTPUT_DIR/"
