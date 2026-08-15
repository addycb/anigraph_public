"""
Phase 4: Synant Sets & Parameter Space Axes

Discovers bipolar axes from the curated term list using:
  1. WordNet pass — NLTK antonym/synonym expansion for adjective terms
  2. LLM pass — OpenAI proposals for remaining unpaired terms
  3. Merge + deduplicate — prefer WordNet, one axis per term
  4. Axis vector computation — score each anime on each axis in [-1, +1]

Both poles of every axis must already exist in the descriptive_term table.
Reference: Whitman W03-0613 Sections 6-8, whitman02inferring.pdf Section 3.6.

Usage:
  python phase4_axes.py [--skip-wordnet] [--skip-llm] [--dry-run] [--min-pole-terms 1]
"""

import argparse
import json
import sys
import time
from collections import defaultdict

from config import (
    BUCKETS,
    LLM_AXIS_BATCH_SIZE,
    LLM_AXIS_TEMPERATURE,
    LLM_CONFIDENCE,
    OPENAI_API_KEY,
    OPENAI_MODEL,
    WORDNET_CONFIDENCE,
)
from db import (
    connect,
    load_description_vectors,
    load_terms,
    update_axis_vectors,
    write_axes,
)

# ---------------------------------------------------------------------------
# WordNet pass
# ---------------------------------------------------------------------------


def wordnet_pass(terms):
    """Discover axis candidates using NLTK WordNet antonym/synonym expansion.

    For each adj-type term, look up synsets, get antonyms, expand synonyms
    one level, and filter to in-corpus terms only (Whitman Section 8.3).

    Returns list of axis dicts:
      {"positive": set_of_terms, "negative": set_of_terms, "source": "wordnet"}
    """
    import nltk

    try:
        from nltk.corpus import wordnet as wn
    except LookupError:
        nltk.download("wordnet", quiet=True)
        from nltk.corpus import wordnet as wn

    corpus_terms = set(terms.keys())
    adj_terms = {t for t, info in terms.items() if info["type"] == "adj"}

    # For each adjective, collect all WordNet antonyms (expanded through synonyms)
    # that are also in our corpus.
    pair_candidates = []  # (term, antonym_term)
    seen_pairs = set()

    for term in sorted(adj_terms):
        # WordNet uses underscores for multi-word entries
        wn_key = term.replace(" ", "_")
        synsets = wn.synsets(wn_key, pos=wn.ADJ)
        if not synsets:
            continue

        # Collect antonyms across all synsets and their lemmas
        antonym_lemmas = set()
        for syn in synsets:
            for lemma in syn.lemmas():
                if lemma.name().lower().replace("_", " ") == term:
                    for ant in lemma.antonyms():
                        ant_term = ant.name().lower().replace("_", " ")
                        antonym_lemmas.add(ant_term)
                        # One-level synant expansion: synonyms of the antonym
                        for ant_syn in ant.synset().lemmas():
                            ant_syn_term = ant_syn.name().lower().replace("_", " ")
                            antonym_lemmas.add(ant_syn_term)

        # Filter to in-corpus terms only
        in_corpus_antonyms = antonym_lemmas & corpus_terms
        if not in_corpus_antonyms:
            continue

        for ant in in_corpus_antonyms:
            if ant == term:
                continue
            pair_key = tuple(sorted([term, ant]))
            if pair_key not in seen_pairs:
                seen_pairs.add(pair_key)
                pair_candidates.append((term, ant))

    # Group into axes: merge pairs that share terms
    # For simplicity, each pair becomes one axis. If term A pairs with B and C,
    # B and C go on the same pole if they're synonyms, else separate axes.
    axes = []
    for term, ant in pair_candidates:
        axes.append(
            {
                "positive": {term},
                "negative": {ant},
                "source": "wordnet",
            }
        )

    # Merge axes that share a pole term (synant expansion)
    merged = _merge_axes(axes)
    return merged


