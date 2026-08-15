"""Import cleaned UltraGCN artifacts into dedicated Postgres tables.

Stores:
  - cleaned embeddings / clusters
  - direct item-to-item recommendations derived from embedding cosine similarity
"""

import argparse
import csv
import os

import numpy as np
import psycopg2.extras

from db import connect

SCRIPT_DIR = os.path.dirname(os.path.abspath(__file__))


def main():
    parser = argparse.ArgumentParser(description="Import UltraGCN-clean browse artifacts")
    parser.add_argument(
        "--item-csv",
        default=os.path.join(SCRIPT_DIR, "ultragcn_clean_item_embeddings.csv"),
    )
    parser.add_argument(
        "--cluster-csv",
        default=os.path.join(SCRIPT_DIR, "ultragcn_clean_clusters.csv"),
    )
    parser.add_argument("--top-k", type=int, default=60)
    args = parser.parse_args()

    conn = connect()
    cur = conn.cursor()

    cur.execute("SELECT COALESCE(MAX(model_version), 0) + 1 FROM ultragcn_item_embedding")
    model_version = cur.fetchone()[0]
    print(f"Importing UltraGCN-clean browse artifacts as model_version={model_version}")

    cur.execute("DELETE FROM ultragcn_item_recommendation")
    cur.execute("DELETE FROM ultragcn_cluster_recommendation")
    cur.execute("DELETE FROM ultragcn_item_embedding")

    anime_ids = []
    emb_matrix = []
    with open(args.item_csv) as f:
        reader = csv.DictReader(f)
        item_rows = []
        for row in reader:
            dim_cols = [k for k in row.keys() if k.startswith("d")]
            emb = [float(row[k]) for k in dim_cols]
            anime_id = int(row["anime_id"])
            anime_ids.append(anime_id)
            emb_matrix.append(emb)
            item_rows.append((
                anime_id,
                emb,
                int(row["cluster_id"]),
                model_version,
            ))

    psycopg2.extras.execute_values(
        cur,
        "INSERT INTO ultragcn_item_embedding (anime_id, embedding, cluster_id, model_version) VALUES %s",
        item_rows,
        template="(%s, %s::float4[], %s, %s)",
        page_size=500,
    )
    print(f"  ultragcn_item_embedding: {len(item_rows)} rows")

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
        "INSERT INTO ultragcn_cluster_recommendation (cluster_id, anime_id, score, rank, is_bridge, model_version) VALUES %s",
        cluster_rows,
        page_size=1000,
    )
    print(f"  ultragcn_cluster_recommendation: {len(cluster_rows)} rows")

    emb_np = np.asarray(emb_matrix, dtype=np.float32)
    norms = np.linalg.norm(emb_np, axis=1, keepdims=True)
    norms[norms == 0] = 1.0
    emb_np = emb_np / norms

    top_k = min(args.top_k, max(0, emb_np.shape[0] - 1))
    direct_rows = []
    if top_k > 0:
        chunk_size = 512
        for start in range(0, emb_np.shape[0], chunk_size):
            end = min(start + chunk_size, emb_np.shape[0])
            scores = emb_np[start:end] @ emb_np.T
            row_idx = np.arange(end - start)
            scores[row_idx, start + row_idx] = -np.inf
            top_idx = np.argpartition(-scores, top_k, axis=1)[:, :top_k]
            top_scores = np.take_along_axis(scores, top_idx, axis=1)
            order = np.argsort(-top_scores, axis=1)
            top_idx = np.take_along_axis(top_idx, order, axis=1)
            top_scores = np.take_along_axis(top_scores, order, axis=1)

            for local_i in range(end - start):
                source_aid = anime_ids[start + local_i]
                for rank, (rec_idx, rec_score) in enumerate(zip(top_idx[local_i], top_scores[local_i])):
                    direct_rows.append((
                        source_aid,
                        anime_ids[int(rec_idx)],
                        float(rec_score),
                        rank,
                        model_version,
                    ))

    psycopg2.extras.execute_values(
        cur,
        "INSERT INTO ultragcn_item_recommendation (anime_id, recommended_anime_id, score, rank, model_version) VALUES %s",
        direct_rows,
        page_size=1000,
    )
    print(f"  ultragcn_item_recommendation: {len(direct_rows)} rows")

    conn.commit()
    cur.close()
    conn.close()
    print("UltraGCN-clean browse import complete.")


if __name__ == "__main__":
    main()
