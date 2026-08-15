"""Re-cluster UltraGCN item embeddings after filtering low-quality items.

Uses an external output directory as the source of embeddings/index files,
then writes cleaned duplicate artifacts into this repo's OUTPUT_DIR.

The cleaning metadata comes from the source enriched cluster CSV, so this
script does not require Postgres or Docker access. That metadata source is
inherently sparse, though: it only includes anime that made it into the
source cluster export. To avoid silently dropping valid embeddings from the
direct-recommendation catalog, items missing metadata are kept by default.

Usage:
    python cluster_ultragcn_clean.py
    python cluster_ultragcn_clean.py --source-dir /home/amx/Downloads/output
    python cluster_ultragcn_clean.py --min-popularity 500 --clusters 60
"""

import argparse
import csv
import os

import numpy as np

from cluster_export import export_cluster_artifacts
from config import OUTPUT_DIR


def load_item_embeddings(path):
    with open(path) as f:
        reader = csv.DictReader(f)
        rows = list(reader)

    dim_cols = [k for k in rows[0] if k.startswith("d")]
    anime_ids = [int(r["anime_id"]) for r in rows]
    emb = np.array([[float(r[d]) for d in dim_cols] for r in rows], dtype=np.float32)
    return anime_ids, emb


def load_item_index(path):
    with open(path) as f:
        rows = list(csv.DictReader(f))
    by_anime_id = {int(r["anime_id"]): r for r in rows}
    return rows, by_anime_id


def load_cleaning_metadata(enriched_clusters_path):
    """Recover per-anime metadata from an enriched cluster CSV."""
    meta = {}
    with open(enriched_clusters_path) as f:
        for row in csv.DictReader(f):
            aid = int(row["anime_id"])
            if aid in meta:
                continue
            popularity_raw = row.get("popularity", "")
            avg_score_raw = row.get("average_score", "")
            meta[aid] = {
                "title_romaji": row.get("title_romaji", ""),
                "title_english": row.get("title_english", ""),
                "format": row.get("format", ""),
                "season_year": row.get("season_year", ""),
                "average_score": avg_score_raw,
                "popularity": popularity_raw,
                "episodes": row.get("episodes", ""),
                "genres": row.get("genres", ""),
                "_popularity": int(float(popularity_raw)) if popularity_raw else 0,
                "_has_score": bool(avg_score_raw),
            }
    return meta


def build_keep_mask(anime_ids, meta, min_popularity, keep_missing_meta=True):
    keep = []
    missing_meta = 0
    for aid in anime_ids:
        info = meta.get(aid)
        if info is None:
            missing_meta += 1
            keep.append(keep_missing_meta)
            continue
        popularity = info["_popularity"]
        has_score = info["_has_score"]
        keep.append(popularity >= min_popularity and (has_score or popularity >= min_popularity * 4))
    return np.array(keep, dtype=bool), missing_meta


def write_filtered_item_index(path, kept_rows):
    with open(path, "w", newline="") as f:
        writer = csv.DictWriter(f, fieldnames=["anilist_media_id", "anime_id", "train_idx"])
        writer.writeheader()
        for new_idx, row in enumerate(kept_rows):
            writer.writerow({
                "anilist_media_id": row["anilist_media_id"],
                "anime_id": row["anime_id"],
                "train_idx": str(new_idx),
            })


def enrich_from_meta(input_csv_path, output_csv_path, meta):
    fieldnames = [
        "cluster_id", "anime_id", "score", "rank", "is_bridge",
        "title_romaji", "title_english", "format", "season_year",
        "average_score", "popularity", "episodes", "genres",
    ]

    with open(input_csv_path) as src, open(output_csv_path, "w", newline="") as dst:
        reader = csv.DictReader(src)
        writer = csv.DictWriter(dst, fieldnames=fieldnames)
        writer.writeheader()
        missing = 0
        for row in reader:
            info = meta.get(int(row["anime_id"]))
            if info is None:
                missing += 1
                info = {}
            writer.writerow({
                **row,
                "title_romaji": info.get("title_romaji", ""),
                "title_english": info.get("title_english", ""),
                "format": info.get("format", ""),
                "season_year": info.get("season_year", ""),
                "average_score": info.get("average_score", ""),
                "popularity": info.get("popularity", ""),
                "episodes": info.get("episodes", ""),
                "genres": info.get("genres", ""),
            })
    return missing


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--source-dir", default="/home/amx/Downloads/output")
    parser.add_argument("--min-popularity", type=int, default=500)
    parser.add_argument("--clusters", type=int, default=60)
    parser.add_argument(
        "--drop-missing-meta",
        action="store_true",
        help="Drop items missing metadata in the source enriched cluster export (old behavior).",
    )
    args = parser.parse_args()

    source_dir = args.source_dir
    item_emb_path = os.path.join(source_dir, "item_embeddings.csv")
    item_index_path = os.path.join(source_dir, "item_index.csv")
    enriched_clusters_path = os.path.join(source_dir, "cluster_recommendations_enriched.csv")

    anime_ids, embeddings = load_item_embeddings(item_emb_path)
    source_rows, source_index_by_anime = load_item_index(item_index_path)
    meta = load_cleaning_metadata(enriched_clusters_path)
    print(f"Loaded {len(anime_ids)} UltraGCN item embeddings from {source_dir}")

    keep_mask, missing_meta = build_keep_mask(
        anime_ids,
        meta,
        args.min_popularity,
        keep_missing_meta=not args.drop_missing_meta,
    )
    kept_count = int(keep_mask.sum())
    dropped = len(anime_ids) - kept_count
    print(
        f"Filter: keep popularity>={args.min_popularity} and "
        f"(has score or popularity>={args.min_popularity * 4}) -> "
        f"keeping {kept_count}, dropping {dropped} ({dropped / len(anime_ids) * 100:.1f}%)"
    )
    if missing_meta:
        behavior = "dropping" if args.drop_missing_meta else "keeping"
        print(
            f"  Metadata missing for {missing_meta} items in {os.path.basename(enriched_clusters_path)}; "
            f"{behavior} them to avoid accidental catalog loss."
        )

    filtered_emb = embeddings[keep_mask]
    filtered_anime_ids = [aid for aid, keep in zip(anime_ids, keep_mask) if keep]
    filtered_rows = [source_index_by_anime[aid] for aid in filtered_anime_ids]

    local_index_path = os.path.join(OUTPUT_DIR, "item_index.csv")
    backup_index_path = os.path.join(OUTPUT_DIR, "item_index.csv.ultragcn_clean.bak")
    os.rename(local_index_path, backup_index_path)
    try:
        write_filtered_item_index(local_index_path, filtered_rows)
        export_cluster_artifacts(
            user_emb=None,
            item_emb=filtered_emb,
            user_output_name="ultragcn_clean_user_embeddings.csv",
            item_output_name="ultragcn_clean_item_embeddings.csv",
            cluster_output_name="ultragcn_clean_clusters.csv",
            num_clusters=args.clusters,
        )
    finally:
        os.rename(backup_index_path, local_index_path)

    missing = enrich_from_meta(
        os.path.join(OUTPUT_DIR, "ultragcn_clean_clusters.csv"),
        os.path.join(OUTPUT_DIR, "ultragcn_clean_clusters_enriched.csv"),
        meta,
    )
    print(f"Enriched cleaned clusters -> {OUTPUT_DIR}/ultragcn_clean_clusters_enriched.csv")
    if missing:
        print(f"  Missing metadata for {missing} rows")


if __name__ == "__main__":
    main()