def _merge_axes(axes):
    """Merge axes that share terms on the same pole."""
    if not axes:
        return []

    # Build adjacency: if axis A and axis B share a positive-pole term,
    # merge their positive poles (and negative poles).
    merged = list(axes)
    changed = True
    while changed:
        changed = False
        new_merged = []
        used = set()
        for i, a in enumerate(merged):
            if i in used:
                continue
            for j in range(i + 1, len(merged)):
                if j in used:
                    continue
                b = merged[j]
                # Same positive pole overlaps -> merge
                if a["positive"] & b["positive"]:
                    a = {
                        "positive": a["positive"] | b["positive"],
                        "negative": a["negative"] | b["negative"],
                        "source": a["source"],
                    }
                    used.add(j)
                    changed = True
                # Same negative pole overlaps -> merge
                elif a["negative"] & b["negative"]:
                    a = {
                        "positive": a["positive"] | b["positive"],
                        "negative": a["negative"] | b["negative"],
                        "source": a["source"],
                    }
                    used.add(j)
                    changed = True
                # Cross overlap: a's positive is b's negative -> merge with flip
                elif a["positive"] & b["negative"]:
                    a = {
                        "positive": a["positive"] | b["negative"],
                        "negative": a["negative"] | b["positive"],
                        "source": a["source"],
                    }
                    used.add(j)
                    changed = True
                elif a["negative"] & b["positive"]:
                    a = {
                        "positive": a["positive"] | b["negative"],
                        "negative": a["negative"] | b["positive"],
                        "source": a["source"],
                    }
                    used.add(j)
                    changed = True
            new_merged.append(a)
        merged = new_merged

    # Remove any term that ended up on both poles (conflict)
    for axis in merged:
        overlap = axis["positive"] & axis["negative"]
        axis["positive"] -= overlap
        axis["negative"] -= overlap

    # Drop axes with empty poles
    return [a for a in merged if a["positive"] and a["negative"]]


# ---------------------------------------------------------------------------
# LLM pass
# ---------------------------------------------------------------------------

LLM_SYSTEM_PROMPT = """You are an expert anime critic and NLP specialist. You are building bipolar descriptive axes (antonym pairs) from a curated set of anime review terms.

Your task: Given a list of descriptive terms, propose antonym pairs where a natural semantic opposition exists. Both terms in every pair MUST come from the provided list — do NOT invent new terms.

Rules:
1. Only pair terms that represent genuine opposite ends of a descriptive axis.
2. Not every term needs a pair — many terms are standalone (genre markers, jargon, etc.).
3. A term can only appear in ONE pair.
4. Prefer strong, clear oppositions over weak/debatable ones.
5. The pair labels should read naturally as "X - Y" on a slider (e.g., "dark - lighthearted").

Respond with a JSON object: {"pairs": [...]} where each element is:
{
  "positive": "term_a",
  "negative": "term_b",
  "rationale": "brief reason"
}

Only include pairs you are confident about. Quality over quantity."""


def llm_pass(terms, already_paired):
    """Propose axis candidates using LLM for terms not yet paired by WordNet.

    Args:
        terms: dict of all terms {term: info}
        already_paired: set of term strings already assigned to a WordNet axis

    Returns list of axis dicts.
    """
    from openai import OpenAI

    if not OPENAI_API_KEY:
        print("[phase4] WARNING: OPENAI_API_KEY not set, skipping LLM pass")
        return []

    unpaired = {
        t: info for t, info in terms.items() if t not in already_paired
    }
    if not unpaired:
        print("[phase4] All terms already paired, skipping LLM pass")
        return []

    client = OpenAI(api_key=OPENAI_API_KEY)
    corpus_terms = set(terms.keys())

    # Sort by bucket then term for consistent batching
    unpaired_list = sorted(unpaired.keys(), key=lambda t: (unpaired[t]["bucket"], t))

    axes = []
    batches = [
        unpaired_list[i : i + LLM_AXIS_BATCH_SIZE]
        for i in range(0, len(unpaired_list), LLM_AXIS_BATCH_SIZE)
    ]

    print(f"[phase4] LLM pass: {len(unpaired_list)} unpaired terms in {len(batches)} batches")

    for i, batch in enumerate(batches):
        batch_with_info = [
            {"term": t, "type": unpaired[t]["type"], "bucket": unpaired[t]["bucket"]}
            for t in batch
        ]
        user_msg = json.dumps(batch_with_info, indent=2)

        pairs = None
        backoff = 2
        for attempt in range(3):
            try:
                resp = client.chat.completions.create(
                    model=OPENAI_MODEL,
                    messages=[
                        {"role": "system", "content": LLM_SYSTEM_PROMPT},
                        {"role": "user", "content": user_msg},
                    ],
                    response_format={"type": "json_object"},
                    temperature=LLM_AXIS_TEMPERATURE,
                )
                content = resp.choices[0].message.content
                result = json.loads(content)
                pairs = result.get("pairs", [])
                break
            except Exception as e:
                print(f"[phase4] ERROR LLM batch {i} (attempt {attempt + 1}/3): {e}")
                if attempt < 2:
                    time.sleep(backoff)
                    backoff *= 2
        if pairs is None:
            print(f"[phase4] SKIP LLM batch {i}: all retries failed")
            continue

        for pair in pairs:
            pos = pair.get("positive", "").strip().lower()
            neg = pair.get("negative", "").strip().lower()
            # Both terms must be in our corpus
            if pos in corpus_terms and neg in corpus_terms and pos != neg:
                axes.append(
                    {
                        "positive": {pos},
                        "negative": {neg},
                        "source": "llm",
                    }
                )

        time.sleep(1)  # rate limit courtesy

    print(f"[phase4] LLM proposed {len(axes)} axis candidates")
    return axes


