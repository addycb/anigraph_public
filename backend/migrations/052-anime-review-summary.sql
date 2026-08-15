-- Synthesized review summary, one row per anime. Populated by
-- backend/cmd/summarize-reviews, consumed by every LLM feature that
-- needs to argue about an anime from real reviewer signal — not just
-- the daily rabbit hole.
--
-- Design choices worth noting:
--   - All structured fields are JSONB arrays (loved/criticized/etc.)
--     not text blobs, so callers can pick a subset for token budgets.
--   - consensus is a single 2–3 sentence prose paragraph; useful when
--     the agent wants a quick TLDR rather than the structured form.
--   - generated_at + model lets us re-run with a better/cheaper model
--     later without losing track of which rows are stale.

CREATE TABLE IF NOT EXISTS anime_review_summary (
    anime_id        INTEGER     PRIMARY KEY REFERENCES anime(id) ON DELETE CASCADE,
    loved           JSONB       NOT NULL DEFAULT '[]'::jsonb,    -- ["the 12-ep pacing", "Yoko Kanno's score wires the show", ...]
    criticized      JSONB       NOT NULL DEFAULT '[]'::jsonb,
    adjectives      JSONB       NOT NULL DEFAULT '[]'::jsonb,    -- ["meditative","claustrophobic"]
    compared_to     JSONB       NOT NULL DEFAULT '[]'::jsonb,    -- ["Mushishi","Texhnolyze"] — reviewers' name-drops
    consensus       TEXT,                                          -- 2–3 sentence prose
    n_reviews_used  INTEGER     NOT NULL DEFAULT 0,
    model           TEXT        NOT NULL,
    generated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_anime_review_summary_generated_at
    ON anime_review_summary (generated_at);
