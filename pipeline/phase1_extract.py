"""
Phase 1: Statistical Term Discovery

Extracts candidate descriptive terms from the anime review corpus using
the Gaussian-weighted TF-IDF method from Whitman (2002) / US 2007/0240557 A1.

Steps:
  1. Load reviews from Postgres in chunks (memory-efficient)
  2. Run spaCy NLP pipeline to extract: adjectives, unigrams, bigrams, noun phrases
  3. Compute per-anime term frequencies and corpus-wide document frequencies
  4. Apply Gaussian-weighted TF-IDF scoring
  5. Select candidate terms exceeding salience threshold for >= N anime
  6. Write candidates to a JSON file for Phase 2 curation

Usage:
  python phase1_extract.py [--output candidates.json] [--min-anime 10] [--workers 1]
                           [--chunk-size 500]
"""

import argparse
import gc
import json
import math
import os
import resource
import sys
from collections import Counter, defaultdict

import spacy
from tqdm import tqdm

from config import (
    GAUSSIAN_MU,
    GAUSSIAN_SIGMA,
    MIN_ANIME_SALIENCE,
    MIN_REVIEWS_PER_ANIME,
    TOP_N_PER_ANIME,
)
from db import connect

NUM_WORKERS = max(1, (os.cpu_count() or 4) - 1)


def get_mem_mb():
    """Get current RSS in MB via /proc/self/status (Linux) or resource module."""
    try:
        with open("/proc/self/status") as f:
            for line in f:
                if line.startswith("VmRSS:"):
                    return int(line.split()[1]) / 1024  # kB -> MB
    except OSError:
        pass
    # Fallback: resource module (maxrss in KB on Linux)
    return resource.getrusage(resource.RUSAGE_SELF).ru_maxrss / 1024


def extract_terms_from_doc(doc):
    """Extract term types from a spaCy Doc.

    Returns dict with keys: adj, n1, np, n2
    Each value is a set of lowercased terms found in the doc.
    """
    terms = {"adj": set(), "n1": set(), "np": set(), "n2": set()}

    for token in doc:
        if token.is_stop or token.is_punct or token.is_space or len(token.text) < 2:
            continue
        lemma = token.lemma_.lower().strip()
        if len(lemma) < 2:
            continue

        # Adjectives
        if token.pos_ == "ADJ":
            terms["adj"].add(lemma)

        # Content unigrams (nouns, verbs, adjectives, adverbs)
        if token.pos_ in ("NOUN", "VERB", "ADJ", "ADV") and token.is_alpha:
            terms["n1"].add(lemma)

    # Noun phrases (via spaCy's NP chunker)
    for chunk in doc.noun_chunks:
        # Remove determiners and pronouns from the start
        phrase_tokens = [
            t for t in chunk if t.pos_ not in ("DET", "PRON") and not t.is_stop
        ]
        if len(phrase_tokens) >= 2:
            phrase = " ".join(t.lemma_.lower() for t in phrase_tokens)
            if len(phrase) >= 5:
                terms["np"].add(phrase)

    # Bigrams from content words
    content_tokens = [
        t.lemma_.lower()
        for t in doc
        if t.pos_ in ("NOUN", "VERB", "ADJ", "ADV")
        and t.is_alpha
        and not t.is_stop
        and len(t.text) >= 2
    ]
    for i in range(len(content_tokens) - 1):
        bigram = f"{content_tokens[i]} {content_tokens[i+1]}"
        terms["n2"].add(bigram)

    return terms


def load_anime_ids(conn, min_reviews):
    """Load anime IDs that have enough reviews, with review counts."""
    cur = conn.cursor()
    cur.execute("""
        SELECT anime_id, COUNT(*) as cnt
        FROM anime_review
        WHERE review_text IS NOT NULL AND length(review_text) > 50
        GROUP BY anime_id
        HAVING COUNT(*) >= %s
        ORDER BY anime_id
    """, (min_reviews,))
    result = cur.fetchall()
    cur.close()
    return result


def load_reviews_for_anime(conn, anime_ids):
    """Load review texts for a specific set of anime IDs.

    Returns dict[anime_id] -> list[str].
    """
    cur = conn.cursor()
    cur.execute("""
        SELECT anime_id, review_text
        FROM anime_review
        WHERE anime_id = ANY(%s)
          AND review_text IS NOT NULL AND length(review_text) > 50
        ORDER BY anime_id
    """, (anime_ids,))
    reviews = defaultdict(list)
    for anime_id, text in cur:
        reviews[anime_id].append(text)
    cur.close()
    return reviews


