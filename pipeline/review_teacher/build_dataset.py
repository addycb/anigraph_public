"""Build the teacher-training corpus.

One record per anime with the fields the trainer expects:

  {
    "anime_id":   int,
    "franchise_id": int | null,
    "title":      str,
    "text":       str,     # metadata header + review aggregate
    "n_reviews":  int,
    "review_chars": int
  }

Written to two files under cfg.data.output_dir:

  corpus.jsonl           one record per line
  corpus_manifest.json   row counts, text length stats, config snapshot

Safe to run repeatedly; overwrites the two files.

Usage:
  python -m pipeline.review_teacher.build_dataset \\
      [--config pipeline/review_teacher/configs/default.yaml] \\
      [--limit 500]
"""

from __future__ import annotations

import argparse
import json
import re
import sys
import time
from collections import defaultdict
from dataclasses import asdict
from pathlib import Path

import psycopg2

from .config import Config, load, resolve_output_dir
from .db import connect


# ---------------------------------------------------------------------------
# Text assembly
# ---------------------------------------------------------------------------


_WS = re.compile(r"\s+")
_HTML = re.compile(r"<[^>]+>")


def _clean(text: str) -> str:
    if not text:
        return ""
    text = _HTML.sub(" ", text)
    text = text.replace("\r", " ").replace("\t", " ")
    text = _WS.sub(" ", text).strip()
    return text


def _metadata_header(meta: dict, cfg: Config) -> str:
    parts: list[str] = []
    title = meta.get("title_english") or meta.get("title_romaji") or ""
    if title:
        parts.append(f"Title: {title}.")
    fmt = meta.get("format")
    year = meta.get("season_year")
    if fmt or year:
        parts.append(f"Format: {fmt or 'unknown'} ({year or 'n/a'}).")
    if meta.get("episodes"):
        parts.append(f"Episodes: {meta['episodes']}.")
    if cfg.data.include_genres and meta.get("genres"):
        parts.append(f"Genres: {', '.join(meta['genres'])}.")
    if cfg.data.include_tags_top_k and meta.get("tags"):
        top = meta["tags"][: cfg.data.include_tags_top_k]
        parts.append(f"Tags: {', '.join(top)}.")
    if cfg.data.include_studios and meta.get("studios"):
        parts.append(f"Studios: {', '.join(meta['studios'])}.")
    if meta.get("average_score") is not None:
        parts.append(f"Average score: {meta['average_score']}/100.")
    return " ".join(parts)


def _assemble_reviews(reviews: list[str], cfg: Config) -> tuple[str, int]:
    kept: list[str] = []
    total = 0
    for r in reviews[: cfg.data.max_reviews_per_anime]:
        r = _clean(r)
        if not r:
            continue
        if len(r) > cfg.data.max_chars_per_review:
            r = r[: cfg.data.max_chars_per_review].rsplit(" ", 1)[0] + "…"
        if total + len(r) > cfg.data.max_total_review_chars:
            remaining = cfg.data.max_total_review_chars - total
            if remaining > 200:
                kept.append(r[:remaining].rsplit(" ", 1)[0] + "…")
                total += remaining
            break
        kept.append(r)
        total += len(r)
    return " • ".join(kept), total


# ---------------------------------------------------------------------------
# Postgres loaders
# ---------------------------------------------------------------------------


def _fetch_anime_meta(conn) -> dict[int, dict]:
    """Pull one row per anime with the fields we need for the text header."""
    cur = conn.cursor()
    cur.execute(
        """
        SELECT a.id,
               a.title_romaji,
               a.title_english,
               a.format,
               a.season_year,
               a.episodes,
               a.average_score,
               a.popularity,
               a.franchise_id
        FROM anime a
        """
    )
    meta: dict[int, dict] = {}
    for row in cur.fetchall():
        (aid, romaji, english, fmt, year, eps, avg, pop, franchise) = row
        meta[int(aid)] = {
            "anime_id": int(aid),
            "title_romaji": romaji,
            "title_english": english,
            "format": fmt,
            "season_year": year,
            "episodes": eps,
            "average_score": avg,
            "popularity": pop,
            "franchise_id": int(franchise) if franchise is not None else None,
            "genres": [],
            "tags": [],
            "studios": [],
        }
    cur.close()
    return meta


def _attach_genres(conn, meta: dict[int, dict]) -> None:
    cur = conn.cursor()
    cur.execute(
        """
        SELECT g.anime_id, ge.name
        FROM anime_genre g
        JOIN genre ge ON ge.id = g.genre_id
        """
    )
    for aid, name in cur:
        m = meta.get(int(aid))
        if m is not None and name:
            m["genres"].append(name)
    cur.close()


