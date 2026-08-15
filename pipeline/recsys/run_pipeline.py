"""
Orchestrator: runs the full XSimGCL pipeline end-to-end.

Usage:
    python run_pipeline.py                  # full pipeline, CSVs only
    python run_pipeline.py --write-db       # full pipeline + write to Postgres
    python run_pipeline.py --skip-train     # skip training, just re-export/cluster
    python run_pipeline.py --device rocm    # use AMD GPU via ROCm
    python run_pipeline.py --device cuda    # use NVIDIA GPU
    python run_pipeline.py --device cpu     # force CPU
"""

import argparse
import csv
import gc
import os
import re
import subprocess
import sys

import numpy as np
import psycopg2.extras

from config import EMBEDDING_DIM, OUTPUT_DIR
from db import connect


def _safe_export_name(name):
    if not name:
        return ""
    safe = re.sub(r"[^A-Za-z0-9_.-]+", "_", name.strip()).strip("._-")
    if not safe:
        raise ValueError("--export-name must contain at least one letter or number")
    if safe in {"user", "item", "cluster", "cluster_recommendations"}:
        raise ValueError(f"--export-name {name!r} is too ambiguous")
    return safe


_NATIVE_GFX = ("gfx942", "gfx940", "gfx941", "gfx90a")


def _rocminfo_gfx():
    try:
        out = subprocess.run(
            ["rocminfo"], capture_output=True, text=True, timeout=5,
        ).stdout
    except (FileNotFoundError, subprocess.TimeoutExpired):
        return None
    for line in out.splitlines():
        line = line.strip()
        if line.startswith("Name:") and "gfx" in line:
            return line.split()[-1]
    return None


def _maybe_set_gfx_override():
    """Set HSA_OVERRIDE_GFX_VERSION=10.3.0 only for cards that need it.
    MI300X / MI250X (gfx942/gfx90a) are natively supported and the override
    causes segfaults there."""
    gfx = _rocminfo_gfx()
    if gfx and any(gfx.startswith(n) for n in _NATIVE_GFX):
        print(f"ROCm: detected {gfx} (native) — skipping HSA_OVERRIDE_GFX_VERSION")
        return
    os.environ["HSA_OVERRIDE_GFX_VERSION"] = "10.3.0"
    print(f"ROCm: set HSA_OVERRIDE_GFX_VERSION=10.3.0 (gfx={gfx})")


def _detect_device():
    """Auto-detect the best available device: cuda > rocm > cpu."""
    if _rocminfo_gfx():
        _maybe_set_gfx_override()
        return "rocm"
    return "auto"


def _setup_device(device_arg):
    """Configure environment for the requested device. Must be called before
    importing torch (i.e. before importing train or export_embeddings)."""
    if device_arg == "rocm":
        _maybe_set_gfx_override()
    elif device_arg == "auto":
        _detect_device()
    elif device_arg == "cpu":
        os.environ["CUDA_VISIBLE_DEVICES"] = ""
    # cuda: no setup needed


