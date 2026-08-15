#!/usr/bin/env bash
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
DIM=""

while [[ $# -gt 0 ]]; do
  case "$1" in
    --dim) DIM="$2"; shift 2 ;;
    *) echo "unknown arg: $1" >&2; exit 2 ;;
  esac
done

if [[ "$DIM" != "128" && "$DIM" != "256" ]]; then
  echo "use --dim 128 or --dim 256" >&2
  exit 2
fi

TRIAL_OUTPUT_DIR="${TRIAL_OUTPUT_DIR:-output_do_xsimgcl_d${DIM}}"

cd "$REPO_ROOT/pipeline/recsys"
ULTRAGCN_OUTPUT_DIR="$TRIAL_OUTPUT_DIR" \
EMBEDDING_DIM="$DIM" \
python run_pipeline.py --skip-export --skip-train --device cpu
