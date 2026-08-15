CREATE TABLE IF NOT EXISTS anime_review (
    id SERIAL PRIMARY KEY,
    anime_id INTEGER NOT NULL REFERENCES anime(id) ON DELETE CASCADE,
    source VARCHAR(10) NOT NULL,
    source_review_id INTEGER NOT NULL,
    reviewer_name VARCHAR(200),
    summary TEXT,
    review_text TEXT,
    score SMALLINT,
    review_date TIMESTAMPTZ,
    tags TEXT[],
    created_at TIMESTAMPTZ DEFAULT NOW(),
    UNIQUE (source, source_review_id)
);

CREATE INDEX IF NOT EXISTS idx_anime_review_anime_id ON anime_review(anime_id);
