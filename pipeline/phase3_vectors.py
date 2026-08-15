"""
Phase 3: Description Vector Computation

For each anime, computes the description vector per US 2008/0256042 A1 par.0073:
  v_i = (number of reviews containing term_i) / (total reviews for that anime)

Reads the curated term list from the descriptive_term table, scans all reviews,
and writes the resulting vectors to the description_vector table.

Lemmatization: Uses simplemma (dictionary-based, ~2MB RAM, no state accumulation)
instead of spaCy to avoid the Vocab memory leak that caused OOM on large corpora.
simplemma correctly handles inflected forms (e.g., "darker" -> "dark") without
building an ever-growing token vocabulary in memory.

Memory: Processes reviews in chunks of anime. Each chunk loads reviews, tokenizes
with regex, lemmatizes with simplemma, matches terms, then frees text. Vectors
are written to DB in batches per chunk so the full vector dict never needs to
be held in memory at once.

Usage:
  python phase3_vectors.py [--min-reviews 3] [--chunk-size 500] [--write-chunks]
"""

import argparse
import gc
import re
import resource
import sys
from collections import defaultdict

import simplemma
from tqdm import tqdm

from config import MIN_REVIEWS_PER_ANIME
from db import connect, load_term_list, write_description_vectors


# Regex tokenizer: splits on non-alphanumeric, keeps hyphenated words
TOKEN_RE = re.compile(r"[a-zA-Z]+(?:-[a-zA-Z]+)*")


def get_mem_mb():
    """Get current RSS in MB via /proc/self/status (Linux) or resource module."""
    try:
        with open("/proc/self/status") as f:
            for line in f:
                if line.startswith("VmRSS:"):
                    return int(line.split()[1]) / 1024  # kB -> MB
    except OSError:
        pass
    return resource.getrusage(resource.RUSAGE_SELF).ru_maxrss / 1024


def build_matchers(terms):
    """Build lookup structures for term matching.

    Builds both original and lemmatized forms to handle cases where simplemma
    over-lemmatizes (e.g. "horrifying" -> "horrify"). A review containing
    "horrifying" will produce lemma "horrify" which matches via the reverse
    map, while a review containing "horrify" also matches directly.

    Returns (single_lookup, multi_lookup).
    - single_lookup: dict mapping lowercased form -> canonical term name
      (includes both original and simplemma-lemmatized forms)
    - multi_lookup: dict mapping multi-word form -> canonical term name
      (includes both original and simplemma-lemmatized forms)
    """
    single_lookup = {}
    multi_lookup = {}
    for t in terms:
        term = t["term"]
        if " " in term:
            # Map original form
            multi_lookup[term] = term
            # Map lemmatized form (e.g. "training arc" and "train arc" both match)
            lemmatized = " ".join(
                simplemma.lemmatize(w, lang="en") for w in term.split()
            )
            if lemmatized != term:
                multi_lookup[lemmatized] = term
        else:
            low = term.lower()
            # Map original form
            single_lookup[low] = low
            # Map lemmatized form (e.g. "horrify" -> maps to "horrifying")
            lemmatized = simplemma.lemmatize(low, lang="en")
            if lemmatized != low:
                single_lookup[lemmatized] = low
    return single_lookup, multi_lookup


def lemmatize_text(text):
    """Tokenize and lemmatize a review text using simplemma.

    Returns list of lowercased lemmas.
    """
    tokens = TOKEN_RE.findall(text.lower())
    return [simplemma.lemmatize(tok, lang="en") for tok in tokens]


def match_terms_in_review(lemmas, single_lookup, multi_lookup):
    """Find which curated terms appear in a lemmatized token list.

    Uses lookup dicts that map both original and lemmatized forms back to
    the canonical term name, so "horrify" (over-lemmatized) and "horrifying"
    (original) both resolve to the curated term "horrifying".

    Returns a set of matched canonical term strings.
    """
    matched = set()

    # Single-word: lookup returns canonical term name
    for lemma in lemmas:
        canonical = single_lookup.get(lemma)
        if canonical is not None:
            matched.add(canonical)

    # Multi-word: sliding window over lemmas
    if multi_lookup:
        for n in (2, 3, 4):
            for i in range(len(lemmas) - n + 1):
                phrase = " ".join(lemmas[i : i + n])
                canonical = multi_lookup.get(phrase)
                if canonical is not None:
                    matched.add(canonical)

    return matched


