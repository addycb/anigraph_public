"""Re-cluster OmegaSVD item embeddings after filtering low-quality items.

Drops items below a popularity threshold before clustering, so cluster
budget isn't wasted on ultra-obscure content nobody will discover.

Usage:
    python cluster_omega_svd_clean.py [--min-popularity 500] [--clusters 60]
"""

import argparse
import csv
import os
import subprocess
import sys
import tempfile

import numpy as np

from cluster_export import export_cluster_artifacts
from config import NUM_CLUSTERS, OUTPUT_DIR


def load_item_embeddings(path):
    """Load omega_svd_item_embeddings.csv -> (anime_ids, embeddings array)."""
    with open(path) as f:
        reader = csv.DictReader(f)
        rows = list(reader)

    dim_cols = [k for k in rows[0] if k.startswith("d")]
    anime_ids = [int(r["anime_id"]) for r in rows]
    emb = np.array([[float(r[d]) for d in dim_cols] for r in rows], dtype=np.float32)
    return anime_ids, emb, dim_cols


def fetch_popularity(anime_ids):
    """Query postgres for popularity of all anime_ids."""
    id_list = ",".join(str(a) for a in set(anime_ids))
    sql = f"COPY (SELECT id, popularity FROM anime WHERE id = ANY(ARRAY[{id_list}])) TO STDOUT WITH CSV HEADER;\n"

    with tempfile.NamedTemporaryFile(mode="w", suffix=".sql", delete=False) as tf:
        tf.write(sql)
        tf_path = tf.name

    try:
        subprocess.run(
            ["docker", "cp", tf_path, "anigraph-postgres:/tmp/query.sql"],
            check=True,
            capture_output=True,
        )
        result = subprocess.run(
            ["docker", "exec", "anigraph-postgres", "psql", "-U", "anigraph", "-f", "/tmp/query.sql"],
            capture_output=True,
            text=True,
        )
    finally:
        os.unlink(tf_path)

    if result.returncode != 0:
        print("psql error:", result.stderr, file=sys.stderr)
        sys.exit(1)

    pop = {}
    for m in csv.DictReader(result.stdout.strip().splitlines()):
        pop[int(m["id"])] = int(m["popularity"]) if m["popularity"] else 0
    return pop


def rebuild_index_for_filtered(kept_train_idxs):
    """Build a new item_index.csv with only the kept items, re-indexed."""
    with open(os.path.join(OUTPUT_DIR, "item_index.csv")) as f:
        all_rows = list(csv.DictReader(f))

    kept_set = set(kept_train_idxs)
    filtered = [r for r in all_rows if int(r["train_idx"]) in kept_set]

    # Write a temporary filtered index that export_cluster_artifacts can read
    out_path = os.path.join(OUTPUT_DIR, "item_index_filtered.csv")
    with open(out_path, "w", newline="") as f:
        writer = csv.DictWriter(f, fieldnames=["anilist_media_id", "anime_id", "train_idx"])
        writer.writeheader()
        for new_idx, row in enumerate(filtered):
            writer.writerow({
                "anilist_media_id": row["anilist_media_id"],
                "anime_id": row["anime_id"],
                "train_idx": str(new_idx),
            })
    return out_path


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--min-popularity", type=int, default=500)
    parser.add_argument("--clusters", type=int, default=60)
    args = parser.parse_args()

    emb_path = os.path.join(OUTPUT_DIR, "omega_svd_item_embeddings.csv")
    anime_ids, embeddings, dim_cols = load_item_embeddings(emb_path)
    print(f"Loaded {len(anime_ids)} item embeddings ({len(dim_cols)} dims)")

    # Fetch popularity and filter
    pop = fetch_popularity(anime_ids)
    keep_mask = np.array([pop.get(aid, 0) >= args.min_popularity for aid in anime_ids])
    kept_count = keep_mask.sum()
    dropped = len(anime_ids) - kept_count
    print(f"Popularity filter (>= {args.min_popularity}): keeping {kept_count}, dropping {dropped} ({dropped/len(anime_ids)*100:.1f}%)")

    filtered_emb = embeddings[keep_mask]
    filtered_anime_ids = [aid for aid, k in zip(anime_ids, keep_mask) if k]

    # We need item_index.csv to map train_idx -> anime_id for export.
    # Read the original, filter to kept items, and write a temp version.
    with open(os.path.join(OUTPUT_DIR, "item_index.csv")) as f:
        all_items = list(csv.DictReader(f))

    # Build anime_id -> original train_idx mapping
    aid_to_train_idx = {}
    for row in all_items:
        aid_to_train_idx[int(row["anime_id"])] = int(row["train_idx"])

    kept_original_idxs = [aid_to_train_idx[aid] for aid in filtered_anime_ids]

    # Swap in a filtered item_index temporarily
    orig_index = os.path.join(OUTPUT_DIR, "item_index.csv")
    backup_index = os.path.join(OUTPUT_DIR, "item_index.csv.bak")
    os.rename(orig_index, backup_index)

    try:
        with open(orig_index, "w", newline="") as f:
            writer = csv.DictWriter(f, fieldnames=["anilist_media_id", "anime_id", "train_idx"])
            writer.writeheader()
            # Map old rows to new sequential indices
            old_rows_by_idx = {int(r["train_idx"]): r for r in all_items}
            for new_idx, old_idx in enumerate(kept_original_idxs):
                row = old_rows_by_idx[old_idx]
                writer.writerow({
                    "anilist_media_id": row["anilist_media_id"],
                    "anime_id": row["anime_id"],
                    "train_idx": str(new_idx),
                })

        export_cluster_artifacts(
            user_emb=None,
            item_emb=filtered_emb,
            user_output_name="omega_svd_clean_user_embeddings.csv",
            item_output_name="omega_svd_clean_item_embeddings.csv",
            cluster_output_name="omega_svd_clean_clusters.csv",
            num_clusters=args.clusters,
        )
    finally:
        # Restore original index
        os.rename(backup_index, orig_index)

    print(f"\nDone. Cleaned clusters written to {OUTPUT_DIR}/omega_svd_clean_clusters.csv")


if __name__ == "__main__":
    main()