def write_to_db():
    """Load CSVs and bulk-insert into Postgres."""
    conn = connect()
    cur = conn.cursor()

    print("\nWriting to database...")

    # Get next model version
    cur.execute("SELECT COALESCE(MAX(model_version), 0) + 1 FROM cf_item_embedding")
    model_version = cur.fetchone()[0]
    print(f"  Model version: {model_version}")

    # Clear old data for clean insert
    cur.execute("DELETE FROM cf_cluster_recommendation")
    cur.execute("DELETE FROM cf_item_embedding")
    cur.execute("DELETE FROM cf_user_embedding")
    cur.execute("DELETE FROM cf_item_index")
    cur.execute("DELETE FROM cf_user_index")

    # Load and insert user index
    with open(os.path.join(OUTPUT_DIR, "user_index.csv")) as f:
        reader = csv.DictReader(f)
        rows = [(int(r["anilist_user_id"]), int(r["train_idx"])) for r in reader]
    psycopg2.extras.execute_values(
        cur,
        "INSERT INTO cf_user_index (anilist_user_id, train_idx) VALUES %s",
        rows,
    )
    print(f"  cf_user_index: {len(rows)} rows")

    # Load and insert item index
    with open(os.path.join(OUTPUT_DIR, "item_index.csv")) as f:
        reader = csv.DictReader(f)
        rows = [(int(r["anilist_media_id"]), int(r["anime_id"]), int(r["train_idx"])) for r in reader]
    psycopg2.extras.execute_values(
        cur,
        "INSERT INTO cf_item_index (anilist_media_id, anime_id, train_idx) VALUES %s",
        rows,
    )
    print(f"  cf_item_index: {len(rows)} rows")

    # Load and insert user embeddings
    with open(os.path.join(OUTPUT_DIR, "user_embeddings.csv")) as f:
        reader = csv.DictReader(f)
        rows = []
        for r in reader:
            uid = int(r["anilist_user_id"])
            emb = [float(r[f"d{i}"]) for i in range(EMBEDDING_DIM)]
            rows.append((uid, emb, model_version))
    psycopg2.extras.execute_values(
        cur,
        "INSERT INTO cf_user_embedding (anilist_user_id, embedding, model_version) VALUES %s",
        rows,
        template="(%s, %s::float4[], %s)",
    )
    print(f"  cf_user_embedding: {len(rows)} rows")

    # Load and insert item embeddings
    with open(os.path.join(OUTPUT_DIR, "item_embeddings.csv")) as f:
        reader = csv.DictReader(f)
        rows = []
        for r in reader:
            anime_id = int(r["anime_id"])
            cluster_id = int(r["cluster_id"])
            emb = [float(r[f"d{i}"]) for i in range(EMBEDDING_DIM)]
            rows.append((anime_id, emb, cluster_id, model_version))
    psycopg2.extras.execute_values(
        cur,
        "INSERT INTO cf_item_embedding (anime_id, embedding, cluster_id, model_version) VALUES %s",
        rows,
        template="(%s, %s::float4[], %s, %s)",
    )
    print(f"  cf_item_embedding: {len(rows)} rows")

    # Load and insert cluster recommendations (within-cluster + bridge)
    with open(os.path.join(OUTPUT_DIR, "cluster_recommendations.csv")) as f:
        reader = csv.DictReader(f)
        rows = []
        for r in reader:
            rows.append((
                int(r["cluster_id"]),
                int(r["anime_id"]),
                float(r["score"]),
                int(r["rank"]),
                r.get("is_bridge", "false") == "true",
                model_version,
            ))
    psycopg2.extras.execute_values(
        cur,
        "INSERT INTO cf_cluster_recommendation (cluster_id, anime_id, score, rank, is_bridge, model_version) VALUES %s",
        rows,
    )
    print(f"  cf_cluster_recommendation: {len(rows)} rows")

    conn.commit()

    # Enqueue cf_fold_in jobs for linked users whose provisional embeddings
    # were wiped and who aren't in the new training set.
    cur = conn.cursor()
    cur.execute("""
        INSERT INTO user_refresh_job (job_type, user_id, scope_key, generation, status, requested_at)
        SELECT 'cf_fold_in', ual.user_id, '', 1, 'pending', CURRENT_TIMESTAMP
        FROM user_anilist_link ual
        WHERE NOT EXISTS (
            SELECT 1 FROM cf_user_embedding ce
            WHERE ce.anilist_user_id = ual.anilist_user_id
        )
        ON CONFLICT (job_type, user_id, scope_key) DO UPDATE SET
            generation = user_refresh_job.generation + 1,
            status = 'pending',
            requested_at = CURRENT_TIMESTAMP,
            started_at = NULL,
            completed_at = NULL,
            error = NULL""")
    fold_in_count = cur.rowcount
    conn.commit()
    print(f"  Enqueued cf_fold_in for {fold_in_count} linked users missing embeddings.")

    cur.close()
    conn.close()
    print("Database write complete.")


