"""Shared clustering/export helpers for recommender model artifacts."""

import csv
import os

import numpy as np
from sklearn.cluster import BisectingKMeans, KMeans
from sklearn.decomposition import PCA

from config import (
    BRIDGE_MAX_PER_SOURCE_CLUSTER,
    BRIDGE_TOP_K,
    CLUSTER_MAX_ITER,
    CLUSTER_PCA_DIM,
    CLUSTER_RANDOM_STATE,
    CLUSTER_TOP_K,
    CLUSTER_USE_BISECTING,
    NUM_CLUSTERS,
    OUTPUT_DIR,
)


def _l2_normalize(x: np.ndarray) -> np.ndarray:
    norms = np.linalg.norm(x, axis=1, keepdims=True)
    norms[norms == 0] = 1.0
    return x / norms


def _cluster_item_embeddings(item_emb: np.ndarray, num_clusters: int):
    """Project to a lower-dimensional spherical space before clustering.

    Raw recommender embeddings often contain popularity/noise directions that
    hurt browse-facing cluster quality. PCA + renormalization tends to produce
    more coherent thematic groups than clustering the full embedding directly.
    """
    pca_dim = min(CLUSTER_PCA_DIM, item_emb.shape[1], max(8, item_emb.shape[0] - 1))
    if pca_dim < item_emb.shape[1]:
        print(f"Projecting item embeddings with PCA: {item_emb.shape[1]} -> {pca_dim}")
        projector = PCA(n_components=pca_dim, random_state=CLUSTER_RANDOM_STATE)
        cluster_space = projector.fit_transform(item_emb)
    else:
        cluster_space = item_emb.copy()
    cluster_space = np.nan_to_num(cluster_space, copy=False)
    cluster_space = _l2_normalize(cluster_space.astype(np.float32, copy=False))

    if CLUSTER_USE_BISECTING:
        print(f"Clustering with BisectingKMeans into {num_clusters} clusters...")
        estimator = BisectingKMeans(
            n_clusters=num_clusters,
            random_state=CLUSTER_RANDOM_STATE,
            max_iter=CLUSTER_MAX_ITER,
            bisecting_strategy="largest_cluster",
        )
    else:
        print(f"Clustering with KMeans into {num_clusters} clusters...")
        estimator = KMeans(
            n_clusters=num_clusters,
            random_state=CLUSTER_RANDOM_STATE,
            n_init=10,
            max_iter=CLUSTER_MAX_ITER,
        )

    cluster_ids = estimator.fit_predict(cluster_space)
    unique_cluster_count = len(np.unique(cluster_ids))
    if unique_cluster_count < max(8, num_clusters // 2):
        print(
            f"Clusterer only used {unique_cluster_count}/{num_clusters} clusters; "
            "falling back to standard KMeans."
        )
        estimator = KMeans(
            n_clusters=num_clusters,
            random_state=CLUSTER_RANDOM_STATE,
            n_init=10,
            max_iter=CLUSTER_MAX_ITER,
        )
        cluster_ids = estimator.fit_predict(cluster_space)
    cluster_centers = _l2_normalize(estimator.cluster_centers_.astype(np.float32, copy=False))
    return cluster_space, cluster_ids, cluster_centers


def _load_index_maps():
    user_index = {}
    with open(os.path.join(OUTPUT_DIR, "user_index.csv")) as f:
        reader = csv.DictReader(f)
        for row in reader:
            user_index[int(row["train_idx"])] = int(row["anilist_user_id"])

    item_index = {}
    item_anime_map = {}
    with open(os.path.join(OUTPUT_DIR, "item_index.csv")) as f:
        reader = csv.DictReader(f)
        for row in reader:
            idx = int(row["train_idx"])
            item_index[idx] = int(row["anilist_media_id"])
            item_anime_map[idx] = int(row["anime_id"])

    return user_index, item_index, item_anime_map


def export_cluster_artifacts(
    user_emb: np.ndarray | None,
    item_emb: np.ndarray,
    *,
    user_output_name: str,
    item_output_name: str,
    cluster_output_name: str,
    num_clusters: int | None = None,
    cluster_mask: np.ndarray | None = None,
    cluster_emb: np.ndarray | None = None,
):
    """Normalize embeddings, cluster items, and export CSV artifacts.

    Args:
        cluster_mask: boolean array of length num_items. If provided, only
            items where mask is True are used for clustering. All items are
            still written to the item embeddings CSV (filtered items get
            cluster_id=-1).
        cluster_emb: optional alternate embeddings used only for clustering
            (e.g. CF + semantic features). If None, item_emb is used.
    """
    resolved_num_clusters = num_clusters if num_clusters is not None else NUM_CLUSTERS

    if user_emb is not None:
        user_emb = _l2_normalize(user_emb.astype(np.float32, copy=False))
    item_emb = _l2_normalize(item_emb.astype(np.float32, copy=False))

    print(f"Item embeddings: {item_emb.shape}")
    if user_emb is not None:
        print(f"User embeddings: {user_emb.shape}")

    # Use alternate embeddings for clustering if provided
    emb_for_cluster = cluster_emb if cluster_emb is not None else item_emb
    if cluster_emb is not None:
        emb_for_cluster = _l2_normalize(emb_for_cluster.astype(np.float32, copy=False))
        print(f"Using separate cluster embeddings: {emb_for_cluster.shape}")

    if cluster_mask is not None:
        cluster_item_indices = np.where(cluster_mask)[0]
        print(f"Clustering {cluster_item_indices.size}/{item_emb.shape[0]} items (filtered by popularity)")
        cluster_input = emb_for_cluster[cluster_item_indices]
    else:
        cluster_item_indices = np.arange(item_emb.shape[0])
        cluster_input = emb_for_cluster

    cluster_space, sub_cluster_ids, cluster_centers = _cluster_item_embeddings(cluster_input, resolved_num_clusters)

    # Map sub-indices back to full item indices
    cluster_ids = np.full(item_emb.shape[0], -1, dtype=np.int32)
    cluster_ids[cluster_item_indices] = sub_cluster_ids

    cluster_recommendations = []
    for c in range(resolved_num_clusters):
        mask = sub_cluster_ids == c
        sub_indices = np.where(mask)[0]
        if sub_indices.size == 0:
            continue
        centroid = cluster_centers[c]
        scores = cluster_space[sub_indices] @ centroid
        ranked = np.argsort(-scores)[:CLUSTER_TOP_K]

        for rank, local_idx in enumerate(ranked):
            item_idx = int(cluster_item_indices[sub_indices[local_idx]])
            cluster_recommendations.append({
                "cluster_id": c,
                "item_idx": item_idx,
                "score": float(scores[local_idx]),
                "rank": rank,
            })

    # Bridges: items from OTHER clusters most similar to this centroid. Without
    # a per-source cap, nearly all picks come from the single nearest neighbor
    # cluster (its items sit closest to the centroid by construction), which
    # makes shelves feel like they link to only one other shelf. Cap per source
    # cluster to force bridges to span many neighbors.
    bridge_recommendations = []
    per_source_cap = max(1, BRIDGE_MAX_PER_SOURCE_CLUSTER)
    for c in range(resolved_num_clusters):
        centroid = cluster_centers[c]
        other_mask = sub_cluster_ids != c
        sub_indices = np.where(other_mask)[0]
        if sub_indices.size == 0:
            continue
        scores = cluster_space[sub_indices] @ centroid
        order = np.argsort(-scores)

        counts_by_source = {}
        picked = []
        for local_idx in order:
            src = int(sub_cluster_ids[sub_indices[local_idx]])
            if counts_by_source.get(src, 0) >= per_source_cap:
                continue
            counts_by_source[src] = counts_by_source.get(src, 0) + 1
            picked.append(local_idx)
            if len(picked) >= BRIDGE_TOP_K:
                break

        for rank, local_idx in enumerate(picked):
            item_idx = int(cluster_item_indices[sub_indices[local_idx]])
            bridge_recommendations.append({
                "cluster_id": c,
                "item_idx": item_idx,
                "score": float(scores[local_idx]),
                "rank": rank,
            })

    user_index, _, item_anime_map = _load_index_maps()

    if user_emb is not None:
        with open(os.path.join(OUTPUT_DIR, user_output_name), "w", newline="") as f:
            w = csv.writer(f)
            header = ["anilist_user_id"] + [f"d{i}" for i in range(user_emb.shape[1])]
            w.writerow(header)
            for idx in range(user_emb.shape[0]):
                w.writerow([user_index[idx]] + user_emb[idx].tolist())

    with open(os.path.join(OUTPUT_DIR, item_output_name), "w", newline="") as f:
        w = csv.writer(f)
        header = ["anime_id", "cluster_id"] + [f"d{i}" for i in range(item_emb.shape[1])]
        w.writerow(header)
        for idx in range(item_emb.shape[0]):
            anime_id = item_anime_map[idx]
            w.writerow([anime_id, int(cluster_ids[idx])] + item_emb[idx].tolist())

    with open(os.path.join(OUTPUT_DIR, cluster_output_name), "w", newline="") as f:
        w = csv.writer(f)
        w.writerow(["cluster_id", "anime_id", "score", "rank", "is_bridge"])
        for rec in cluster_recommendations:
            anime_id = item_anime_map[rec["item_idx"]]
            w.writerow([rec["cluster_id"], anime_id, f"{rec['score']:.6f}", rec["rank"], "false"])
        for rec in bridge_recommendations:
            anime_id = item_anime_map[rec["item_idx"]]
            w.writerow([rec["cluster_id"], anime_id, f"{rec['score']:.6f}", rec["rank"], "true"])

    total_recs = len(cluster_recommendations) + len(bridge_recommendations)
    valid_ids = cluster_ids[cluster_ids >= 0]
    unique_cluster_count = len(np.unique(valid_ids))
    counts = np.bincount(valid_ids, minlength=resolved_num_clusters)
    print(f"Within-cluster recommendations: {len(cluster_recommendations)}")
    print(f"Bridge recommendations: {len(bridge_recommendations)}")
    print(
        f"Cluster size stats: used={unique_cluster_count}/{resolved_num_clusters}, "
        f"min={counts[counts > 0].min()}, median={int(np.median(counts[counts > 0]))}, max={counts.max()}"
    )
    print(f"\nExport complete -> {OUTPUT_DIR}/")
    if user_emb is not None:
        print(f"  {user_output_name}: {user_emb.shape[0]} rows")
    print(f"  {item_output_name}: {item_emb.shape[0]} rows")
    print(
        f"  {cluster_output_name}: {total_recs} rows "
        f"({len(cluster_recommendations)} within + {len(bridge_recommendations)} bridge)"
    )
