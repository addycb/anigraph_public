"""Fair apples-to-apples comparison of item embeddings across CF models.

Compares BPR-MF, UltraGCN, EASE, and Omega-SVD on:
  1. NDCG@20 / Recall@20 via item-item user-history fold-in (universal, fair)
  2. Cluster coherence: sample clusters + genre entropy

Scoring strategy (identical across models for fairness):
    For each validation user with training history H and held-out items V:
        user_vec = mean(item_emb[j] for j in H)   # fold-in
        scores   = user_vec @ item_emb.T
        mask out H (already-seen items)
        rank items, compute NDCG@20 and Recall@20 against V

This is the standard fold-in evaluation for item embeddings. It slightly
disadvantages models with learned user towers (BPR-MF, UltraGCN), but it's
the only apples-to-apples comparison since EASE/Omega-SVD have no user
embeddings.

Usage:
    python compare_models.py                     # evaluate all available models
    python compare_models.py --models bpr ease   # subset
    python compare_models.py --no-ndcg           # skip NDCG, just cluster inspection
    python compare_models.py --sample-users 20000
"""

import argparse
import math
import os
import time
from collections import Counter
from typing import Optional

import numpy as np
import pandas as pd
from scipy import sparse

from config import OUTPUT_DIR, VALIDATION_RATIO
from eval_utils import time_split_validation


# Registry: model -> (item embedding CSV, enriched clusters CSV)
# Enriched cluster CSVs are optional (None = skip cluster inspection for that model).
MODEL_REGISTRY = {
    "bpr": {
        "name": "BPR-MF",
        "item_emb": "bpr_mf_item_embeddings.csv",
        "clusters": "bpr_mf_clusters_enriched.csv",
    },
    "ultragcn": {
        "name": "UltraGCN",
        "item_emb": "item_embeddings.csv",
        "clusters": "cluster_recommendations_enriched.csv",
    },
    "ease": {
        "name": "EASE^R",
        "item_emb": "ease_item_embeddings.csv",
        "clusters": "ease_cluster_recommendations_enriched.csv",
    },
    "omega": {
        "name": "Omega-SVD",
        "item_emb": "omega_svd_item_embeddings.csv",
        "clusters": "omega_svd_clusters_enriched.csv",
    },
    "omega_clean": {
        "name": "Omega-SVD (clean)",
        "item_emb": "omega_svd_clean_item_embeddings.csv",
        "clusters": "omega_svd_clean_clusters_enriched.csv",
    },
}


def load_item_embeddings(path: str) -> tuple[np.ndarray, np.ndarray]:
    """Load an item embeddings CSV and return (anime_ids, emb_matrix).

    Expects columns: anime_id, [cluster_id,] d0, d1, ...
    """
    df = pd.read_csv(path)
    anime_ids = df["anime_id"].to_numpy(dtype=np.int64)
    drop_cols = ["anime_id"]
    if "cluster_id" in df.columns:
        drop_cols.append("cluster_id")
    emb = df.drop(columns=drop_cols).to_numpy(dtype=np.float32)
    return anime_ids, emb


def align_embeddings_to_index(
    anime_ids: np.ndarray,
    emb: np.ndarray,
    item_index_path: str,
) -> np.ndarray:
    """Reorder item embeddings into the internal item-id space used by interactions.npz.

    Returns a (num_items, dim) array with zeros for any missing items.
    """
    item_index = pd.read_csv(item_index_path)
    # item_index columns: anilist_media_id, anime_id, train_idx
    # `anime_id` matches the embeddings CSV; `train_idx` is the internal id
    # used as the column index in interactions.npz.
    internal_col = "train_idx" if "train_idx" in item_index.columns else "internal_id"
    id_to_internal = dict(
        zip(
            item_index["anime_id"].to_numpy(dtype=np.int64),
            item_index[internal_col].to_numpy(dtype=np.int64),
        )
    )

    num_items = len(item_index)
    dim = emb.shape[1]
    aligned = np.zeros((num_items, dim), dtype=np.float32)

    found = 0
    for row_idx, aid in enumerate(anime_ids):
        internal = id_to_internal.get(int(aid))
        if internal is not None and 0 <= internal < num_items:
            aligned[internal] = emb[row_idx]
            found += 1

    coverage = found / num_items
    print(f"    aligned {found}/{num_items} items ({coverage:.1%} coverage)")
    return aligned