# ---------------------------------------------------------------------------
# Merge and deduplicate
# ---------------------------------------------------------------------------


def merge_axes(wordnet_axes, llm_axes):
    """Merge WordNet and LLM axes. Prefer WordNet. Each term on at most one axis."""
    assigned_terms = set()
    final_axes = []

    # WordNet first (higher confidence)
    for axis in wordnet_axes:
        # Remove terms already assigned
        pos = axis["positive"] - assigned_terms
        neg = axis["negative"] - assigned_terms
        if pos and neg:
            final_axes.append(
                {"positive": pos, "negative": neg, "source": "wordnet"}
            )
            assigned_terms |= pos | neg

    # LLM second
    for axis in llm_axes:
        pos = axis["positive"] - assigned_terms
        neg = axis["negative"] - assigned_terms
        if pos and neg:
            final_axes.append(
                {"positive": pos, "negative": neg, "source": "llm"}
            )
            assigned_terms |= pos | neg

    return final_axes


# ---------------------------------------------------------------------------
# Axis naming and bucket assignment
# ---------------------------------------------------------------------------


def name_axis(axis, terms):
    """Generate a human-readable name for an axis: "positive_label - negative_label"."""
    # Pick the most salient term from each pole as the label
    def best_term(pole_terms):
        return sorted(pole_terms)[0]  # alphabetical as tiebreak; could use salience

    pos_label = best_term(axis["positive"])
    neg_label = best_term(axis["negative"])
    return pos_label, neg_label


def assign_bucket(axis, terms):
    """Assign the dominant bucket from member terms."""
    bucket_counts = defaultdict(int)
    for t in axis["positive"] | axis["negative"]:
        if t in terms:
            bucket_counts[terms[t]["bucket"]] += 1
    if not bucket_counts:
        return None
    return max(bucket_counts, key=bucket_counts.get)


# ---------------------------------------------------------------------------
# Axis vector computation
# ---------------------------------------------------------------------------


def compute_axis_vectors(axes_db, cur, vectors):
    """Compute axis scores for each anime.

    For each axis:
      score = (sum positive-pole freqs - sum negative-pole freqs)
              / (sum ALL pole freqs)
    Returns {anime_id: {axis_name: score}}.
    """
    # Load axis -> term mappings
    cur.execute("""
        SELECT dat.axis_id, da.name, dt.term, dat.pole
        FROM descriptive_axis_term dat
        JOIN descriptive_axis da ON da.id = dat.axis_id
        JOIN descriptive_term dt ON dt.id = dat.term_id
        ORDER BY dat.axis_id
    """)

    axis_terms = defaultdict(lambda: {"positive": [], "negative": [], "name": ""})
    for axis_id, axis_name, term, pole in cur.fetchall():
        axis_terms[axis_id]["name"] = axis_name
        if pole == "+":
            axis_terms[axis_id]["positive"].append(term)
        else:
            axis_terms[axis_id]["negative"].append(term)

    # Compute scores
    axis_vectors = {}
    for anime_id, data in vectors.items():
        v = data["vector"]
        av = {}
        for axis_id, ainfo in axis_terms.items():
            pos_sum = sum(v.get(t, 0.0) for t in ainfo["positive"])
            neg_sum = sum(v.get(t, 0.0) for t in ainfo["negative"])
            total = pos_sum + neg_sum
            if total == 0:
                av[ainfo["name"]] = None  # no data, not zero
            else:
                av[ainfo["name"]] = round((pos_sum - neg_sum) / total, 4)
        axis_vectors[anime_id] = av

    return axis_vectors


# ---------------------------------------------------------------------------
# Main
# ---------------------------------------------------------------------------


