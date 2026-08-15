-- AI-generated show synopses, one row per anime. Populated by
-- backend/cmd/synopsize (and the admin endpoint POST /api/admin/synopsize).
-- Built by combining base metadata (title, format, genres, source
-- synopsis) with the cached anime_review_summary so the copy reflects
-- real reviewer signal, not just the catalog blurb.
--
-- Three length tiers are stored so callers pick the right one for the
-- surface: hook (one-line tagline), card (grid blurb), page (full
-- synopsis). generated_at + model lets us re-run with a better/cheaper
-- model later without losing track of which rows are stale.

CREATE TABLE IF NOT EXISTS anime_synopsis (
    anime_id        INTEGER     PRIMARY KEY REFERENCES anime(id) ON DELETE CASCADE,
    hook            TEXT        NOT NULL DEFAULT '',  -- 1 sentence, ~15-22 words
    card            TEXT        NOT NULL DEFAULT '',  -- ~50-70 words, grid blurb
    page            TEXT        NOT NULL DEFAULT '',  -- ~150-220 words, full synopsis
    used_reviews    BOOLEAN     NOT NULL DEFAULT FALSE, -- whether review signal was available
    model           TEXT        NOT NULL,
    generated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_anime_synopsis_generated_at
    ON anime_synopsis (generated_at);