def compute_salience(anime_term_counts, corpus_doc_freq, num_anime, term_types):
    """Compute salience scores for all terms.

    Uses Gaussian-weighted TF-IDF for n1, n2, np terms (Whitman 2002, Eq. 2):
      s(t|M) = P(t|M) * exp(-(log(f_d) - mu)^2 / (2 * sigma^2))

    Uses standard TF-IDF for adjectives (Whitman 2002, Section 5.4):
      s(t|M) = P(t|M) / P(t|corpus)
    POS filtering already removes noise from adjectives, so Gaussian
    downweighting hurts more than it helps (63% vs 68% accuracy in Whitman).

    Returns dict[term] -> max salience score across all anime
    """
    mu = GAUSSIAN_MU
    sigma = GAUSSIAN_SIGMA

    term_salience = {}
    term_anime_count = defaultdict(int)  # how many anime this term is salient for

    for anime_id, term_counts in anime_term_counts.items():
        num_reviews = term_counts["__total_reviews__"]
        if num_reviews == 0:
            continue

        for term, count in term_counts.items():
            if term == "__total_reviews__":
                continue

            # P(t|M) = docs containing term / total docs for this anime
            p_t_m = count / num_reviews

            doc_freq = corpus_doc_freq.get(term, 1)
            if doc_freq <= 0:
                continue

            ttype = term_types.get(term, "n1")
            if ttype == "adj":
                # Standard TF-IDF for adjectives (Whitman 2002 §5.4)
                p_t_global = doc_freq / num_anime
                salience = p_t_m / p_t_global if p_t_global > 0 else 0
            else:
                # Gaussian-weighted TF-IDF for n1, n2, np
                # Peaks at f_d = e^mu. With mu=6, peak at ~403 anime.
                log_df = math.log(doc_freq)
                gaussian_weight = math.exp(-((log_df - mu) ** 2) / (2 * sigma**2))
                salience = p_t_m * gaussian_weight

            # Track max salience for this term
            if salience > 0.01:  # minimum threshold
                term_anime_count[term] += 1
                if term not in term_salience or salience > term_salience[term]:
                    term_salience[term] = salience

    return term_salience, term_anime_count