def main():
    parser = argparse.ArgumentParser(
        description="Phase 4: Discover bipolar axes from curated terms"
    )
    parser.add_argument(
        "--skip-wordnet", action="store_true", help="Skip WordNet pass"
    )
    parser.add_argument(
        "--skip-llm", action="store_true", help="Skip LLM pass"
    )
    parser.add_argument(
        "--dry-run", action="store_true", help="Print axes without writing to DB"
    )
    parser.add_argument(
        "--min-pole-terms",
        type=int,
        default=1,
        help="Minimum terms per pole for a valid axis (default 1)",
    )
    args = parser.parse_args()

    print("[phase4] Connecting to Postgres...")
    conn = connect()
    cur = conn.cursor()

    # Step 1: Load all curated terms
    print("[phase4] Loading curated terms...")
    terms = load_terms(cur)
    if not terms:
        print("[phase4] ERROR: No terms in descriptive_term table. Run phase2 first.")
        sys.exit(1)
    print(f"[phase4] {len(terms)} curated terms loaded")

    adj_count = sum(1 for t in terms.values() if t["type"] == "adj")
    print(f"[phase4] {adj_count} adjective terms (WordNet candidates)")

    # Step 2: WordNet pass
    wordnet_axes = []
    if not args.skip_wordnet:
        print("\n[phase4] === WordNet Pass ===")
        wordnet_axes = wordnet_pass(terms)
        wn_terms = set()
        for a in wordnet_axes:
            wn_terms |= a["positive"] | a["negative"]
        print(f"[phase4] WordNet: {len(wordnet_axes)} axes covering {len(wn_terms)} terms")
    else:
        print("[phase4] Skipping WordNet pass")

    # Step 3: LLM pass
    llm_axes = []
    already_paired = set()
    for a in wordnet_axes:
        already_paired |= a["positive"] | a["negative"]

    if not args.skip_llm:
        print("\n[phase4] === LLM Pass ===")
        llm_axes = llm_pass(terms, already_paired)
    else:
        print("[phase4] Skipping LLM pass")

    # Step 4: Merge and deduplicate
    print("\n[phase4] === Merging Axes ===")
    all_axes = merge_axes(wordnet_axes, llm_axes)

    # Filter by min-pole-terms
    all_axes = [
        a
        for a in all_axes
        if len(a["positive"]) >= args.min_pole_terms
        and len(a["negative"]) >= args.min_pole_terms
    ]

    # Add names and buckets
    for axis in all_axes:
        pos_label, neg_label = name_axis(axis, terms)
        axis["positive_label"] = pos_label
        axis["negative_label"] = neg_label
        axis["name"] = f"{pos_label} - {neg_label}"
        axis["bucket"] = assign_bucket(axis, terms)
        axis["confidence"] = (
            WORDNET_CONFIDENCE if axis["source"] == "wordnet" else LLM_CONFIDENCE
        )

    # Report
    total_terms_on_axes = set()
    for a in all_axes:
        total_terms_on_axes |= a["positive"] | a["negative"]
    standalone = len(terms) - len(total_terms_on_axes)

    print(f"\n[phase4] === Results ===")
    print(f"  Total axes: {len(all_axes)}")
    print(
        f"  WordNet axes: {sum(1 for a in all_axes if a['source'] == 'wordnet')}"
    )
    print(f"  LLM axes: {sum(1 for a in all_axes if a['source'] == 'llm')}")
    print(f"  Terms on axes: {len(total_terms_on_axes)}")
    print(f"  Standalone terms: {standalone}")

    # Print axes by bucket
    print("\n[phase4] Axes by bucket:")
    by_bucket = defaultdict(list)
    for a in all_axes:
        by_bucket[a["bucket"] or "none"].append(a)
    for bucket in BUCKETS + ["none"]:
        axes_in_bucket = by_bucket.get(bucket, [])
        if axes_in_bucket:
            print(f"\n  {bucket} ({len(axes_in_bucket)}):")
            for a in axes_in_bucket:
                pos_str = ", ".join(sorted(a["positive"]))
                neg_str = ", ".join(sorted(a["negative"]))
                print(f"    {a['name']:40s} [{a['source']}] +({pos_str}) -({neg_str})")

    if args.dry_run:
        print("\n[phase4] Dry run — skipped database write")
        cur.close()
        conn.close()
        return

    # Step 5: Write axes to database
    print("\n[phase4] Writing axes to database...")
    write_axes(conn, all_axes, terms)
    print(f"[phase4] Wrote {len(all_axes)} axes to descriptive_axis table")

    # Step 6: Compute axis vectors
    print("\n[phase4] Computing axis vectors...")
    vectors = load_description_vectors(cur)
    if not vectors:
        print("[phase4] WARNING: No description vectors found. Run phase3 first.")
        print("[phase4] Skipping axis vector computation.")
    else:
        axis_vectors = compute_axis_vectors(all_axes, cur, vectors)

        # Write axis vectors
        update_axis_vectors(conn, axis_vectors)
        print(f"[phase4] Updated {len(axis_vectors)} anime with axis vectors")

        # Print examples
        print("\n[phase4] Example axis vectors (5 anime):")
        import random

        sample_ids = random.sample(list(axis_vectors.keys()), min(5, len(axis_vectors)))
        for aid in sample_ids:
            av = axis_vectors[aid]
            non_null = {k: v for k, v in av.items() if v is not None}
            top = sorted(non_null.items(), key=lambda x: abs(x[1]), reverse=True)[:5]
            top_str = ", ".join(f"{k}={v:+.2f}" for k, v in top)
            print(f"  anime_id={aid}: {top_str}")

    cur.close()
    conn.close()
    print(f"\n[phase4] Done.")


if __name__ == "__main__":
    main()
