"""
Filter candidates down for Phase 2 curation.

Applies automated filters to remove noise before LLM/human review:
  1. Doc frequency ceiling — drop terms in >80% of anime (non-discriminative)
  2. String heuristics — min length 3, no pure numbers, no special chars
  3. NER filter — drop named entities (anime titles, character names, studios)
  4. Word-level blacklists (meta, filler, safe_noise)

Accepts JSON (candidates.json) or CSV (candidates.csv) input.

Usage:
  python filter_candidates.py [--input candidates.csv] [--output filtered.csv]
                              [--max-doc-pct 0.80] [--min-length 3]
                              [--no-ner] [--verbose]
"""

import argparse
import csv
import json
import re
import sys


# ---------- Filter configuration ----------

# Terms to always keep regardless of filters
WHITELIST = {"beach episode", "slow burn", "power fantasy"}

# Max doc frequency as fraction of corpus
DEFAULT_MAX_DOC_PCT = 0.80

# Min term length (chars)
DEFAULT_MIN_LENGTH = 3

# Meta-discussion terms (applied to ALL types)
META = {
    "review", "score", "episode", "season", "movie", "show",
    "anime", "series", "watch", "recommend", "viewer", "rating",
    "manga", "ova", "ona",
}

# Filler words (applied to n2/np only)
FILLER = {
    "actually", "really", "pretty", "quite", "just", "thing", "stuff",
    "lot", "way", "bit", "make", "get", "see", "feel", "think", "know",
    "want", "need", "look", "find", "go", "take",
}

# Additional safe noise words (applied to n2/np only)
SAFE_NOISE = {
    "able", "seem", "try", "let", "overall", "honestly", "basically",
    "definitely", "especially", "completely", "absolutely", "probably",
    "certainly", "obviously", "clearly", "sure", "enough", "far", "yet",
    "still", "also", "even", "well", "happen", "leave", "call", "mention",
    "hope", "expect", "manage", "deserve", "continue", "remember",
}

BIGRAM_BLACKLIST = META | FILLER | SAFE_NOISE

TYPE_ORDER = {"adj": 0, "n1": 1, "n2": 2, "np": 3}

# Regex for strings that are purely numeric (ordinals, years, etc.)
NUMERIC_RE = re.compile(r"^\d+(?:st|nd|rd|th)?$")

# Regex for terms containing non-alpha chars (except spaces for multi-word)
BAD_CHAR_RE = re.compile(r"[^a-z\s\-]")


# ---------- Loading ----------

def load_candidates(path):
    """Load candidates from JSON or CSV."""
    if path.endswith(".json"):
        with open(path) as f:
            data = json.load(f)
        return data["candidates"]

    # CSV
    candidates = []
    with open(path, newline="") as f:
        reader = csv.DictReader(f)
        for row in reader:
            candidates.append({
                "term": row["term"],
                "type": row["type"],
                "salience": float(row["salience"]),
                "anime_count": int(row["anime_count"]),
                "doc_freq": int(row["doc_freq"]),
                "doc_pct": float(row["doc_pct"]),
            })
    return candidates


# ---------- Filters ----------

def filter_doc_freq_ceiling(candidates, max_pct, verbose=False):
    """Remove terms that appear in too many anime (non-discriminative)."""
    kept = []
    removed = []
    for c in candidates:
        if c["term"] in WHITELIST:
            kept.append(c)
        elif c["doc_pct"] > max_pct:
            removed.append(c)
        else:
            kept.append(c)
    if verbose and removed:
        print(f"  doc_freq ceiling (>{max_pct:.0%}): removed {len(removed)}")
        for c in removed[:10]:
            print(f"    {c['term']:30s} doc_pct={c['doc_pct']:.4f}")
        if len(removed) > 10:
            print(f"    ... and {len(removed) - 10} more")
    return kept, len(removed)


