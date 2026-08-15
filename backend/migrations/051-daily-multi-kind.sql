-- Multi-kind support for the Daily Rabbit Hole feature.
--
-- The original 050 migration assumed every artifact was a video reel.
-- We're adding two more kinds (pair, path) that render to a static OG
-- card instead — they don't have a reel file, so reel_path needs to be
-- nullable.
--
-- We also add an index on (kind, date) for the rotation-policy query
-- ("how many of kind X in the last 7 days") which runs on every
-- artifact build.

ALTER TABLE daily_artifact ALTER COLUMN reel_path DROP NOT NULL;

CREATE INDEX IF NOT EXISTS idx_daily_artifact_kind_date
    ON daily_artifact (kind, date DESC);
