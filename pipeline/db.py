"""
Shared database helpers for the pipeline.

Centralizes Postgres connection setup and common queries used across phases.
"""

import json
from collections import defaultdict

import psycopg2
import psycopg2.extras

from config import MIN_REVIEWS_PER_ANIME, POSTGRES


def connect():
    """Create a new Postgres connection using shared config."""
    return psycopg2.connect(**POSTGRES)


# ---------------------------------------------------------------------------
# Loaders
# ---------------------------------------------------------------------------


def load_reviews(conn, *, min_reviews=MIN_REVIEWS_PER_ANIME, server_side=True):
    """Load reviews grouped by anime_id.

    Returns dict[anime_id] -> list[str].

    Uses a server-side cursor by default to limit memory usage on large corpora.
    """
    if server_side:
        cur = conn.cursor(name="review_cursor")
        cur.itersize = 5000
    else:
        cur = conn.cursor()

    cur.execute("""
        SELECT anime_id, review_text
        FROM anime_review
        WHERE review_text IS NOT NULL AND length(review_text) > 50
        ORDER BY anime_id
    """)
    reviews = defaultdict(list)
    for anime_id, text in cur:
        reviews[anime_id].append(text)
    cur.close()

    # Filter anime with too few reviews
    return {
        aid: texts
        for aid, texts in reviews.items()
        if len(texts) >= min_reviews
    }


def load_term_list(cur):
    """Load the curated descriptive term list from Postgres.

    Returns list of dicts with keys: term, type, bucket.
    Used by phase3 for term matching.
    """
    cur.execute("SELECT term, term_type, bucket FROM descriptive_term ORDER BY id")
    return [
        {"term": term, "type": term_type, "bucket": bucket}
        for term, term_type, bucket in cur.fetchall()
    ]


def load_terms(cur):
    """Load all curated terms with full metadata.

    Returns dict[term] -> {id, term, type, bucket, synonym_group}.
    Used by phase4 for axis discovery.
    """
    cur.execute(
        "SELECT id, term, term_type, bucket, synonym_group FROM descriptive_term ORDER BY id"
    )
    terms = {}
    for row in cur.fetchall():
        terms[row[1]] = {
            "id": row[0],
            "term": row[1],
            "type": row[2],
            "bucket": row[3],
            "synonym_group": row[4],
        }
    return terms


def load_description_vectors(cur):
    """Load raw description vectors.

    Returns dict[anime_id] -> {vector: dict, review_count: int}.
    """
    cur.execute("SELECT anime_id, vector, review_count FROM description_vector")
    vectors = {}
    for anime_id, vector_json, review_count in cur.fetchall():
        v = vector_json if isinstance(vector_json, dict) else json.loads(vector_json)
        vectors[anime_id] = {"vector": v, "review_count": review_count}
    return vectors


# ---------------------------------------------------------------------------
# Writers
# ---------------------------------------------------------------------------


def upsert_terms(conn, terms):
    """Delete + upsert curated terms into descriptive_term.

    Args:
        terms: list of dicts with keys: term, type, bucket, synonym_group,
               doc_freq, doc_pct, salience
    """
    cur = conn.cursor()
    cur.execute("DELETE FROM descriptive_term")
    for t in terms:
        cur.execute(
            """
            INSERT INTO descriptive_term
                (term, term_type, bucket, synonym_group,
                 corpus_doc_freq, corpus_doc_pct, salience_score)
            VALUES (%s, %s, %s, %s, %s, %s, %s)
            ON CONFLICT (term) DO UPDATE SET
                term_type = EXCLUDED.term_type,
                bucket = EXCLUDED.bucket,
                synonym_group = EXCLUDED.synonym_group,
                corpus_doc_freq = EXCLUDED.corpus_doc_freq,
                corpus_doc_pct = EXCLUDED.corpus_doc_pct,
                salience_score = EXCLUDED.salience_score
            """,
            (
                t["term"],
                t["type"],
                t["bucket"],
                t.get("synonym_group"),
                t["doc_freq"],
                t["doc_pct"],
                t["salience"],
            ),
        )
    conn.commit()
    cur.close()


def write_description_vectors(conn, vectors, batch_size=500, append=False):
    """Batch-insert description vectors.

    Args:
        vectors: dict[anime_id] -> {vector: dict, review_count: int}
        append: if False (default), deletes all existing rows first.
                if True, upserts without deleting (for chunked writes).
    """
    cur = conn.cursor()
    if not append:
        cur.execute("DELETE FROM description_vector")

    sql = """INSERT INTO description_vector (anime_id, vector, review_count, updated_at)
             VALUES (%s, %s, %s, NOW())
             ON CONFLICT (anime_id) DO UPDATE SET
                 vector = EXCLUDED.vector,
                 review_count = EXCLUDED.review_count,
                 updated_at = NOW()"""

    batch = []
    for anime_id, data in vectors.items():
        batch.append((anime_id, json.dumps(data["vector"]), data["review_count"]))
        if len(batch) >= batch_size:
            cur.executemany(sql, batch)
            conn.commit()
            batch = []
    if batch:
        cur.executemany(sql, batch)
        conn.commit()
    cur.close()


def write_axes(conn, axes, terms):
    """Delete + insert descriptive axes and their term mappings.

    Args:
        axes: list of axis dicts with keys: name, positive_label, negative_label,
              source, bucket, confidence, positive (set of terms), negative (set of terms)
        terms: dict[term] -> {id, ...} for resolving term_ids
    """
    cur = conn.cursor()
    cur.execute("DELETE FROM descriptive_axis_term")
    cur.execute("DELETE FROM descriptive_axis")
    conn.commit()

    for axis in axes:
        cur.execute(
            """
            INSERT INTO descriptive_axis (name, positive_label, negative_label, source, bucket, confidence)
            VALUES (%s, %s, %s, %s, %s, %s)
            RETURNING id
            """,
            (
                axis["name"],
                axis["positive_label"],
                axis["negative_label"],
                axis["source"],
                axis["bucket"],
                axis["confidence"],
            ),
        )
        axis_id = cur.fetchone()[0]

        for t in axis["positive"]:
            term_id = terms[t]["id"]
            cur.execute(
                "INSERT INTO descriptive_axis_term (axis_id, term_id, pole) VALUES (%s, %s, '+')",
                (axis_id, term_id),
            )
        for t in axis["negative"]:
            term_id = terms[t]["id"]
            cur.execute(
                "INSERT INTO descriptive_axis_term (axis_id, term_id, pole) VALUES (%s, %s, '-')",
                (axis_id, term_id),
            )

    conn.commit()
    cur.close()


def update_axis_vectors(conn, axis_vectors):
    """Batch-update axis_vector column on description_vector rows.

    Args:
        axis_vectors: dict[anime_id] -> {axis_name: score}
    """
    cur = conn.cursor()
    for anime_id, av in axis_vectors.items():
        cur.execute(
            "UPDATE description_vector SET axis_vector = %s WHERE anime_id = %s",
            (json.dumps(av), anime_id),
        )
    conn.commit()
    cur.close()
