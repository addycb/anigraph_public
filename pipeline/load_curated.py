"""
Load manually curated terms into the descriptive_term table.

Reads curated.csv (KEEP rows) and filtered.csv (for stats), then writes
to Postgres via the same upsert_terms path as phase2.

Bucket is set to 'uncategorized' — real bucket assignment happens in phase 4.

Usage:
  python load_curated.py --curated /path/to/curated.csv --candidates /path/to/filtered.csv
  python load_curated.py --dry-run  # print what would be inserted
"""

import argparse
import csv
import sys

from db import connect, upsert_terms


def load_stats(candidates_path):
    """Load statistical columns from filtered.csv keyed by (term, type)."""
    stats = {}
    with open(candidates_path, "r", encoding="utf-8") as f:
        reader = csv.DictReader(f)
        for row in reader:
            term = " ".join(row["term"].strip().replace("\n", " ").split())
            typ = row["type"].strip()
            if term and typ:
                stats[(term, typ)] = {
                    "salience": float(row["salience"]),
                    "anime_count": int(row["anime_count"]),
                    "doc_freq": int(row["doc_freq"]),
                    "doc_pct": float(row["doc_pct"]),
                }
    return stats


def load_curated(curated_path, stats):
    """Load KEEP terms from curated.csv and join with stats."""
    terms = []
    missing_stats = []
    with open(curated_path, "r", encoding="utf-8") as f:
        reader = csv.DictReader(f)
        for row in reader:
            if row["decision"] != "KEEP":
                continue
            term = row["term"].strip()
            typ = row["type"].strip()
            s = stats.get((term, typ))
            if s is None:
                missing_stats.append(term)
                continue
            terms.append(
                {
                    "term": term,
                    "type": typ,
                    "bucket": "uncategorized",
                    "synonym_group": None,
                    "doc_freq": s["doc_freq"],
                    "doc_pct": s["doc_pct"],
                    "salience": s["salience"],
                }
            )
    if missing_stats:
        print(
            f"[load_curated] WARNING: {len(missing_stats)} KEEP terms had no stats match:",
            file=sys.stderr,
        )
        for t in missing_stats[:10]:
            print(f"  {t}", file=sys.stderr)
    return terms


def main():
    parser = argparse.ArgumentParser(description="Load curated terms into descriptive_term")
    parser.add_argument(
        "--curated",
        default="curated.csv",
        help="Path to curated.csv",
    )
    parser.add_argument(
        "--candidates",
        default="filtered.csv",
        help="Path to filtered.csv (for stats)",
    )
    parser.add_argument("--dry-run", action="store_true", help="Print without writing to DB")
    args = parser.parse_args()

    print(f"[load_curated] Loading stats from {args.candidates}...")
    stats = load_stats(args.candidates)
    print(f"[load_curated] {len(stats)} candidate terms with stats")

    print(f"[load_curated] Loading KEEP terms from {args.curated}...")
    terms = load_curated(args.curated, stats)
    print(f"[load_curated] {len(terms)} terms to insert")

    # Report by type
    by_type = {}
    for t in terms:
        by_type.setdefault(t["type"], []).append(t["term"])
    for typ in sorted(by_type):
        print(f"  {typ}: {len(by_type[typ])}")

    if args.dry_run:
        print("[load_curated] Dry run — skipping DB write")
        for t in sorted(terms, key=lambda x: x["term"]):
            print(f"  {t['term']:40s} {t['type']:4s} sal={t['salience']:.4f}")
        return

    print("[load_curated] Writing to descriptive_term table...")
    conn = connect()
    upsert_terms(conn, terms)
    conn.close()
    print(f"[load_curated] Done. {len(terms)} terms inserted.")


if __name__ == "__main__":
    main()
