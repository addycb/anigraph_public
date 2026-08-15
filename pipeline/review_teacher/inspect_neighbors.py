"""Inspect nearest-neighbor anime for exported review-teacher embeddings.

Usage:
  python -m pipeline.review_teacher.inspect_neighbors
  python -m pipeline.review_teacher.inspect_neighbors --ids 165 30 16774 8795 237
  python -m pipeline.review_teacher.inspect_neighbors --top-k 15 --show-text
"""

from __future__ import annotations

import argparse
import json
import os
import subprocess
from pathlib import Path

from .config import load, resolve_output_dir


DEFAULT_IDS = [165, 30, 16774, 8795, 237]


def _load_corpus_map(corpus_path: Path) -> dict[int, dict]:
    rows: dict[int, dict] = {}
    with corpus_path.open() as f:
        for line in f:
            row = json.loads(line)
            rows[int(row["anime_id"])] = row
    return rows


def _resolve_anilist_ids(anilist_ids: list[int]) -> tuple[list[int], dict[int, int]]:
    """Map AniList IDs to internal anime.id values."""
    if not anilist_ids:
        return [], {}
    mapping = _resolve_anilist_ids_via_docker(anilist_ids)
    resolved = [mapping[aid] for aid in anilist_ids if aid in mapping]
    return resolved, mapping


def _resolve_anilist_ids_via_docker(anilist_ids: list[int]) -> dict[int, int]:
    """Fallback mapping via docker exec into the local Postgres container."""
    container = os.getenv("ANIGRAPH_POSTGRES_CONTAINER", "anigraph-postgres")
    dbname = os.getenv("POSTGRES_DB", "anigraph")
    user = os.getenv("POSTGRES_USER", "anigraph")
    ids_sql = ",".join(str(int(x)) for x in anilist_ids)
    sql = (
        "COPY (SELECT anilist_id, id FROM anime "
        f"WHERE anilist_id = ANY(ARRAY[{ids_sql}]) ORDER BY anilist_id) "
        "TO STDOUT WITH CSV"
    )
    shell_cmd = (
        f"docker exec -i {container} "
        f"psql -U {user} -d {dbname} -At -F ',' -c "
        f"\"{sql}\""
    )
    out = subprocess.run(
        ["bash", "-lc", shell_cmd],
        capture_output=True,
        text=True,
        check=True,
    )
    mapping: dict[int, int] = {}
    for line in out.stdout.splitlines():
        if not line.strip():
            continue
        anilist_id, anime_id = line.split(",", 1)
        mapping[int(anilist_id)] = int(anime_id)
    return mapping


def run(
    ids: list[int],
    top_k: int,
    show_text: bool,
    corpus_path: Path,
    emb_path: Path,
    id_type: str,
) -> int:
    import numpy as np

    corpus = _load_corpus_map(corpus_path)
    blob = np.load(emb_path)
    emb_ids = blob["ids"].astype("int64")
    emb = blob["emb"].astype("float32")

    # Export path already writes normalized embeddings, but normalize again to
    # keep this robust if we inspect other artifacts later.
    norms = np.linalg.norm(emb, axis=1, keepdims=True)
    emb = emb / np.clip(norms, 1e-12, None)

    display_for: dict[int, str] = {}
    lookup_ids = ids
    if id_type == "anilist":
        resolved, mapping = _resolve_anilist_ids(ids)
        display_for = {anime_id: f"{anime_id} (AniList {anilist_id})" for anilist_id, anime_id in mapping.items()}
        lookup_ids = resolved
        unresolved = [aid for aid in ids if aid not in mapping]
        if unresolved:
            print(f"[inspect] could not map AniList ID(s) to anime.id: {unresolved}")

    row_for = {int(aid): i for i, aid in enumerate(emb_ids.tolist())}
    missing = [aid for aid in lookup_ids if aid not in row_for]
    if missing:
        print(f"[inspect] missing anime_id(s) in embeddings: {missing}")

    found = 0
    for anime_id in lookup_ids:
        row_idx = row_for.get(anime_id)
        if row_idx is None:
            continue
        found += 1
        anchor = corpus.get(anime_id, {"title": "<unknown>", "text": ""})
        sims = emb @ emb[row_idx]
        sims[row_idx] = -1.0
        top = np.argpartition(-sims, range(min(top_k, sims.shape[0] - 1)))[:top_k]
        top = top[np.argsort(-sims[top])]

        print("=" * 100)
        label = display_for.get(anime_id, str(anime_id))
        print(f"{anchor.get('title', '<unknown>')}  [anime_id={label}]")
        if show_text:
            text = " ".join(str(anchor.get("text", "")).split())
            print(f"text: {text[:500]}{'...' if len(text) > 500 else ''}")
        print("neighbors:")
        for rank, nbr_idx in enumerate(top, start=1):
            nbr_id = int(emb_ids[nbr_idx])
            nbr = corpus.get(nbr_id, {"title": "<unknown>"})
            print(
                f"{rank:>2}. anime_id={nbr_id:<6} sim={float(sims[nbr_idx]):.4f}  "
                f"{nbr.get('title', '<unknown>')}"
            )
            if show_text:
                text = " ".join(str(nbr.get("text", "")).split())
                print(f"    text: {text[:250]}{'...' if len(text) > 250 else ''}")

    if found == 0:
        print("[inspect] none of the requested anime IDs were found in the exported embeddings.")
        return 1
    return 0


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--ids", nargs="+", type=int, default=DEFAULT_IDS)
    ap.add_argument(
        "--id-type",
        choices=("anilist", "anime"),
        default="anilist",
        help="Interpret --ids as AniList IDs (default) or internal anime.id values.",
    )
    ap.add_argument("--top-k", type=int, default=10)
    ap.add_argument("--show-text", action="store_true")
    ap.add_argument("--corpus", default=None)
    ap.add_argument("--embeddings", default=None)
    args = ap.parse_args(argv)

    cfg = load()
    out_root = resolve_output_dir(cfg)
    corpus_path = Path(args.corpus) if args.corpus else out_root / "corpus.jsonl"
    emb_path = Path(args.embeddings) if args.embeddings else out_root / "anime_embeddings.npz"
    return run(args.ids, args.top_k, args.show_text, corpus_path, emb_path, args.id_type)


if __name__ == "__main__":
    raise SystemExit(main())
