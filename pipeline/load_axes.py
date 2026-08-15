"""
Load manually curated axes into the descriptive_axis tables and compute axis vectors.

Reads axes.json (produced by the axis curation step) and the phase 3 description
vectors from the DB. Writes to descriptive_axis, descriptive_axis_term, and
updates description_vector.axis_vector.

Synant expansion (Whitman 2003 Section 6.2): each pole is expanded with WordNet
synonyms that exist in the corpus, so axes have multiple terms per pole. This
prevents score saturation to +/-1 when only one pole's single term appears.

Usage:
  python load_axes.py [--axes axes.json] [--dry-run] [--no-expand]
"""

import argparse
import json
import sys
from bisect import bisect_right
from collections import defaultdict

from db import connect, load_description_vectors, load_terms, update_axis_vectors, write_axes


def load_axes_file(path):
    """Load axes from JSON file."""
    with open(path) as f:
        data = json.load(f)
    return data["axes"]


def _wn_synonyms(term, wn):
    """Get all WordNet synonyms for a term (adjective synsets only)."""
    wn_key = term.replace(" ", "_")
    synonyms = set()
    for syn in wn.synsets(wn_key, pos=wn.ADJ):
        for lemma in syn.lemmas():
            candidate = lemma.name().lower().replace("_", " ")
            if candidate != term:
                synonyms.add(candidate)
    return synonyms


def _wn_antonyms_and_their_synonyms(term, wn):
    """Get antonyms of a term, plus synonyms of those antonyms (synant expansion).

    Whitman 2003 Section 6.2: recurse one extra level through WordNet to
    uncover second-order antonyms (synonyms of antonyms).
    """
    wn_key = term.replace(" ", "_")
    result = set()
    for syn in wn.synsets(wn_key, pos=wn.ADJ):
        for lemma in syn.lemmas():
            if lemma.name().lower().replace("_", " ") == term:
                for ant in lemma.antonyms():
                    ant_term = ant.name().lower().replace("_", " ")
                    result.add(ant_term)
                    # Second-order: synonyms of the antonym
                    for ant_syn_lemma in ant.synset().lemmas():
                        result.add(ant_syn_lemma.name().lower().replace("_", " "))
    result.discard(term)
    return result


def expand_poles_synant(axes, corpus_terms):
    """Expand each pole with WordNet synant sets present in the corpus.

    Whitman 2003 Section 6.2 "Synant Sets": for each pole term, collect:
      1. Synonyms (same-pole expansion)
      2. Antonyms of the opposite pole's terms -> add to this pole's opposite
         (but we already have that from the other direction)

    This gives multiple terms per pole, preventing score saturation to +/-1.
    Only adds terms that exist in our descriptive_term table and aren't already
    assigned to another axis.
    """
    import nltk

    try:
        from nltk.corpus import wordnet as wn
    except LookupError:
        nltk.download("wordnet", quiet=True)
        from nltk.corpus import wordnet as wn

    corpus_set = set(corpus_terms)

    # All terms already assigned to any axis pole (to avoid cross-axis conflicts)
    all_axis_terms = set()
    for a in axes:
        all_axis_terms |= a["positive"] | a["negative"]

    total_added = 0
    for axis in axes:
        for pole in ("positive", "negative"):
            original_terms = set(axis[pole])
            expanded = set(original_terms)

            for term in original_terms:
                # Direct synonyms -> same pole
                for syn in _wn_synonyms(term, wn):
                    if syn in corpus_set and syn not in all_axis_terms:
                        expanded.add(syn)

            # Antonyms of the OTHER pole's terms -> add to THIS pole
            other_pole = "negative" if pole == "positive" else "positive"
            for other_term in set(axis[other_pole]):
                for ant_or_syn in _wn_antonyms_and_their_synonyms(other_term, wn):
                    if ant_or_syn in corpus_set and ant_or_syn not in all_axis_terms:
                        expanded.add(ant_or_syn)

            new_terms = expanded - original_terms
            if new_terms:
                axis[pole] = expanded
                all_axis_terms |= new_terms
                total_added += len(new_terms)

    # Safety: remove any term that ended up on both poles of the same axis
    for axis in axes:
        overlap = axis["positive"] & axis["negative"]
        if overlap:
            axis["positive"] -= overlap
            axis["negative"] -= overlap

    return total_added


