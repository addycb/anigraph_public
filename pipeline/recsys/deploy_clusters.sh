#!/usr/bin/env bash
# Deploy cleaned cluster model to production.
# Usage: ./deploy_clusters.sh <clean_prefix>
# Example: ./deploy_clusters.sh xsimgcl_e10_70
set -euo pipefail

PREFIX="${1:?Usage: ./deploy_clusters.sh <clean_prefix> (e.g. xsimgcl_e10_70)}"
DIR="$(cd "$(dirname "$0")" && pwd)"
OUTPUT="$DIR/output"

CLUSTERS="$OUTPUT/${PREFIX}_clean_clusters.csv"
EMBEDDINGS="$OUTPUT/${PREFIX}_clean_item_embeddings.csv"

for f in "$CLUSTERS" "$EMBEDDINGS"; do
  if [ ! -f "$f" ]; then
    echo "ERROR: $f not found" >&2
    exit 1
  fi
done

cp "$CLUSTERS" "$OUTPUT/cluster_recommendations.csv"
cp "$EMBEDDINGS" "$OUTPUT/item_embeddings.csv"
echo "Copied:"
echo "  $CLUSTERS -> cluster_recommendations.csv"
echo "  $EMBEDDINGS -> item_embeddings.csv"

cd "$DIR/../.."
git add pipeline/recsys/output/cluster_recommendations.csv pipeline/recsys/output/item_embeddings.csv
git status --short pipeline/recsys/output/

echo ""
echo "Ready to commit. Run:"
echo "  git commit -m 'update CF model: ${PREFIX}'"
echo "  git push"
