"""Re-cluster any model's item embeddings after filtering low-quality items.

Reads item_embeddings.csv from OUTPUT_DIR (or --source-dir), prunes items
below a popularity threshold, re-clusters, enriches, and writes *_clean_*
output files.

Usage:
    python clean_clusters.py                          # clean current model
    python clean_clusters.py --name xsimgcl           # custom output prefix
    python clean_clusters.py --min-popularity 500 --clusters 60
    python clean_clusters.py --source-dir /path/to/other/output
"""

import argparse
import csv
import os
import subprocess
import sys

import numpy as np

from cluster_export import export_cluster_artifacts
from config import NUM_CLUSTERS, OUTPUT_DIR

# Tag categories used as semantic features for clustering.
# Themes and demographics are the most meaningful for grouping similar anime.
SEMANTIC_TAG_CATEGORIES = (
    "Theme-%",
    "Demographic",
    "Setting-Scene",
    "Setting-Universe",
    "Setting-Time",
)


def load_item_embeddings(path):
    with open(path) as f:
        reader = csv.DictReader(f)
        rows = list(reader)

    dim_cols = [k for k in rows[0] if k.startswith("d")]
    anime_ids = [int(r["anime_id"]) for r in rows]
    emb = np.array([[float(r[d]) for d in dim_cols] for r in rows], dtype=np.float32)
    return anime_ids, emb


def fetch_metadata(anime_ids):
    """Query postgres for popularity and score of all anime_ids."""
    query = """
COPY (
  SELECT id, popularity, average_score, title_romaji, title_english,
         format, season_year, episodes,
         (SELECT string_agg(ge.name, ', ')
          FROM anime_genre g JOIN genre ge ON ge.id = g.genre_id
          WHERE g.anime_id = a.id) AS genres
  FROM anime a
) TO STDOUT WITH CSV HEADER
"""
    result = subprocess.run(
        ["docker", "exec", "-i", "anigraph-postgres",
         "psql", "-U", "anigraph", "-c", query],
        capture_output=True, text=True,
    )
    if result.returncode != 0:
        print("psql error:", result.stderr, file=sys.stderr)
        sys.exit(1)

    meta = {}
    for m in csv.DictReader(result.stdout.strip().splitlines()):
        meta[int(m["id"])] = m
    return meta


def fetch_semantic_features(anime_ids):
    """Build multi-hot genre + tag + format vectors for each anime."""
    cat_clauses = " OR ".join(f"t.category LIKE '{c}'" for c in SEMANTIC_TAG_CATEGORIES)
    query = f"""
COPY (
  SELECT at.anime_id, t.id AS tag_id
  FROM anime_tag at
  JOIN tag t ON t.id = at.tag_id
  WHERE ({cat_clauses})
    AND COALESCE(at.rank, 100) <= 85
  ORDER BY at.anime_id, t.id
) TO STDOUT WITH CSV HEADER
"""
    result = subprocess.run(
        ["docker", "exec", "-i", "anigraph-postgres",
         "psql", "-U", "anigraph", "-c", query],
        capture_output=True, text=True,
    )
    if result.returncode != 0:
        print("psql error (tags):", result.stderr, file=sys.stderr)
        sys.exit(1)

    # Collect tag assignments
    anime_tags = {}
    all_tag_ids = set()
    for row in csv.DictReader(result.stdout.strip().splitlines()):
        aid = int(row["anime_id"])
        tid = int(row["tag_id"])
        anime_tags.setdefault(aid, set()).add(tid)
        all_tag_ids.add(tid)

    return anime_tags, all_tag_ids


def build_semantic_matrix(anime_ids, meta, anime_tags, all_tag_ids, semantic_weight=0.3):
    """Build a weighted semantic feature matrix aligned with anime_ids."""
    # Stable ordering for tag columns
    tag_list = sorted(all_tag_ids)
    tag_idx = {t: i for i, t in enumerate(tag_list)}

    # Genre vocabulary from metadata
    all_genres = set()
    for aid in anime_ids:
        info = meta.get(aid)
        if info and info.get("genres"):
            all_genres.update(g.strip() for g in info["genres"].split(","))
    genre_list = sorted(all_genres)
    genre_idx = {g: i for i, g in enumerate(genre_list)}

    # Format vocabulary
    all_formats = set()
    for aid in anime_ids:
        info = meta.get(aid)
        if info and info.get("format"):
            all_formats.add(info["format"])
    format_list = sorted(all_formats)
    format_idx = {f: i for i, f in enumerate(format_list)}

    n = len(anime_ids)
    n_features = len(genre_list) + len(tag_list) + len(format_list)
    mat = np.zeros((n, n_features), dtype=np.float32)

    for i, aid in enumerate(anime_ids):
        offset = 0
        # Genres
        info = meta.get(aid)
        if info and info.get("genres"):
            for g in info["genres"].split(","):
                g = g.strip()
                if g in genre_idx:
                    mat[i, offset + genre_idx[g]] = 1.0
        offset += len(genre_list)
        # Tags
        for tid in anime_tags.get(aid, []):
            if tid in tag_idx:
                mat[i, offset + tag_idx[tid]] = 1.0
        offset += len(tag_list)
        # Format
        if info and info.get("format") and info["format"] in format_idx:
            mat[i, offset + format_idx[info["format"]]] = 1.0

    # L2-normalize rows, then scale down so CF signal dominates
    norms = np.linalg.norm(mat, axis=1, keepdims=True)
    norms[norms == 0] = 1.0
    mat = mat / norms * semantic_weight

    print(f"Semantic features: {n_features} dims "
          f"({len(genre_list)} genres, {len(tag_list)} tags, {len(format_list)} formats), "
          f"weight={semantic_weight}")
    return mat