def main():
    parser = argparse.ArgumentParser(description="Phase 1: Statistical term discovery")
    parser.add_argument(
        "--output", default="candidates.json", help="Output file for candidate terms"
    )
    parser.add_argument(
        "--min-anime",
        type=int,
        default=MIN_ANIME_SALIENCE,
        help="Min anime a term must be salient for",
    )
    parser.add_argument(
        "--spacy-model", default="en_core_web_sm", help="spaCy model to use"
    )
    parser.add_argument(
        "--batch-size", type=int, default=2000, help="spaCy pipe batch size"
    )
    parser.add_argument(
        "--workers", type=int, default=1, help="Number of spaCy worker processes"
    )
    parser.add_argument(
        "--chunk-size", type=int, default=500, help="Number of anime to process per chunk"
    )
    args = parser.parse_args()

    print("[phase1] Loading spaCy model...")
    nlp = spacy.load(args.spacy_model, disable=["ner"])
    nlp.max_length = 200_000

    print("[phase1] Connecting to Postgres...")
    try:
        conn = connect()
    except Exception as e:
        print(f"[phase1] FATAL: Could not connect to Postgres: {e}")
        sys.exit(1)

    print("[phase1] Loading anime IDs...")
    try:
        anime_review_counts = load_anime_ids(conn, MIN_REVIEWS_PER_ANIME)
    except Exception as e:
        print(f"[phase1] FATAL: Could not load anime IDs: {e}")
        sys.exit(1)

    num_anime = len(anime_review_counts)
    total_reviews = sum(cnt for _, cnt in anime_review_counts)
    all_anime_ids = [aid for aid, _ in anime_review_counts]
    review_count_map = {aid: cnt for aid, cnt in anime_review_counts}
    print(f"[phase1] {num_anime} anime, {total_reviews} reviews")
    print(f"[phase1] Baseline RSS: {get_mem_mb():.0f}MB (spaCy model + startup)")

    # Per-anime term frequency: anime_id -> {term -> count_of_reviews_containing_it}
    anime_term_counts = {}
    # Corpus-wide document frequency: term -> number of anime whose reviews contain it
    corpus_doc_freq = Counter()
    # Track term types
    term_types = {}

    # Process in chunks to limit memory usage
    chunks = [
        all_anime_ids[i : i + args.chunk_size]
        for i in range(0, len(all_anime_ids), args.chunk_size)
    ]

    errors = 0
    reviews_processed = 0
    progress = tqdm(total=total_reviews, desc="[phase1] NLP extraction")

    for chunk_idx, chunk_ids in enumerate(chunks):
        # Load reviews for this chunk only
        try:
            chunk_reviews = load_reviews_for_anime(conn, chunk_ids)
        except Exception as e:
            print(f"\n[phase1] ERROR loading chunk {chunk_idx}: {e}")
            continue

        # Initialize term counts for this chunk's anime
        for anime_id in chunk_ids:
            if anime_id in chunk_reviews:
                anime_term_counts[anime_id] = Counter()
                anime_term_counts[anime_id]["__total_reviews__"] = len(chunk_reviews[anime_id])

        # Flatten reviews for this chunk
        flat_texts = []
        flat_anime_ids = []
        for anime_id in chunk_ids:
            if anime_id in chunk_reviews:
                for text in chunk_reviews[anime_id]:
                    flat_texts.append(text)
                    flat_anime_ids.append(anime_id)

        if not flat_texts:
            continue

        # Process with spaCy — single-process to avoid pickle overhead
        if args.workers <= 1:
            docs = nlp.pipe(flat_texts, batch_size=args.batch_size)
        else:
            docs = nlp.pipe(flat_texts, batch_size=args.batch_size, n_process=args.workers)

        for i, doc in enumerate(docs):
            anime_id = flat_anime_ids[i]
            try:
                review_terms = extract_terms_from_doc(doc)
            except Exception as e:
                errors += 1
                if errors <= 10:
                    print(f"\n[phase1] WARNING: Failed to extract terms for anime_id={anime_id}: {e}")
                elif errors == 11:
                    print("[phase1] WARNING: Suppressing further extraction errors...")
                progress.update(1)
                reviews_processed += 1
                continue

            # Record term types (adj takes priority over n1 for adjectives)
            for ttype, terms in review_terms.items():
                for term in terms:
                    if term not in term_types:
                        term_types[term] = ttype

            # Count each term once per review
            all_terms_in_review = set()
            for terms in review_terms.values():
                all_terms_in_review.update(terms)
            for term in all_terms_in_review:
                anime_term_counts[anime_id][term] += 1

            progress.update(1)
            reviews_processed += 1

        # Free chunk memory before top-N cap
        del flat_texts, flat_anime_ids, chunk_reviews

        # Apply top-N cap immediately per chunk to prevent unbounded growth.
        # Without this, each anime accumulates ~50k+ bigrams/NPs that stay
        # in memory across all chunks. Capping here keeps only ~11k terms/anime.
        # (Whitman 2002, Section 5.1: n1=1000, n2=5000, np=5000, adj=50)
        for anime_id in chunk_ids:
            if anime_id not in anime_term_counts:
                continue
            tc = anime_term_counts[anime_id]
            num_reviews = tc["__total_reviews__"]
            if num_reviews == 0:
                continue
            by_type = defaultdict(list)
            for term, count in tc.items():
                if term == "__total_reviews__":
                    continue
                ttype = term_types.get(term, "n1")
                by_type[ttype].append((term, count))
            terms_to_remove = []
            for ttype, term_list in by_type.items():
                cap = TOP_N_PER_ANIME.get(ttype, 5000)
                if len(term_list) > cap:
                    term_list.sort(key=lambda x: -x[1])
                    for term, _ in term_list[cap:]:
                        terms_to_remove.append(term)
            for term in terms_to_remove:
                del tc[term]

            # Increment corpus_doc_freq for surviving terms
            for term in tc:
                if term != "__total_reviews__":
                    corpus_doc_freq[term] += 1

        # Prune term_types: only keep terms that survived the cap.
        # Uncapped bigrams/NPs balloon this to ~1M+ entries per chunk otherwise.
        # Safe because if a pruned term reappears in a later chunk, it gets re-added.
        term_types = {t: tt for t, tt in term_types.items() if t in corpus_doc_freq}

        gc.collect()

        mem = get_mem_mb()
        vocab_size = len(nlp.vocab)
        tt_size = len(term_types)
        cdf_size = len(corpus_doc_freq)
        atc_terms = sum(len(tc) for tc in anime_term_counts.values())
        tqdm.write(
            f"[phase1] chunk {chunk_idx+1}/{len(chunks)} done | "
            f"RSS={mem:.0f}MB | vocab={vocab_size} | "
            f"term_types={tt_size} | corpus_df={cdf_size} | "
            f"anime_term_counts entries={atc_terms}"
        )

    progress.close()
    conn.close()

    if errors > 0:
        print(f"[phase1] Completed with {errors} failed reviews (skipped)")
    print(f"[phase1] Processed {reviews_processed} reviews")

    print(f"[phase1] Unique terms discovered: {len(corpus_doc_freq)}")
    print(
        f"[phase1]   Adjectives: {sum(1 for t, tt in term_types.items() if tt == 'adj')}"
    )
    print(
        f"[phase1]   Unigrams: {sum(1 for t, tt in term_types.items() if tt == 'n1')}"
    )
    print(
        f"[phase1]   Bigrams: {sum(1 for t, tt in term_types.items() if tt == 'n2')}"
    )
    print(
        f"[phase1]   Noun phrases: {sum(1 for t, tt in term_types.items() if tt == 'np')}"
    )

    # Print document frequency distribution to help tune μ/σ
    # Whitman (2002) §5.1: μ=6 peaks at e^6≈403 documents. Adjust μ so
    # the peak falls in the "moderately common" range for your corpus.
    df_values = sorted(corpus_doc_freq.values())
    percentiles = [10, 25, 50, 75, 90, 95, 99]
    print("[phase1] Document frequency distribution (anime containing term):")
    for p in percentiles:
        idx = int(len(df_values) * p / 100)
        val = df_values[min(idx, len(df_values) - 1)]
        print(f"  p{p:2d}: {val} anime (log={math.log(max(val,1)):.1f})")
    print(f"  max: {df_values[-1]} anime (log={math.log(df_values[-1]):.1f})")
    print(f"  Gaussian peak at: e^{GAUSSIAN_MU:.1f} = {math.exp(GAUSSIAN_MU):.0f} anime")

    # Compute salience scores (Gaussian for n1/n2/np, standard TF-IDF for adj)
    print("[phase1] Computing salience scores...")
    term_salience, term_anime_count = compute_salience(
        anime_term_counts, corpus_doc_freq, num_anime, term_types
    )

    # Filter: term must be salient for at least N anime
    candidates = []
    for term, salience in sorted(term_salience.items(), key=lambda x: -x[1]):
        if term_anime_count[term] >= args.min_anime:
            candidates.append(
                {
                    "term": term,
                    "type": term_types.get(term, "n1"),
                    "salience": round(salience, 4),
                    "anime_count": term_anime_count[term],
                    "doc_freq": corpus_doc_freq[term],
                    "doc_pct": round(corpus_doc_freq[term] / num_anime, 4),
                }
            )

    print(f"[phase1] Candidates after filtering (>= {args.min_anime} anime): {len(candidates)}")

    # Print top terms by type
    for ttype in ["adj", "n1", "n2", "np"]:
        type_terms = [c for c in candidates if c["type"] == ttype][:20]
        print(f"\n[phase1] Top {ttype} terms:")
        for c in type_terms:
            print(
                f"  {c['term']:30s}  salience={c['salience']:.4f}  "
                f"anime={c['anime_count']}  doc_freq={c['doc_freq']}"
            )

    output = {
        "meta": {
            "num_anime": num_anime,
            "total_reviews": total_reviews,
            "total_unique_terms": len(corpus_doc_freq),
            "candidates_after_filter": len(candidates),
            "gaussian_mu": GAUSSIAN_MU,
            "gaussian_sigma": GAUSSIAN_SIGMA,
            "min_anime_salience": args.min_anime,
        },
        "candidates": candidates,
    }

    with open(args.output, "w") as f:
        json.dump(output, f, indent=2)

    print(f"\n[phase1] Wrote {len(candidates)} candidates to {args.output}")


if __name__ == "__main__":
    main()
