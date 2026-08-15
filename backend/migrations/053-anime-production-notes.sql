-- Pre-extracted prose version of anime.wikipedia_production_html.
--
-- The HTML source can be hundreds of KB and most of that bulk is
-- navboxes / reference markup / cast tables / hidden infobox cells.
-- Doing the strip per-call would be wasteful (CPU + allocations) and
-- the byte-cap workaround silently lost meaningful sections (every
-- Eva-sized article has its Production section past 32 KB of intro).
--
-- This table holds the parsed result: clean prose with section
-- headings preserved as markdown-ish "## Heading" lines, with
-- Plot/Synopsis/Cast sections elided because the synopsis column
-- already covers them. Populated by cmd/extract-production-notes;
-- consumed by daily.tools.fetchProductionNotes.
--
-- Re-run the extractor when wikipedia_production_html refreshes; the
-- extracted_at column lets you skip already-fresh rows.

CREATE TABLE IF NOT EXISTS anime_production_notes (
    anime_id            INTEGER     PRIMARY KEY REFERENCES anime(id) ON DELETE CASCADE,
    text                TEXT        NOT NULL,
    n_sections          INTEGER     NOT NULL DEFAULT 0,
    source_html_length  INTEGER     NOT NULL DEFAULT 0,
    extracted_at        TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_anime_production_notes_extracted_at
    ON anime_production_notes (extracted_at);