def evaluate_item_embeddings(
    item_emb: np.ndarray,
    train_csr: sparse.csr_matrix,
    val_dict: dict,
    k: int,
    sample_users: int,
    device: str,
) -> dict:
    """NDCG@k and Recall@k via item-item fold-in scoring.

    user_vec = mean(item_emb[j] for j in train_items[u])
    scores = user_vec @ item_emb.T
    """
    import torch

    dev = torch.device(device)
    emb_t = torch.from_numpy(item_emb).to(dev)

    # L2-normalize so scores are cosine similarity (stable across scales)
    norms = emb_t.norm(dim=1, keepdim=True).clamp_min(1e-12)
    emb_t = emb_t / norms

    num_items = emb_t.shape[0]

    all_val_users = [u for u, items in val_dict.items() if items]
    rng = np.random.RandomState(42)
    if len(all_val_users) > sample_users:
        val_users = list(rng.choice(all_val_users, sample_users, replace=False))
    else:
        val_users = all_val_users

    # Precompute held-out sets as sorted arrays
    val_item_lists = [np.fromiter(val_dict[u], dtype=np.int64) for u in val_users]

    indptr = train_csr.indptr
    indices = train_csr.indices

    discounts = 1.0 / np.log2(np.arange(2, k + 2))
    discounts_t = torch.from_numpy(discounts.astype(np.float32)).to(dev)

    ndcgs = []
    recalls = []

    batch_sz = 256
    t0 = time.time()
    skipped = 0

    for batch_start in range(0, len(val_users), batch_sz):
        batch_end = min(batch_start + batch_sz, len(val_users))
        batch_users = val_users[batch_start:batch_end]
        bs = len(batch_users)

        # Build user fold-in vectors
        user_vecs = torch.zeros(bs, emb_t.shape[1], device=dev)
        seen_rows = []
        seen_cols = []
        for i, u in enumerate(batch_users):
            train_items = indices[indptr[u]:indptr[u + 1]]
            if len(train_items) == 0:
                skipped += 1
                continue
            train_items_t = torch.from_numpy(train_items.astype(np.int64)).to(dev)
            user_vecs[i] = emb_t[train_items_t].mean(dim=0)
            seen_rows.append(np.full(len(train_items), i, dtype=np.int64))
            seen_cols.append(train_items.astype(np.int64))

        scores = user_vecs @ emb_t.T  # (bs, num_items)

        # Mask out seen items
        if seen_rows:
            seen_rows_np = np.concatenate(seen_rows)
            seen_cols_np = np.concatenate(seen_cols)
            scores[
                torch.from_numpy(seen_rows_np).to(dev),
                torch.from_numpy(seen_cols_np).to(dev),
            ] = -1e9

        _, topk_indices = torch.topk(scores, k, dim=1)
        topk_np = topk_indices.cpu().numpy()

        for i in range(bs):
            val_items = val_item_lists[batch_start + i]
            if len(val_items) == 0:
                continue
            val_set = set(val_items.tolist())
            hits = np.array([1.0 if int(it) in val_set else 0.0 for it in topk_np[i]])
            dcg = (hits * discounts).sum()
            ideal = discounts[: min(len(val_set), k)].sum()
            ndcg = dcg / ideal if ideal > 0 else 0.0
            recall = hits.sum() / min(len(val_set), k)
            ndcgs.append(ndcg)
            recalls.append(recall)

    elapsed = time.time() - t0
    return {
        "ndcg@20": float(np.mean(ndcgs)) if ndcgs else 0.0,
        "recall@20": float(np.mean(recalls)) if recalls else 0.0,
        "users_evaluated": len(ndcgs),
        "users_skipped": skipped,
        "seconds": elapsed,
    }


