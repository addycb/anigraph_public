-- Descriptive axes: bipolar parameter spaces from synant sets (Whitman W03-0613 Section 6-8)
-- Each axis has two poles (positive/negative) composed of curated terms.

CREATE TABLE IF NOT EXISTS descriptive_axis (
    id SERIAL PRIMARY KEY,
    name VARCHAR(100) NOT NULL,           -- human-readable: "dark - lighthearted"
    positive_label VARCHAR(50) NOT NULL,  -- "dark"
    negative_label VARCHAR(50) NOT NULL,  -- "lighthearted"
    source VARCHAR(20) NOT NULL
        CHECK (source IN ('wordnet', 'llm', 'manual')),
    bucket VARCHAR(30),                   -- inherited from dominant bucket of member terms
    confidence REAL DEFAULT 1.0,          -- wordnet=1.0, llm=0.8, manual=1.0
    created_at TIMESTAMPTZ DEFAULT NOW()
);

-- Junction table: maps terms to axis poles, allowing multiple terms per pole
CREATE TABLE IF NOT EXISTS descriptive_axis_term (
    axis_id INTEGER NOT NULL REFERENCES descriptive_axis(id) ON DELETE CASCADE,
    term_id INTEGER NOT NULL REFERENCES descriptive_term(id) ON DELETE CASCADE,
    pole VARCHAR(1) NOT NULL CHECK (pole IN ('+', '-')),
    PRIMARY KEY (axis_id, term_id)
);

CREATE INDEX IF NOT EXISTS idx_axis_term_axis ON descriptive_axis_term(axis_id);
CREATE INDEX IF NOT EXISTS idx_axis_term_term ON descriptive_axis_term(term_id);

-- Axis vector: per-anime vector of axis scores in [-1, +1]
-- Stored alongside the raw description vector for easy access.
ALTER TABLE description_vector ADD COLUMN IF NOT EXISTS axis_vector JSONB;
-- Example: {"dark-lighthearted": -0.72, "slow-fast": 0.35, ...}