def build_keep_mask(anime_ids, meta, min_popularity):
    keep = []
    for aid in anime_ids:
        info = meta.get(aid)
        if info is None:
            keep.append(False)
            continue
        pop = int(info["popularity"]) if info["popularity"] else 0
        has_score = bool(info["average_score"])
        keep.append(pop >= min_popularity and (has_score or pop >= min_popularity * 4))
    return np.array(keep, dtype=bool)


def enrich(input_csv, output_csv, meta):
    fieldnames = [
        "cluster_id", "anime_id", "score", "rank", "is_bridge",
        "title_romaji", "title_english", "format", "season_year",
        "average_score", "popularity", "episodes", "genres",
    ]
    with open(input_csv) as src, open(output_csv, "w", newline="") as dst:
        reader = csv.DictReader(src)
        writer = csv.DictWriter(dst, fieldnames=fieldnames)
        writer.writeheader()
        for row in reader:
            info = meta.get(int(row["anime_id"]), {})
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


def clean_and_export(name="clean", source_dir=None, min_popularity=500,
                     clusters=NUM_CLUSTERS, semantic=False, semantic_weight=0.3):
    """Re-cluster item embeddings after filtering low-quality items.

    Can be called from run_pipeline.py or from the CLI.
    """
    source_dir = source_dir or OUTPUT_DIR
    emb_path = os.path.join(source_dir, "item_embeddings.csv")

    anime_ids, embeddings = load_item_embeddings(emb_path)
    print(f"Loaded {len(anime_ids)} item embeddings from {emb_path}")

    meta = fetch_metadata(anime_ids)
    print(f"Fetched metadata for {len(meta)} items from postgres")

    keep_mask = build_keep_mask(anime_ids, meta, min_popularity)
    kept = int(keep_mask.sum())
    dropped = len(anime_ids) - kept
    print(f"Filter (pop>={min_popularity}, has score or pop>={min_popularity * 4}): "
          f"keeping {kept}, dropping {dropped} ({dropped / len(anime_ids) * 100:.1f}%)")

    filtered_emb = embeddings[keep_mask]
    filtered_anime_ids = [aid for aid, k in zip(anime_ids, keep_mask) if k]

    # Build semantic features for clustering if requested
    enriched_emb = None
    if semantic:
        anime_tags, all_tag_ids = fetch_semantic_features(filtered_anime_ids)
        sem_mat = build_semantic_matrix(
            filtered_anime_ids, meta, anime_tags, all_tag_ids,
            semantic_weight=semantic_weight,
        )
        enriched_emb = np.hstack([filtered_emb, sem_mat])
        print(f"Combined embedding: {filtered_emb.shape[1]} CF + {sem_mat.shape[1]} semantic "
              f"= {enriched_emb.shape[1]} dims")

    # Read item_index to map anime_id -> row info for export
    index_path = os.path.join(source_dir, "item_index.csv")
    with open(index_path) as f:
        all_index_rows = list(csv.DictReader(f))
    index_by_anime = {int(r["anime_id"]): r for r in all_index_rows}
    filtered_rows = [index_by_anime[aid] for aid in filtered_anime_ids]

    # Temporarily swap item_index.csv for the filtered version
    local_index = os.path.join(OUTPUT_DIR, "item_index.csv")
    backup_index = os.path.join(OUTPUT_DIR, "item_index.csv.clean.bak")
    os.rename(local_index, backup_index)
    try:
        with open(local_index, "w", newline="") as f:
            writer = csv.DictWriter(f, fieldnames=["anilist_media_id", "anime_id", "train_idx"])
            writer.writeheader()
            for new_idx, row in enumerate(filtered_rows):
                writer.writerow({
                    "anilist_media_id": row["anilist_media_id"],
                    "anime_id": row["anime_id"],
                    "train_idx": str(new_idx),
                })

        prefix = name
        cluster_name = f"{prefix}_clean_clusters.csv"
        export_cluster_artifacts(
            user_emb=None,
            item_emb=filtered_emb,
            user_output_name=f"{prefix}_clean_user_embeddings.csv",
            item_output_name=f"{prefix}_clean_item_embeddings.csv",
            cluster_output_name=cluster_name,
            num_clusters=clusters,
            cluster_emb=enriched_emb,
        )
    finally:
        os.rename(backup_index, local_index)

    # Enrich
    cluster_path = os.path.join(OUTPUT_DIR, cluster_name)
    enriched_name = f"{prefix}_clean_clusters_enriched.csv"
    enriched_path = os.path.join(OUTPUT_DIR, enriched_name)
    enrich(cluster_path, enriched_path, meta)
    print(f"\nDone: {enriched_path}")


def main():
    parser = argparse.ArgumentParser(description=__doc__,
                                     formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--source-dir", default=None,
                        help="Directory with item_embeddings.csv (default: OUTPUT_DIR)")
    parser.add_argument("--name", default="clean",
                        help="Output prefix, e.g. 'xsimgcl' -> xsimgcl_clean_clusters.csv")
    parser.add_argument("--min-popularity", type=int, default=500)
    parser.add_argument("--clusters", type=int, default=NUM_CLUSTERS)
    parser.add_argument("--semantic", action="store_true",
                        help="Enrich CF embeddings with genre/tag/format features for clustering")
    parser.add_argument("--semantic-weight", type=float, default=0.3,
                        help="Relative weight of semantic vs CF features (default: 0.3)")
    args = parser.parse_args()
    clean_and_export(
        name=args.name,
        source_dir=args.source_dir,
        min_popularity=args.min_popularity,
        clusters=args.clusters,
        semantic=args.semantic,
        semantic_weight=args.semantic_weight,
    )


if __name__ == "__main__":
    main()