def load_anime_ids(conn, min_reviews):
    """Load anime IDs that have enough reviews, with review counts."""
    cur = conn.cursor()
    cur.execute(
        """
        SELECT anime_id, COUNT(*) as cnt
        FROM anime_review
        WHERE review_text IS NOT NULL AND length(review_text) > 50
        GROUP BY anime_id
        HAVING COUNT(*) >= %s
        ORDER BY anime_id
        """,
        (min_reviews,),
    )
    result = cur.fetchall()
    cur.close()
    return result


def load_reviews_for_anime(conn, anime_ids):
    """Load review texts for a specific set of anime IDs.

    Returns dict[anime_id] -> list[str].
    """
    cur = conn.cursor()
    cur.execute(
        """
        SELECT anime_id, review_text
        FROM anime_review
        WHERE anime_id = ANY(%s)
          AND review_text IS NOT NULL AND length(review_text) > 50
        ORDER BY anime_id
        """,
        (anime_ids,),
    )
    reviews = defaultdict(list)
    for anime_id, text in cur:
        reviews[anime_id].append(text)
    cur.close()
    return reviews


def main():
    parser = argparse.ArgumentParser(
        description="Phase 3: Compute description vectors"
    )
    parser.add_argument(
        "--min-reviews",
        type=int,
        default=MIN_REVIEWS_PER_ANIME,
        help="Min reviews per anime",
    )
    parser.add_argument(
        "--chunk-size",
        type=int,
        default=500,
        help="Number of anime to process per chunk",
    )
    parser.add_argument(
        "--write-chunks",
        action="store_true",
        help="Write vectors to DB after each chunk (lower peak memory)",
    )
    args = parser.parse_args()

    print("[phase3] Connecting to Postgres...")
    conn = connect()
    cur = conn.cursor()

    print("[phase3] Loading curated term list...")
    terms = load_term_list(cur)
    if not terms:
        print("[phase3] ERROR: No terms in descriptive_term table. Run load_curated.py first.")
        sys.exit(1)
    print(f"[phase3] {len(terms)} terms loaded")

    single_terms, multi_terms = build_matchers(terms)
    print(
        f"[phase3] Matchers: {len(single_terms)} single-word, "
        f"{len(multi_terms)} multi-word"
    )

    # Warm up simplemma (loads dictionary on first call)
    simplemma.lemmatize("test", lang="en")
    print(f"[phase3] simplemma loaded | RSS: {get_mem_mb():.0f}MB")

    # Load anime IDs and review counts
    print("[phase3] Loading anime IDs...")
    anime_review_info = load_anime_ids(conn, args.min_reviews)
    num_anime = len(anime_review_info)
    total_reviews = sum(cnt for _, cnt in anime_review_info)
    all_anime_ids = [aid for aid, _ in anime_review_info]
    print(
        f"[phase3] {num_anime} anime, {total_reviews} reviews "
        f"(>= {args.min_reviews} per anime)"
    )
    print(f"[phase3] Baseline RSS: {get_mem_mb():.0f}MB")

    # Process in chunks
    chunks = [
        all_anime_ids[i : i + args.chunk_size]
        for i in range(0, len(all_anime_ids), args.chunk_size)
    ]

    # Clear table upfront if writing per-chunk
    if args.write_chunks:
        print("[phase3] --write-chunks: clearing description_vector table...")
        wc = conn.cursor()
        wc.execute("DELETE FROM description_vector")
        conn.commit()
        wc.close()

    # Accumulate results
    all_vectors = {}
    errors = 0
    reviews_processed = 0
    progress = tqdm(total=total_reviews, desc="[phase3] Matching terms")

    for chunk_idx, chunk_ids in enumerate(chunks):
        # Load reviews for this chunk only
        try:
            chunk_reviews = load_reviews_for_anime(conn, chunk_ids)
        except Exception as e:
            tqdm.write(f"[phase3] ERROR loading chunk {chunk_idx}: {e}")
            continue

        # Process each anime in this chunk
        chunk_vectors = {}
        for anime_id in chunk_ids:
            if anime_id not in chunk_reviews:
                continue

            texts = chunk_reviews[anime_id]
            num_reviews = len(texts)
            term_counts = defaultdict(int)

            for text in texts:
                try:
                    lemmas = lemmatize_text(text)
                    matched = match_terms_in_review(lemmas, single_terms, multi_terms)
                    for term in matched:
                        term_counts[term] += 1
                except Exception as e:
                    errors += 1
                    if errors <= 10:
                        tqdm.write(
                            f"[phase3] WARNING: Failed on anime_id={anime_id}: {e}"
                        )

                progress.update(1)
                reviews_processed += 1

            # Build vector for this anime immediately
            vector = {}
            for t in terms:
                term_str = t["term"]
                count = term_counts.get(term_str, 0)
                vector[term_str] = round(count / num_reviews, 4) if num_reviews > 0 else 0.0
            chunk_vectors[anime_id] = {"vector": vector, "review_count": num_reviews}

        # Free chunk text
        del chunk_reviews
        gc.collect()

        if args.write_chunks and chunk_vectors:
            # Write this chunk's vectors to DB immediately, then discard
            write_description_vectors(conn, chunk_vectors, append=True)
            tqdm.write(
                f"[phase3] chunk {chunk_idx + 1}/{len(chunks)} done | "
                f"wrote {len(chunk_vectors)} vectors | "
                f"RSS={get_mem_mb():.0f}MB"
            )
        else:
            all_vectors.update(chunk_vectors)
            tqdm.write(
                f"[phase3] chunk {chunk_idx + 1}/{len(chunks)} done | "
                f"RSS={get_mem_mb():.0f}MB | "
                f"vectors so far={len(all_vectors)}"
            )

        del chunk_vectors
        gc.collect()

    progress.close()

    if errors > 0:
        print(f"[phase3] Completed with {errors} failed reviews (skipped)")
    print(f"[phase3] Processed {reviews_processed} reviews across {num_anime} anime")

    # Write all vectors if not already written per-chunk
    if not args.write_chunks:
        print(f"[phase3] Writing {len(all_vectors)} vectors to description_vector table...")
        write_description_vectors(conn, all_vectors)
        vectors_for_report = all_vectors
    else:
        # Reload for reporting
        print("[phase3] Vectors already written per-chunk.")
        vectors_for_report = all_vectors  # empty if write_chunks, skip examples

    # Print examples
    if vectors_for_report:
        print(f"\n[phase3] Example vectors (top terms for 5 random anime):")
        import random

        sample_ids = random.sample(
            list(vectors_for_report.keys()), min(5, len(vectors_for_report))
        )
        for aid in sample_ids:
            v = vectors_for_report[aid]["vector"]
            top = sorted(v.items(), key=lambda x: -x[1])[:8]
            top_str = ", ".join(f"{t}={s:.2f}" for t, s in top if s > 0)
            print(f"  anime_id={aid} ({vectors_for_report[aid]['review_count']} reviews): {top_str}")

        non_zero_counts = []
        for data in vectors_for_report.values():
            nz = sum(1 for v in data["vector"].values() if v > 0)
            non_zero_counts.append(nz)
        if non_zero_counts:
            avg_nz = sum(non_zero_counts) / len(non_zero_counts)
            print(f"\n[phase3] Avg non-zero terms per anime: {avg_nz:.1f} / {len(terms)}")

    print(f"[phase3] Final RSS: {get_mem_mb():.0f}MB")
    cur.close()
    conn.close()
    print(f"[phase3] Done.")


if __name__ == "__main__":
    main()
