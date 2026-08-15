-- Track when we last got a definitive answer from AniList about an anime's
-- studios — either real edges, empty edges, or a 404. Without this, the
-- recover_studios job re-targets the same ~4,500 anime that AniList has no
-- studio data for on every run, never converging.

ALTER TABLE anime
    ADD COLUMN IF NOT EXISTS studios_checked_at timestamp with time zone;

CREATE INDEX IF NOT EXISTS idx_anime_studios_checked_at
    ON anime (studios_checked_at)
    WHERE studios_checked_at IS NOT NULL;