def inspect_clusters(clusters_csv_path: str, num_clusters_to_show: int = 3) -> dict:
    """Print sample clusters and compute genre coherence (entropy)."""
    if not os.path.exists(clusters_csv_path):
        print(f"    clusters file not found: {clusters_csv_path}")
        return {}

    df = pd.read_csv(clusters_csv_path)
    if df.empty:
        return {}

    # Only look at top-ranked (non-bridge) items per cluster
    if "is_bridge" in df.columns:
        df_primary = df[df["is_bridge"].astype(str).str.lower() == "false"].copy()
    else:
        df_primary = df.copy()

    # Entropy of genre distribution per cluster: lower = more coherent
    def genre_entropy(genre_series):
        all_genres = []
        for g in genre_series.dropna():
            all_genres.extend([x.strip() for x in str(g).split(",") if x.strip()])
        if not all_genres:
            return 0.0
        counts = Counter(all_genres)
        total = sum(counts.values())
        probs = [c / total for c in counts.values()]
        return -sum(p * math.log2(p) for p in probs if p > 0)

    entropies = df_primary.groupby("cluster_id")["genres"].apply(genre_entropy)
    mean_entropy = float(entropies.mean()) if len(entropies) else 0.0
    median_entropy = float(entropies.median()) if len(entropies) else 0.0

    # Print a few sample clusters
    print(f"    Mean genre entropy: {mean_entropy:.3f}  (lower = more coherent)")
    print(f"    Median genre entropy: {median_entropy:.3f}")
    print(f"    Num clusters: {df_primary['cluster_id'].nunique()}")

    # Show the 3 most coherent and 3 least coherent clusters
    sorted_clusters = entropies.sort_values()
    sample_ids = list(sorted_clusters.head(num_clusters_to_show).index) + list(
        sorted_clusters.tail(num_clusters_to_show).index
    )

    title_col = "title_english" if "title_english" in df_primary.columns else "title_romaji"
    for cid in sample_ids:
        rows = df_primary[df_primary["cluster_id"] == cid].head(6)
        ent = entropies.loc[cid]
        print(f"\n    Cluster {cid}  (entropy={ent:.3f})")
        for _, row in rows.iterrows():
            title = row.get(title_col) or row.get("title_romaji") or "?"
            genres = str(row.get("genres") or "")[:60]
            print(f"      - {str(title)[:45]:<45}  [{genres}]")

    return {
        "mean_genre_entropy": mean_entropy,
        "median_genre_entropy": median_entropy,
        "num_clusters": int(df_primary["cluster_id"].nunique()),
    }


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument(
        "--models",
        nargs="+",
        choices=list(MODEL_REGISTRY.keys()),
        default=None,
        help="Subset of models to evaluate (default: all available)",
    )
    parser.add_argument("--sample-users", type=int, default=20000,
                        help="Number of validation users to score (default: 20k)")
    parser.add_argument("--val-ratio", type=float, default=VALIDATION_RATIO)
    parser.add_argument("--k", type=int, default=20)
    parser.add_argument("--no-ndcg", action="store_true",
                        help="Skip NDCG, only inspect clusters")
    parser.add_argument("--no-clusters", action="store_true",
                        help="Skip cluster inspection, only compute NDCG")
    parser.add_argument("--device", default="auto",
                        choices=["auto", "cpu", "cuda", "rocm"])
    args = parser.parse_args()

    # Device setup (must happen before torch import)
    if args.device == "rocm":
        os.environ["HSA_OVERRIDE_GFX_VERSION"] = "10.3.0"
    elif args.device == "auto":
        try:
            import subprocess
            out = subprocess.run(["rocminfo"], capture_output=True, text=True, timeout=5)
            if "gfx" in out.stdout:
                os.environ.setdefault("HSA_OVERRIDE_GFX_VERSION", "10.3.0")
        except (FileNotFoundError, subprocess.TimeoutExpired):
            pass

    import torch
    device_str = "cuda" if torch.cuda.is_available() else "cpu"
    print(f"Device: {device_str}")

    # Select models that actually have artifacts on disk
    model_keys = args.models or list(MODEL_REGISTRY.keys())
    available = []
    for key in model_keys:
        spec = MODEL_REGISTRY[key]
        emb_path = os.path.join(OUTPUT_DIR, spec["item_emb"])
        if not os.path.exists(emb_path):
            print(f"  SKIP {spec['name']}: item embeddings not found ({spec['item_emb']})")
            continue
        available.append(key)

    if not available:
        print("No models have artifacts on disk. Nothing to compare.")
        return

    # Load interactions + split once (shared across all models)
    interactions = sparse.load_npz(os.path.join(OUTPUT_DIR, "interactions.npz"))
    num_users, num_items = interactions.shape
    print(f"Users: {num_users}, Items: {num_items}, Interactions: {interactions.nnz}")

    val_dict = None
    train_csr = None
    if not args.no_ndcg:
        train_coo, val_dict = time_split_validation(interactions.tocoo(), args.val_ratio)
        train_csr = train_coo.tocsr()
        print(f"Val users: {len(val_dict)}, evaluating on {min(len(val_dict), args.sample_users)}")

    item_index_path = os.path.join(OUTPUT_DIR, "item_index.csv")

    results = []
    for key in available:
        spec = MODEL_REGISTRY[key]
        print(f"\n{'=' * 70}")
        print(f"{spec['name']}")
        print("=" * 70)

        row = {"model": spec["name"]}

        if not args.no_ndcg:
            emb_path = os.path.join(OUTPUT_DIR, spec["item_emb"])
            print(f"  Loading {spec['item_emb']}...")
            try:
                anime_ids, emb = load_item_embeddings(emb_path)
                print(f"    {len(anime_ids)} items × {emb.shape[1]} dims")
                aligned = align_embeddings_to_index(anime_ids, emb, item_index_path)
                metrics = evaluate_item_embeddings(
                    aligned, train_csr, val_dict, args.k, args.sample_users, device_str,
                )
                print(f"  NDCG@{args.k}={metrics['ndcg@20']:.4f}  "
                      f"Recall@{args.k}={metrics['recall@20']:.4f}  "
                      f"({metrics['users_evaluated']} users, {metrics['seconds']:.1f}s)")
                row.update(metrics)
            except Exception as exc:
                print(f"  FAILED: {exc}")
                row["error"] = str(exc)

        if not args.no_clusters and spec.get("clusters"):
            cluster_path = os.path.join(OUTPUT_DIR, spec["clusters"])
            print(f"\n  Cluster inspection ({spec['clusters']}):")
            cluster_stats = inspect_clusters(cluster_path, num_clusters_to_show=2)
            row.update(cluster_stats)

        results.append(row)

    # Final summary table
    print(f"\n{'=' * 70}")
    print("SUMMARY")
    print("=" * 70)
    df = pd.DataFrame(results)
    cols_priority = [
        "model",
        "ndcg@20",
        "recall@20",
        "users_evaluated",
        "mean_genre_entropy",
        "median_genre_entropy",
        "num_clusters",
    ]
    cols = [c for c in cols_priority if c in df.columns]
    if cols:
        print(df[cols].to_string(index=False, float_format=lambda x: f"{x:.4f}"))

    out_path = os.path.join(OUTPUT_DIR, "model_comparison.csv")
    df.to_csv(out_path, index=False)
    print(f"\nSaved comparison to {out_path}")


if __name__ == "__main__":
    main()
