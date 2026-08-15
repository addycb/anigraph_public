-- Descriptive term list (element 660 from US 2008/0256042 A1)
-- Each term has a bucket assignment and metadata from the curation process.

CREATE TABLE IF NOT EXISTS descriptive_term (
    id SERIAL PRIMARY KEY,
    term VARCHAR(100) NOT NULL UNIQUE,
    term_type VARCHAR(10) NOT NULL CHECK (term_type IN ('adj', 'n1', 'n2', 'np')),
    bucket VARCHAR(30) NOT NULL,
    synonym_group VARCHAR(100),
    corpus_doc_freq INTEGER NOT NULL DEFAULT 0,
    corpus_doc_pct REAL NOT NULL DEFAULT 0,
    salience_score REAL NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_descriptive_term_bucket ON descriptive_term(bucket);

-- Description vectors: one row per anime, stores the full vector as JSONB
-- and a float array for similarity computation.
CREATE TABLE IF NOT EXISTS description_vector (
    anime_id INTEGER PRIMARY KEY REFERENCES anime(id) ON DELETE CASCADE,
    vector JSONB NOT NULL,           -- {"dark": 0.45, "comedic": 0.82, ...}
    review_count INTEGER NOT NULL,
    updated_at TIMESTAMPTZ DEFAULT NOW()
);