def main():
    parser = argparse.ArgumentParser(description="XSimGCL training pipeline")
    parser.add_argument("--write-db", action="store_true", help="Write results to Postgres")
    parser.add_argument("--skip-train", action="store_true", help="Skip training, re-export only")
    parser.add_argument("--skip-export", action="store_true", help="Skip data export")
    parser.add_argument("--skip-export-embeddings", action="store_true",
                        help="Skip post-training embedding export/clustering")
    parser.add_argument("--device", choices=["auto", "cpu", "cuda", "rocm"], default="auto",
                        help="Device for training (default: auto-detect)")
    parser.add_argument("--patience", type=int, default=None,
                        help="Override early stopping patience (e.g. --patience 1 for quick test)")
    parser.add_argument("--profile", action="store_true",
                        help="Run a short PyTorch profiler window during training")
    parser.add_argument("--profile-wait", type=int, default=2,
                        help="Profiler wait steps before warmup (default: 2)")
    parser.add_argument("--profile-warmup", type=int, default=2,
                        help="Profiler warmup steps (default: 2)")
    parser.add_argument("--profile-active", type=int, default=8,
                        help="Profiler active steps to record (default: 8)")
    parser.add_argument("--resume", action="store_true",
                        help="Resume training from checkpoint.pt (model + optimizer + epoch)")
    parser.add_argument("--resume-best-ndcg", type=float, default=None,
                        help="Set best NDCG floor when resuming without checkpoint.pt (e.g. --resume-best-ndcg 0.1742)")
    parser.add_argument("--export-name", default=os.environ.get("CF_EXPORT_NAME", ""),
                        help="Prefix Phase 3 CSV artifacts, e.g. --export-name xsimgcl_e12_65 writes xsimgcl_e12_65_item_embeddings.csv")
    args = parser.parse_args()
    try:
        export_name = _safe_export_name(args.export_name)
    except ValueError as e:
        print(f"ERROR: {e}", file=sys.stderr)
        sys.exit(1)

    # Must happen before any torch import
    _setup_device(args.device)

    os.makedirs(OUTPUT_DIR, exist_ok=True)

    if not args.skip_export:
        print("=" * 60)
        print("Phase 1: Data Export")
        print("=" * 60)
        from export_data import export
        stats = export()
        del stats
        gc.collect()
        print()

    if not args.skip_train:
        print("=" * 60)
        print("Phase 2: Training")
        print("=" * 60)
        from train import train
        model = train(
            patience_override=args.patience,
            profile=args.profile,
            profile_wait=args.profile_wait,
            profile_warmup=args.profile_warmup,
            profile_active=args.profile_active,
            resume=args.resume,
            resume_best_ndcg=args.resume_best_ndcg,
        )
        del model
        gc.collect()
        print()

    # Verify that the saved model matches the current exported data.
    # When --skip-train is used after a fresh export that changed user/item
    # counts, load_state_dict would either crash on shape mismatch or silently
    # load embeddings keyed to different indices. Catch both cases here.
    import json
    import torch
    from scipy import sparse
    meta_path = os.path.join(OUTPUT_DIR, "model_meta.json")
    interactions_path = os.path.join(OUTPUT_DIR, "interactions.npz")

    if not args.skip_train:
        # Save metadata after training so --skip-train can verify later.
        interactions = sparse.load_npz(interactions_path)
        meta = {"num_users": interactions.shape[0], "num_items": interactions.shape[1]}
        with open(meta_path, "w") as f:
            json.dump(meta, f)

    if args.skip_train:
        interactions = sparse.load_npz(interactions_path)
        current = {"num_users": interactions.shape[0], "num_items": interactions.shape[1]}
        if os.path.exists(meta_path):
            with open(meta_path) as f:
                saved = json.load(f)
            if saved["num_users"] != current["num_users"] or saved["num_items"] != current["num_items"]:
                print(f"ERROR: exported data shape ({current['num_users']} users, {current['num_items']} items) "
                      f"does not match trained model ({saved['num_users']} users, {saved['num_items']} items). "
                      f"Re-run without --skip-train.", file=sys.stderr)
                sys.exit(1)
        else:
            print("WARNING: no model_meta.json found, cannot verify model/data shape match. "
                  "Proceeding anyway.", file=sys.stderr)

    if not args.skip_export_embeddings:
        print("=" * 60)
        print("Phase 3: Export Embeddings + Clustering")
        print("=" * 60)
        from export_embeddings import export_embeddings
        cluster_file = (
            f"{export_name}_cluster_recommendations.csv"
            if export_name else
            "cluster_recommendations.csv"
        )
        if export_name:
            print(f"Export artifact prefix: {export_name}")
        export_embeddings(num_clusters=int(os.environ.get("NUM_CLUSTERS", 65)), export_name=export_name or None)
        from enrich_clusters import enrich
        enrich(cluster_file)

        # Also produce a cleaned (popularity-filtered, re-clustered) copy
        print()
        print("-" * 60)
        print("Phase 3b: Clean Clusters (popularity-filtered)")
        print("-" * 60)
        from clean_clusters import clean_and_export
        clean_prefix = export_name or "clean"
        clean_and_export(name=clean_prefix, clusters=int(os.environ.get("NUM_CLUSTERS", 65)))

    if args.write_db:
        print()
        print("=" * 60)
        print("Phase 4: Write to Database")
        print("=" * 60)
        write_to_db()

    print("\nDone.")


if __name__ == "__main__":
    main()