def _attach_tags(conn, meta: dict[int, dict]) -> None:
    """Attach tags ordered by rank desc (best first). Falls back silently
    if the tag name table isn't shaped as expected in this env.
    """
    cur = conn.cursor()
    try:
        cur.execute(
            """
            SELECT at.anime_id, t.name, at.rank
            FROM anime_tag at
            JOIN tag t ON t.id = at.tag_id
            WHERE at.rank IS NOT NULL
            ORDER BY at.anime_id, at.rank DESC
            """
        )
    except psycopg2.Error:
        conn.rollback()
        cur.close()
        return
    for aid, name, _rank in cur:
        m = meta.get(int(aid))
        if m is not None and name:
            m["tags"].append(name)
    cur.close()


def _attach_studios(conn, meta: dict[int, dict]) -> None:
    cur = conn.cursor()
    try:
        cur.execute(
            """
            SELECT ast.anime_id, s.name
            FROM anime_studio ast
            JOIN studio s ON s.id = ast.studio_id
            """
        )
    except Exception:
        conn.rollback()
        cur.close()
        return
    for aid, name in cur:
        m = meta.get(int(aid))
        if m is not None and name:
            m["studios"].append(name)
    cur.close()


def _fetch_reviews(conn, anime_ids: set[int]) -> dict[int, list[str]]:
    cur = conn.cursor(name="review_cur")
    cur.itersize = 10000
    cur.execute(
        """
        SELECT anime_id, review_text
        FROM anime_review
        WHERE review_text IS NOT NULL AND length(review_text) > 50
        ORDER BY anime_id
        """
    )
    out: dict[int, list[str]] = defaultdict(list)
    for aid, text in cur:
        aid = int(aid)
        if aid in anime_ids:
            out[aid].append(text)
    cur.close()
    return out


# ---------------------------------------------------------------------------
# Main
# ---------------------------------------------------------------------------


def run(cfg: Config, limit: int | None = None) -> Path:
    out_dir = resolve_output_dir(cfg)
    t0 = time.time()

    print("[build_dataset] connecting to postgres…", flush=True)
    conn = connect()
    try:
        meta = _fetch_anime_meta(conn)
        print(f"[build_dataset] loaded {len(meta):,} anime rows", flush=True)
        _attach_genres(conn, meta)
        _attach_tags(conn, meta)
        _attach_studios(conn, meta)
        reviews = _fetch_reviews(conn, set(meta.keys()))
        print(
            f"[build_dataset] loaded reviews for {len(reviews):,} anime",
            flush=True,
        )
    finally:
        conn.close()

    corpus_path = out_dir / "corpus.jsonl"
    manifest_path = out_dir / "corpus_manifest.json"

    kept = 0
    dropped_no_reviews = 0
    total_chars = 0
    n_with_franchise = 0
    lengths: list[int] = []

    with open(corpus_path, "w") as f:
        aids = sorted(meta.keys())
        if limit:
            aids = aids[:limit]
        for aid in aids:
            m = meta[aid]
            rs = reviews.get(aid, [])
            if len(rs) < cfg.data.min_reviews_per_anime and cfg.data.min_reviews_per_anime > 0:
                dropped_no_reviews += 1
                continue
            review_text, rchars = _assemble_reviews(rs, cfg)
            header = _metadata_header(m, cfg) if cfg.data.include_metadata_header else ""
            text = (header + " " + review_text).strip()
            if not text:
                dropped_no_reviews += 1
                continue
            rec = {
                "anime_id": aid,
                "franchise_id": m["franchise_id"],
                "title": m.get("title_english") or m.get("title_romaji") or "",
                "text": text,
                "n_reviews": len(rs),
                "review_chars": rchars,
            }
            f.write(json.dumps(rec, ensure_ascii=False))
            f.write("\n")
            kept += 1
            total_chars += len(text)
            lengths.append(len(text))
            if m["franchise_id"] is not None:
                n_with_franchise += 1

    lengths.sort()
    pct = (lambda p: lengths[int(p * (len(lengths) - 1))] if lengths else 0)

    manifest = {
        "kept": kept,
        "dropped_no_reviews": dropped_no_reviews,
        "total_text_chars": total_chars,
        "mean_text_chars": (total_chars // kept) if kept else 0,
        "p50_text_chars": pct(0.50),
        "p90_text_chars": pct(0.90),
        "p99_text_chars": pct(0.99),
        "with_franchise": n_with_franchise,
        "config": {
            "data": asdict(cfg.data),
        },
        "elapsed_sec": round(time.time() - t0, 2),
        "corpus_path": str(corpus_path.relative_to(out_dir.parent)),
    }
    with open(manifest_path, "w") as f:
        json.dump(manifest, f, indent=2)

    print(
        f"[build_dataset] wrote {kept:,} records "
        f"({n_with_franchise:,} with franchise) in {manifest['elapsed_sec']}s",
        flush=True,
    )
    print(f"[build_dataset] corpus:   {corpus_path}", flush=True)
    print(f"[build_dataset] manifest: {manifest_path}", flush=True)
    return corpus_path


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--config", default=None)
    ap.add_argument("--limit", type=int, default=None, help="smoke-test: cap # anime")
    args = ap.parse_args(argv)
    cfg = load(args.config)
    run(cfg, limit=args.limit)
    return 0


if __name__ == "__main__":
    sys.exit(main())