def filter_string_heuristics(candidates, min_length, verbose=False):
    """Remove terms that are too short, numeric, or contain bad characters."""
    kept = []
    removed = []
    for c in candidates:
        if c["term"] in WHITELIST:
            kept.append(c)
            continue

        term = c["term"]
        words = term.split()

        # Any word is purely numeric/ordinal
        if any(NUMERIC_RE.match(w) for w in words):
            removed.append((c, "numeric"))
            continue

        # Term too short
        if len(term.replace(" ", "")) < min_length:
            removed.append((c, "too_short"))
            continue

        # Contains non-alpha characters (except spaces and hyphens)
        if BAD_CHAR_RE.search(term):
            removed.append((c, "bad_chars"))
            continue

        kept.append(c)

    if verbose and removed:
        print(f"  string heuristics: removed {len(removed)}")
        for c, reason in removed[:15]:
            print(f"    {c['term']:30s} ({reason})")
        if len(removed) > 15:
            print(f"    ... and {len(removed) - 15} more")
    return kept, len(removed)


    # NER filter removed — spaCy NER/POS on isolated lowercase lemmas is
    # unreliable without sentence context. If needed, NER should be applied
    # during Phase 1 where spaCy processes full review text.


def filter_blacklists(candidates, verbose=False):
    """Remove terms matching word-level blacklists."""
    kept = []
    removed = []
    for c in candidates:
        if c["term"] in WHITELIST:
            kept.append(c)
            continue

        words = c["term"].split()

        if c["type"] in ("n2", "np"):
            if any(w in BIGRAM_BLACKLIST for w in words):
                removed.append(c)
                continue
        else:
            if any(w in META for w in words):
                removed.append(c)
                continue

        kept.append(c)

    if verbose and removed:
        print(f"  blacklist filter: removed {len(removed)}")
    return kept, len(removed)


# ---------- Main ----------

def main():
    parser = argparse.ArgumentParser(description="Filter candidates for Phase 2")
    parser.add_argument("--input", default="candidates.json")
    parser.add_argument("--output", default="filtered.csv")
    parser.add_argument("--max-doc-pct", type=float, default=DEFAULT_MAX_DOC_PCT)
    parser.add_argument("--min-length", type=int, default=DEFAULT_MIN_LENGTH)
    parser.add_argument("--verbose", "-v", action="store_true")
    args = parser.parse_args()

    candidates = load_candidates(args.input)
    total = len(candidates)
    print(f"Loaded: {total} candidates")
    for t in ["adj", "n1", "n2", "np"]:
        print(f"  {t}: {sum(1 for c in candidates if c['type'] == t)}")

    print(f"\nApplying filters:")

    # 1. Doc frequency ceiling
    candidates, n = filter_doc_freq_ceiling(candidates, args.max_doc_pct, args.verbose)
    print(f"  [1] doc_freq ceiling (>{args.max_doc_pct:.0%}): {n} removed, {len(candidates)} remain")

    # 2. String heuristics
    candidates, n = filter_string_heuristics(candidates, args.min_length, args.verbose)
    print(f"  [2] string heuristics: {n} removed, {len(candidates)} remain")

    # 3. Word blacklists
    candidates, n = filter_blacklists(candidates, args.verbose)
    print(f"  [4] blacklist filter: {n} removed, {len(candidates)} remain")

    # Sort by type then salience
    candidates.sort(key=lambda c: (TYPE_ORDER.get(c["type"], 99), -c["salience"]))

    # Write output
    with open(args.output, "w", newline="") as out:
        writer = csv.writer(out)
        writer.writerow(["term", "type", "salience", "anime_count", "doc_freq", "doc_pct"])
        for c in candidates:
            writer.writerow([c["term"], c["type"], c["salience"],
                             c["anime_count"], c["doc_freq"], c["doc_pct"]])

    print(f"\nResult: {total} -> {len(candidates)} ({total - len(candidates)} removed)")
    for t in ["adj", "n1", "n2", "np"]:
        count = sum(1 for c in candidates if c["type"] == t)
        print(f"  {t}: {count}")
    print(f"\nWrote {len(candidates)} candidates to {args.output}")


if __name__ == "__main__":
    main()
