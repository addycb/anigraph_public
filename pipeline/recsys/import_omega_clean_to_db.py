"""Import omega-clean browse artifacts into dedicated Postgres tables.

Usage:
    python import_omega_clean_to_db.py
    python import_omega_clean_to_db.py --item-csv output/omega_svd_clean_item_embeddings.csv \
        --cluster-csv output/omega_svd_clean_clusters.csv
"""

import argparse
import csv
import os

import psycopg2.extras

from db import connect

SCRIPT_DIR = os.path.dirname(os.path.abspath(__file__))


def main():
    parser = argparse.ArgumentParser(description="Import omega-clean browse artifacts")
    parser.add_argument(
        "--item-csv",
        default=os.path.join(SCRIPT_DIR, "omega_svd_clean_item_embeddings.csv"),
    )
    parser.add_argument(
        "--cluster-csv",
        default=os.path.join(SCRIPT_DIR, "omega_svd_clean_clusters.csv"),
    )
    args = parser.parse_args()

    conn = connect()
    cur = conn.cursor()

    cur.execute("SELECT COALESCE(MAX(model_version), 0) + 1 FROM omega_item_embedding")
    model_version = cur.fetchone()[0]
    print(f"Importing omega-clean browse artifacts as model_version={model_version}")

    cur.execute("DELETE FROM omega_cluster_recommendation")
    cur.execute("DELETE FROM omega_item_embedding")

    with open(args.item_csv) as f:
        reader = csv.DictReader(f)
        item_rows = []
        for row in reader:
            dim_cols = [k for k in row.keys() if k.startswith("d")]
            emb = [float(row[k]) for k in dim_cols]
            item_rows.append((
                int(row["anime_id"]),
                emb,
                int(row["cluster_id"]),
                model_version,
            ))

    psycopg2.extras.execute_values(
        cur,
        "INSERT INTO omega_item_embedding (anime_id, embedding, cluster_id, model_version) VALUES %s",
        item_rows,
        template="(%s, %s::float4[], %s, %s)",
        page_size=500,
    )
    print(f"  omega_item_embedding: {len(item_rows)} rows")

    with open(args.cluster_csv) as f:
        reader = csv.DictReader(f)
        cluster_rows = [
            (
                int(row["cluster_id"]),
                int(row["anime_id"]),
                float(row["score"]),
                int(row["rank"]),
                str(row.get("is_bridge", "false")).lower() == "true",
                model_version,
            )
            for row in reader
        ]

    psycopg2.extras.execute_values(
        cur,
        "INSERT INTO omega_cluster_recommendation (cluster_id, anime_id, score, rank, is_bridge, model_version) VALUES %s",
        cluster_rows,
        page_size=1000,
    )
    print(f"  omega_cluster_recommendation: {len(cluster_rows)} rows")

    conn.commit()
    cur.close()
    conn.close()
    print("Omega-clean browse import complete.")


if __name__ == "__main__":
    main()
