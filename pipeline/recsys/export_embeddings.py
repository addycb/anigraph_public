"""Post-training: extract XSimGCL embeddings, cluster items, export CSVs."""

import csv
import gc
import os
import subprocess

import numpy as np
import torch
from scipy import sparse

from cluster_export import export_cluster_artifacts
from config import CL_LAYER, GRAPH_PROPAGATION, N_GCN_LAYERS, NUM_CLUSTERS, OUTPUT_DIR
from model import XSimGCL, build_adj_matrix, build_bipartite_matrices

CLUSTER_MIN_POPULARITY = 500


def _artifact_name(export_name: str | None, base_name: str) -> str:
    if not export_name:
        return base_name
    return f"{export_name}_{base_name}"


def export_embeddings(num_clusters=None, export_name=None):
    device = torch.device("cuda" if torch.cuda.is_available() else "cpu")
    resolved_num_clusters = num_clusters if num_clusters is not None else NUM_CLUSTERS

    # Try loading pre-computed embeddings saved during training (avoids
    # rebuilding the full adjacency matrix which spikes RAM by ~8-10 GB).
    emb_path = os.path.join(OUTPUT_DIR, "best_embeddings.pt")
    if os.path.exists(emb_path):
        print(f"Loading pre-computed embeddings from {emb_path}")
        saved = torch.load(emb_path, map_location="cpu", weights_only=True)
        user_emb = saved["user_emb"].numpy()
        item_emb = saved["item_emb"].numpy()
        del saved
    else:
        print("No pre-computed embeddings found, rebuilding from model checkpoint...")
        interactions = sparse.load_npz(os.path.join(OUTPUT_DIR, "interactions.npz"))
        num_users, num_items = interactions.shape

        print(f"Building propagation graph for embedding export ({GRAPH_PROPAGATION})...")
        if GRAPH_PROPAGATION == "square":
            graph = build_adj_matrix(interactions, device=device)
        elif GRAPH_PROPAGATION == "bipartite":
            graph = build_bipartite_matrices(interactions, device=device)
        else:
            raise ValueError("GRAPH_PROPAGATION must be 'square' or 'bipartite'")
        del interactions
        gc.collect()

        checkpoint = torch.load(
            os.path.join(OUTPUT_DIR, "best_model.pt"),
            map_location=device,
            weights_only=True,
        )
        embedding_dim = checkpoint["user_embeds"].shape[1]

        model = XSimGCL(
            num_users,
            num_items,
            embedding_dim,
            n_layers=N_GCN_LAYERS,
            cl_layer=CL_LAYER,
        ).to(device)
        model.load_state_dict(checkpoint)
        model.eval()

        with torch.no_grad():
            user_emb, item_emb = model(graph, perturb_eps=0.0)

        user_emb = user_emb.cpu().numpy()
        item_emb = item_emb.cpu().numpy()
        del model, graph, checkpoint
        if torch.cuda.is_available():
            torch.cuda.empty_cache()
        gc.collect()

    # Build popularity mask: exclude ultra-obscure items from clustering
    # so they don't form junk clusters, but still export their embeddings.
    item_index_path = os.path.join(OUTPUT_DIR, "item_index.csv")
    anime_ids = []
    with open(item_index_path) as f:
        for row in csv.DictReader(f):
            anime_ids.append(row["anime_id"])

    result = subprocess.run(
        ["docker", "exec", "-i", "anigraph-postgres",
         "psql", "-U", "anigraph", "-t", "-A", "-c",
         "SELECT id, popularity FROM anime"],
        capture_output=True, text=True,
    )
    pop_map = {}
    for line in result.stdout.strip().split("\n"):
        if "|" in line:
            aid, p = line.split("|")
            pop_map[aid] = int(p) if p else 0

    cluster_mask = np.array(
        [pop_map.get(aid, 0) >= CLUSTER_MIN_POPULARITY for aid in anime_ids],
        dtype=bool,
    )
    selected = int(cluster_mask.sum())
    if selected == 0:
        print(
            "Cluster popularity filter matched 0 items; "
            "falling back to clustering all items."
        )
        cluster_mask = None
        selected = len(anime_ids)
    print(f"Cluster popularity filter: {selected}/{len(anime_ids)} items with popularity >= {CLUSTER_MIN_POPULARITY}")

    export_cluster_artifacts(
        user_emb,
        item_emb,
        user_output_name=_artifact_name(export_name, "user_embeddings.csv"),
        item_output_name=_artifact_name(export_name, "item_embeddings.csv"),
        cluster_output_name=_artifact_name(export_name, "cluster_recommendations.csv"),
        num_clusters=resolved_num_clusters,
        cluster_mask=cluster_mask,
    )


if __name__ == "__main__":
    export_embeddings()
