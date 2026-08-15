"""
Phase 2: LLM Curation

Takes the candidate term list from Phase 1 and uses an LLM to:
  1. Filter out non-descriptive terms (character names, plot-specific terms,
     grammatical artifacts)
  2. Assign each term to a bucket (mood, tone, style, theme, pacing,
     narrative_structure, evaluation, comparison, genre_marker)
  3. Flag synonym clusters (without merging)
  4. Identify obvious gaps

Writes the curated term list to the descriptive_term table in Postgres.

Usage:
  python phase2_curate.py [--input candidates.json] [--output curated.json]
                          [--batch-size 150] [--dry-run]
"""

import argparse
import json
import sys
import time

from openai import OpenAI
from tqdm import tqdm

from config import BUCKETS, OPENAI_API_KEY, OPENAI_MODEL, TARGET_TERMS
from db import connect, upsert_terms

SYSTEM_PROMPT = f"""You are an expert anime critic and NLP specialist. You are curating a list of descriptive terms extracted from anime review text for use in a cultural metadata system (similar to the Echo Nest music genome project).

Your task: Given a batch of candidate terms with their statistical properties, you must:

1. KEEP terms that are genuinely descriptive of anime characteristics (mood, tone, visual style, themes, pacing, narrative structure, quality evaluation).

2. REMOVE terms that are:
   - Character or show names (proper nouns: "sailor moon", "code geass", "dragon ball")
   - Generic English words with no descriptive value ("thing", "way", "lot")
   - Plot-specific terms that only apply to a handful of anime
   - Grammatical artifacts from NLP extraction errors
   - Non-English, non-Japanese words (Spanish, Portuguese, etc.: "não", "está", "español", "animação"). KEEP Japanese loanwords and romaji that are standard anime community vocabulary (sakuga, tsundere, yandere, moe, iyashikei, nakige, chuunibyou, etc.)
   - Meta-discussion terms about the review/medium itself rather than the anime's qualities ("review", "score", "rating", "episode", "season", "movie", "show", "anime", "series", "viewer", "watch", "recommend")
   - Filler-word bigrams that are syntactic accidents, not semantic units ("movie actually", "think series", "know want", "get pretty", "thing notice")
   - Genre taxonomy labels that duplicate structured data already in the database. Remove: shounen, shoujo, seinen, josei, isekai, mecha, ecchi, harem, hentai, yaoi, yuri, mahou shoujo, sports, romance, comedy, action, horror, fantasy, sci-fi, slice of life, and similar. KEEP genre-adjacent descriptive terms that aren't in standard genre taxonomies (e.g. "slow burn", "power fantasy", "sakuga", "tournament arc", "world building", "coming of age")

3. ASSIGN each kept term to exactly one bucket from this list:
   {json.dumps(BUCKETS)}

   Bucket definitions:
   - mood: emotional atmosphere / viewer feeling (dark, uplifting, melancholic, tense)
   - tone: narrative register / seriousness (comedic, satirical, gritty, lighthearted)
   - style: visual/auditory/artistic presentation (colorful, minimalist, fluid, sakuga)
   - theme: subject matter / concepts explored (philosophical, political, romantic, existential)
   - pacing: tempo and rhythm of storytelling (slow, fast, rushed, episodic)
   - narrative_structure: storytelling techniques (nonlinear, foreshadowing, twist, arc)
   - evaluation: quality judgments (masterpiece, mid, peak, mediocre, overrated)
   - comparison: terms used for relative positioning (unique, generic, derivative, innovative)
   - genre_marker: genre-adjacent descriptive terms NOT in standard taxonomies (slow burn, power fantasy, iyashikei, nakige, chuunibyou, sakuga, tournament arc)

4. FLAG synonym clusters: group terms that describe essentially the same concept.
   Do NOT merge them — just note which terms are synonyms. Each synonym stays as its own entry.

Respond with a JSON object: {{"terms": [...]}} where each element is:
{{
  "term": "the term",
  "keep": true/false,
  "bucket": "bucket_name" (only if keep=true),
  "synonym_group": "group_label" (optional, e.g. "darkness" for dark/gloomy/bleak)
}}

Be generous with keeping anime-community jargon (kino, mid, peak, based, goated, sakuga, iyashikei, nakige, chuunibyou) — these are highly discriminative in the anime domain.
"""


def curate_batch(client, terms_batch):
    """Send a batch of candidate terms to the LLM for curation."""
    user_msg = json.dumps(
        [
            {
                "term": t["term"],
                "type": t["type"],
                "salience": t["salience"],
                "anime_count": t["anime_count"],
            }
            for t in terms_batch
        ],
        indent=2,
    )

    resp = client.chat.completions.create(
        model=OPENAI_MODEL,
        messages=[
            {"role": "system", "content": SYSTEM_PROMPT},
            {"role": "user", "content": user_msg},
        ],
        response_format={"type": "json_object"},
        temperature=0.1,
    )

    content = resp.choices[0].message.content
    result = json.loads(content)
    # Handle both {"terms": [...]} and direct [...] formats
    if isinstance(result, dict):
        result = result.get("terms", result.get("results", []))
    return result


