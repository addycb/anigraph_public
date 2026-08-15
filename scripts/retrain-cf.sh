#!/usr/bin/env bash
# Retrain collaborative filtering embeddings and import into Postgres.
#
# Usage:
#   ./scripts/retrain-cf.sh                                # full pipeline (train + import)
#   ./scripts/retrain-cf.sh --skip-train                  # re-import existing artifacts
#   ./scripts/retrain-cf.sh --skip-train --model ease     # import existing EASE artifacts
#
# Intended to run weekly via cron:
#   0 3 * * 0 /path/to/anigraph/scripts/retrain-cf.sh >> /var/log/anigraph-cf.log 2>&1

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
PROJECT_DIR="$(dirname "$SCRIPT_DIR")"

cd "$PROJECT_DIR"

MODEL="default"
SKIP_TRAIN=0

while [[ $# -gt 0 ]]; do
    case "$1" in
        --skip-train)
            SKIP_TRAIN=1
            shift
            ;;
        --model)
            MODEL="${2:-}"
            if [[ -z "$MODEL" ]]; then
                echo "--model requires a value" >&2
                exit 1
            fi
            shift 2
            ;;
        --help|-h)
            sed -n '1,12p' "$0"
            exit 0
            ;;
        *)
            echo "Unknown argument: $1" >&2
            exit 1
            ;;
    esac
done

if [[ "$MODEL" != "default" && "$MODEL" != "ease" ]]; then
    echo "Unsupported model: $MODEL (expected default or ease)" >&2
    exit 1
fi

if [[ "$MODEL" == "ease" && "$SKIP_TRAIN" -ne 1 ]]; then
    echo "EASE import is import-only in this script. Run EASE export first, then use --skip-train --model ease." >&2
    exit 1
fi

echo "=== CF import started at $(date -Iseconds) | model=$MODEL | skip_train=$SKIP_TRAIN ==="

if [[ "$SKIP_TRAIN" -eq 1 ]]; then
    echo "Skipping training, running import only..."
    docker compose --profile pipeline run --rm --no-deps -e CF_MODEL="$MODEL" cf-import
else
    echo "Running full pipeline (train + import)..."
    docker compose --profile pipeline up --build --abort-on-container-exit cf-trainer
    docker compose --profile pipeline run --rm --no-deps -e CF_MODEL="$MODEL" cf-import
fi

echo "=== CF import completed at $(date -Iseconds) | model=$MODEL ==="
