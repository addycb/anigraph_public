-- 054-daily-artifact-status.sql
--
-- Adds a publish gate to daily_artifact.
--
-- The compute step (~16:00 UTC = 8am PST) writes rows with status='pending'.
-- The publish step (~17:00 UTC = 9am PST) flips today's pending row to
-- 'published'. The public /api/daily/today endpoint only returns
-- status='published' rows so the visible artifact swaps cleanly at 9am
-- regardless of how long the compute run took.
--
-- Backfill: any pre-existing rows are treated as published — they're
-- already historical, never want to hide them.

ALTER TABLE daily_artifact
    ADD COLUMN IF NOT EXISTS status TEXT NOT NULL DEFAULT 'published';

-- Make new rows default to pending going forward. Existing rows already
-- got 'published' from the ADD COLUMN above.
ALTER TABLE daily_artifact
    ALTER COLUMN status SET DEFAULT 'pending';

CREATE INDEX IF NOT EXISTS idx_daily_artifact_status_date
    ON daily_artifact (status, date DESC);