def main():
    parser = argparse.ArgumentParser(description="Phase 2: LLM curation of candidate terms")
    parser.add_argument(
        "--input", default="candidates.json", help="Input from Phase 1"
    )
    parser.add_argument(
        "--output", default="curated.json", help="Output curated term list"
    )
    parser.add_argument(
        "--batch-size", type=int, default=150, help="Terms per LLM batch"
    )
    parser.add_argument(
        "--dry-run", action="store_true", help="Don't write to database"
    )
    args = parser.parse_args()

    with open(args.input) as f:
        data = json.load(f)
    candidates = data["candidates"]
    meta = data["meta"]
    print(f"[phase2] Loaded {len(candidates)} candidates from {args.input}")
    print(f"[phase2] Corpus: {meta['num_anime']} anime, {meta['total_reviews']} reviews")

    if not OPENAI_API_KEY:
        print("[phase2] ERROR: OPENAI_API_KEY not set")
        sys.exit(1)

    client = OpenAI(api_key=OPENAI_API_KEY)

    # Process in batches
    all_curated = []
    batches = [
        candidates[i : i + args.batch_size]
        for i in range(0, len(candidates), args.batch_size)
    ]

    for i, batch in enumerate(tqdm(batches, desc="[phase2] LLM curation")):
        results = None
        backoff = 2
        for attempt in range(3):
            try:
                results = curate_batch(client, batch)
                break
            except Exception as e:
                print(f"[phase2] ERROR batch {i} (attempt {attempt + 1}/3): {e}")
                if attempt < 2:
                    time.sleep(backoff)
                    backoff *= 2
        if results is None:
            print(f"[phase2] SKIP batch {i}: all retries failed")
            continue

        # Merge LLM results with statistical data
        term_lookup = {t["term"]: t for t in batch}
        valid_buckets = set(BUCKETS)
        for r in results:
            term = r.get("term", "")
            if not r.get("keep", False) or term not in term_lookup:
                continue
            bucket = r.get("bucket", "evaluation")
            if bucket not in valid_buckets:
                bucket = "evaluation"
            stats = term_lookup[term]
            all_curated.append(
                {
                    "term": term,
                    "type": stats["type"],
                    "bucket": bucket,
                    "synonym_group": r.get("synonym_group"),
                    "salience": stats["salience"],
                    "anime_count": stats["anime_count"],
                    "doc_freq": stats["doc_freq"],
                    "doc_pct": stats["doc_pct"],
                }
            )
        time.sleep(1)  # rate limit courtesy

    print(f"\n[phase2] LLM kept {len(all_curated)} terms")

    # Report bucket distribution
    bucket_counts = {}
    for t in all_curated:
        b = t["bucket"]
        bucket_counts[b] = bucket_counts.get(b, 0) + 1
    print("[phase2] Bucket distribution:")
    for b in BUCKETS:
        print(f"  {b:25s} {bucket_counts.get(b, 0)}")

    # Trim per type by salience. Adjective salience (1-600+) and Gaussian
    # salience (0.01-1.0) are on incomparable scales (Whitman §5.4), so we
    # trim within each scoring pool independently, then combine.
    if len(all_curated) > TARGET_TERMS:
        print(f"[phase2] Trimming from {len(all_curated)} to ~{TARGET_TERMS} per-type...")
        by_type = {}
        for t in all_curated:
            by_type.setdefault(t["type"], []).append(t)

        # Allocate slots proportionally to how many LLM-approved terms each type has
        active_types = sorted(by_type.keys())
        total_kept = sum(len(v) for v in by_type.values())
        trimmed = []
        allocated = 0
        for ttype in active_types:
            type_terms = by_type[ttype]
            share = max(MIN_BUCKET_SIZE, int(TARGET_TERMS * len(type_terms) / total_kept))
            cap = min(share, len(type_terms))
            type_terms.sort(key=lambda x: -x["salience"])
            trimmed.extend(type_terms[:cap])
            allocated += cap
            print(f"  {ttype:5s}: {len(type_terms):>5} survived LLM -> kept top {cap}")

        all_curated = trimmed
        print(f"[phase2] After per-type trim: {len(all_curated)} terms")

    # Write output JSON
    output = {
        "meta": {**meta, "curated_count": len(all_curated)},
        "terms": all_curated,
    }
    with open(args.output, "w") as f:
        json.dump(output, f, indent=2)
    print(f"[phase2] Wrote {len(all_curated)} terms to {args.output}")

    # Write to Postgres
    if not args.dry_run:
        print("[phase2] Writing to descriptive_term table...")
        conn = connect()
        upsert_terms(conn, all_curated)
        conn.close()
        print(f"[phase2] Inserted {len(all_curated)} terms into descriptive_term")
    else:
        print("[phase2] Dry run — skipped database write")


if __name__ == "__main__":
    main()
