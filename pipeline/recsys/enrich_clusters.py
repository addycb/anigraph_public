"""Enrich a cluster CSV with anime metadata from postgres.

Usage:
    python enrich_clusters.py                              # default: cluster_recommendations.csv
    python enrich_clusters.py bpr_mf_clusters.csv          # any cluster CSV in OUTPUT_DIR
"""

import csv
import os
import subprocess
import sys

OUTPUT_DIR = os.getenv("ULTRAGCN_OUTPUT_DIR", "output")


def enrich(input_name="cluster_recommendations.csv"):
    """Enrich a cluster CSV file. Returns the output path."""
    input_path = os.path.join(OUTPUT_DIR, input_name)
    base, ext = os.path.splitext(input_name)
    output_name = f"{base}_enriched{ext}"
    output_path = os.path.join(OUTPUT_DIR, output_name)

    with open(input_path) as f:
        reader = csv.DictReader(f)
        rows = list(reader)

    query = f"""
COPY (
  SELECT id, title_romaji, title_english, format, season_year,
         average_score, popularity, episodes,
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
    meta_reader = csv.DictReader(result.stdout.strip().splitlines())
    for m in meta_reader:
        meta[m["id"]] = m

    fieldnames = [
        "cluster_id", "anime_id", "score", "rank", "is_bridge",
        "title_romaji", "title_english", "format", "season_year",
        "average_score", "popularity", "episodes", "genres",
    ]

    with open(output_path, "w", newline="") as f:
        writer = csv.DictWriter(f, fieldnames=fieldnames)
        writer.writeheader()
        missing = 0
        for r in rows:
            info = meta.get(r["anime_id"], {})
            writer.writerow({
                **r,
                "title_romaji": info.get("title_romaji", ""),
                "title_english": info.get("title_english", ""),
                "format": info.get("format", ""),
                "season_year": info.get("season_year", ""),
                "average_score": info.get("average_score", ""),
                "popularity": info.get("popularity", ""),
                "episodes": info.get("episodes", ""),
                "genres": info.get("genres", ""),
            })
            if not info:
                missing += 1

    print(f"Enriched {len(rows)} rows -> {output_path}")
    if missing:
        print(f"  ({missing} rows had no matching anime in DB)")
    return output_path


if __name__ == "__main__":
    name = sys.argv[1] if len(sys.argv) > 1 else "cluster_recommendations.csv"
    enrich(name)