def main():
    parser = argparse.ArgumentParser(description="Load curated axes and compute axis vectors")
    parser.add_argument("--axes", default="axes.json", help="Path to axes.json")
    parser.add_argument("--dry-run", action="store_true", help="Print without writing to DB")
    parser.add_argument("--no-expand", action="store_true", help="Skip synant pole expansion")
    args = parser.parse_args()

    print(f"[load_axes] Loading axes from {args.axes}...")
    raw_axes = load_axes_file(args.axes)
    print(f"[load_axes] {len(raw_axes)} axes loaded")

    print("[load_axes] Connecting to Postgres...")
    conn = connect()
    cur = conn.cursor()

    # Load term metadata from DB (need term IDs for junction table)
    print("[load_axes] Loading terms from descriptive_term...")
    terms = load_terms(cur)
    if not terms:
        print("[load_axes] ERROR: No terms in descriptive_term. Run load_curated.py first.")
        sys.exit(1)
    print(f"[load_axes] {len(terms)} terms in DB")

    # Validate axes against DB terms
    axes = []
    for a in raw_axes:
        pos = a["positive"]
        neg = a["negative"]
        source = a["source"].split("+")[0]  # "wordnet+manual" -> "wordnet"
        if source not in ("wordnet", "llm", "manual"):
            source = "manual"

        if pos not in terms:
            print(f"[load_axes] WARNING: '{pos}' not in descriptive_term, skipping axis")
            continue
        if neg not in terms:
            print(f"[load_axes] WARNING: '{neg}' not in descriptive_term, skipping axis")
            continue

        # Assign bucket from dominant term bucket
        pos_bucket = terms[pos].get("bucket", "uncategorized")
        neg_bucket = terms[neg].get("bucket", "uncategorized")
        bucket = pos_bucket if pos_bucket != "uncategorized" else neg_bucket

        axes.append({
            "name": f"{pos} - {neg}",
            "positive_label": pos,
            "negative_label": neg,
            "positive": {pos},
            "negative": {neg},
            "source": source,
            "bucket": bucket,
            "confidence": 1.0 if "wordnet" in a["source"] else 0.9,
        })

    print(f"[load_axes] {len(axes)} valid axes after validation")

    # Synant expansion: add WordNet synonyms to each pole (Whitman 2003 §6.2)
    if not args.no_expand:
        print("[load_axes] Expanding poles with WordNet synonyms (synant sets)...")
        added = expand_poles_synant(axes, terms.keys())
        print(f"[load_axes] Added {added} synonym terms across all poles")
        for a in axes:
            if len(a["positive"]) > 1 or len(a["negative"]) > 1:
                pos_str = ", ".join(sorted(a["positive"]))
                neg_str = ", ".join(sorted(a["negative"]))
                print(f"  {a['name']:40s} +({pos_str}) -({neg_str})")
    else:
        print("[load_axes] Skipping synant expansion (--no-expand)")

    # Report
    by_source = defaultdict(int)
    for a in axes:
        by_source[a["source"]] += 1
    for src, cnt in sorted(by_source.items()):
        print(f"  {src}: {cnt}")

    if args.dry_run:
        print("\n[load_axes] Axes:")
        for i, a in enumerate(axes, 1):
            print(f"  {i:2d}. {a['name']:45s} [{a['source']}] conf={a['confidence']}")
        print("\n[load_axes] Dry run — skipped DB write")
        cur.close()
        conn.close()
        return

    # Write axes to DB
    print("[load_axes] Writing axes to descriptive_axis...")
    write_axes(conn, axes, terms)
    print(f"[load_axes] Wrote {len(axes)} axes")

    # Compute axis vectors from phase 3 description vectors
    print("[load_axes] Loading description vectors for axis scoring...")
    vectors = load_description_vectors(cur)
    if not vectors:
        print("[load_axes] WARNING: No description vectors. Run phase3 first.")
        print("[load_axes] Axes written but axis vectors not computed.")
    else:
        print(f"[load_axes] Computing axis vectors for {len(vectors)} anime...")
        axis_vectors = compute_axis_vectors(axes, vectors)
        update_axis_vectors(conn, axis_vectors)
        print(f"[load_axes] Updated {len(axis_vectors)} anime with axis vectors")

        # Print examples
        import random
        print(f"\n[load_axes] Example axis vectors (5 anime):")
        sample_ids = random.sample(list(axis_vectors.keys()), min(5, len(axis_vectors)))
        for aid in sample_ids:
            av = axis_vectors[aid]
            non_null = {k: v for k, v in av.items() if v is not None}
            top = sorted(non_null.items(), key=lambda x: abs(x[1]), reverse=True)[:5]
            top_str = ", ".join(f"{k}={v:+.2f}" for k, v in top)
            print(f"  anime_id={aid}: {top_str}")

    cur.close()
    conn.close()
    print("[load_axes] Done.")


def compute_axis_vectors(axes, vectors):
    """Compute axis scores for each anime from description vectors.

    Two passes (Whitman 2002):
      1. Raw difference: pos_sum - neg_sum per anime per axis
      2. Percentile scaling: map raw scores to [-1, 1] across the corpus
         per axis, so scores reflect relative position among all anime.

    Returns {anime_id: {axis_name: score}}.
    """
    # Pass 1: raw differences
    raw = {}  # {anime_id: {axis_name: raw_diff or None}}
    for anime_id, data in vectors.items():
        v = data["vector"]
        av = {}
        for axis in axes:
            pos_sum = sum(v.get(t, 0.0) for t in axis["positive"])
            neg_sum = sum(v.get(t, 0.0) for t in axis["negative"])
            if pos_sum == 0 and neg_sum == 0:
                av[axis["name"]] = None
            else:
                av[axis["name"]] = pos_sum - neg_sum
        raw[anime_id] = av

    # Pass 2: per-axis percentile scaling to [-1, 1]
    axis_names = [a["name"] for a in axes]
    axis_vectors = {aid: {} for aid in raw}

    for axis_name in axis_names:
        # Collect all non-null raw scores for this axis
        scores = []
        for aid, av in raw.items():
            if av[axis_name] is not None:
                scores.append(av[axis_name])

        if not scores:
            for aid in raw:
                axis_vectors[aid][axis_name] = None
            continue

        scores.sort()
        n = len(scores)

        for aid, av in raw.items():
            val = av[axis_name]
            if val is None:
                axis_vectors[aid][axis_name] = None
                continue

            if n == 1:
                # Only one anime has signal — can't rank, put at neutral
                axis_vectors[aid][axis_name] = 0.0
                continue

            # Percentile rank: position in sorted scores mapped to [0, 1]
            idx = bisect_right(scores, val) - 1  # index of last score <= val
            rank = idx / (n - 1)  # 0.0 for lowest, 1.0 for highest
            # Map to [-1, 1]
            axis_vectors[aid][axis_name] = round(rank * 2 - 1, 4)

    return axis_vectors


if __name__ == "__main__":
    main()
