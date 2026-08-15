"""Sanity-check exported teacher embeddings.

Two quick diagnostics, nothing fancy:

  franchise_recall@k   For each anime with >=2 franchise siblings in the
                       corpus, compute recall@k that a random sibling is in
                       the top-k nearest neighbors. Averaged over anime.

  avg_neighbor_cos     Mean cosine of each item's top-k neighbors. Quick
                       sanity number; should land in ~[0.3, 0.9].

Reads the same corpus.jsonl used to train/export so franchise ids line up
with the embedding rows exactly (by index).

Usage:
  python -m pipeline.review_teacher.eval \\
      [--config ...] [--k 10] [--max-items 20000]
"""

from __future__ import annotations

import argparse
import json
import random
import sys
from pathlib import Path

from .config import load, resolve_output_dir
from .positives import load_corpus


def _load_embeddings(npz_path: Path):
    import numpy as np

    d = np.load(npz_path)
    return d["ids"], d["emb"]


def run(cfg, corpus_path: Path, npz_path: Path, k: int, max_items: int) -> dict:
    import numpy as np

    records = load_corpus(corpus_path)
    ids, emb = _load_embeddings(npz_path)
    if len(records) != len(ids):
        raise SystemExit(
            f"[eval] corpus ({len(records)}) and embeddings ({len(ids)}) disagree "
            f"— re-run export against the same corpus."
        )

    # emb is already L2-normed by export.py (when cfg.export.normalize=True).
    # Re-normalize defensively so eval is correct either way.
    norms = np.linalg.norm(emb, axis=1, keepdims=True).clip(min=1e-9)
    emb = (emb / norms).astype("float32")

    id_to_row = {int(aid): i for i, aid in enumerate(ids)}
    franchise_rows: dict[int, list[int]] = {}
    for i, r in enumerate(records):
        fid = r.get("franchise_id")
        if fid is None:
            continue
        franchise_rows.setdefault(int(fid), []).append(i)

    eligible = [
        i for fid, rows in franchise_rows.items() if len(rows) >= 2 for i in rows
    ]
    if max_items and len(eligible) > max_items:
        random.seed(0)
        eligible = random.sample(eligible, max_items)

    # Approximate neighbors via batched matmul (fine up to ~50k items).
    bs = 512
    total = len(eligible)
    hits = 0
    neighbor_cos_sum = 0.0
    neighbor_cos_n = 0

    for start in range(0, total, bs):
        idx = eligible[start : start + bs]
        q = emb[idx]                        # [b, D]
        sims = q @ emb.T                    # [b, N]
        # zero-out self
        for row_i, item_i in enumerate(idx):
            sims[row_i, item_i] = -1.0
        topk = np.argpartition(-sims, kth=k, axis=1)[:, :k]

        for row_i, item_i in enumerate(idx):
            fid = records[item_i]["franchise_id"]
            siblings = franchise_rows.get(int(fid), [])
            sibling_set = set(siblings) - {item_i}
            neigh = topk[row_i]
            if sibling_set & set(int(x) for x in neigh):
                hits += 1
            # average cos of the top-k neighbors
            neighbor_cos_sum += float(sims[row_i, neigh].mean())
            neighbor_cos_n += 1

    report = {
        "eligible_items": total,
        "k": k,
        f"franchise_recall_at_{k}": round(hits / max(1, total), 4),
        "avg_neighbor_cos": round(neighbor_cos_sum / max(1, neighbor_cos_n), 4),
        "n_items": int(emb.shape[0]),
        "dim": int(emb.shape[1]),
    }
    print(json.dumps(report, indent=2))
    return report


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--config", default=None)
    ap.add_argument("--k", type=int, default=10)
    ap.add_argument("--max-items", type=int, default=20000)
    ap.add_argument("--corpus", default=None)
    ap.add_argument("--embeddings", default=None)
    args = ap.parse_args(argv)

    cfg = load(args.config)
    out_dir = resolve_output_dir(cfg)
    corpus = Path(args.corpus) if args.corpus else out_dir / "corpus.jsonl"
    npz = (
        Path(args.embeddings)
        if args.embeddings
        else out_dir / (cfg.export.artifact_basename + ".npz")
    )
    run(cfg, corpus, npz, args.k, args.max_items)
    return 0


if __name__ == "__main__":
    sys.exit(main())
