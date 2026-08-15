-- Tables for the "Daily Rabbit Hole" feature: an LLM-curated reel where
-- 4–6 sakuga clips play in sequence to support a thesis the agent
-- commits to before picking anything.
--
-- Owned by `backend/internal/daily/` (see that package's README). Tables:
--   sakugabooru_local   — per-clip cache; local_path is NULL once GC'd,
--                         vlm_caption/vlm_motion_tags are permanent so
--                         a future re-pick never re-pays the VLM cost.
--   daily_hook_cache    — pre-computed daily seeds (anniversaries,
--                         staff birthdays, debuts, trending, …) handed
--                         to the agent via the get_daily_hooks tool.
--   daily_artifact      — the published artifact for a given day; one
--                         row per (date, kind), payload carries the
--                         full structured form (thesis, picks, trace).

CREATE TABLE IF NOT EXISTS sakugabooru_local (
    post_id          INTEGER      PRIMARY KEY REFERENCES sakugabooru_post(post_id) ON DELETE CASCADE,
    local_path       TEXT,                                  -- NULL once GC'd
    duration_ms      INTEGER,
    width            INTEGER,
    height           INTEGER,
    fps              REAL,
    vlm_caption      TEXT,                                  -- permanent once set
    vlm_motion_tags  TEXT[],
    vlm_model        TEXT,
    downloaded_at    TIMESTAMPTZ,                           -- NULL once GC'd
    captioned_at     TIMESTAMPTZ,
    last_used_at     TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_sakugabooru_local_path
    ON sakugabooru_local (local_path)
    WHERE local_path IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_sakugabooru_local_captioned
    ON sakugabooru_local (captioned_at)
    WHERE vlm_caption IS NOT NULL;

CREATE TABLE IF NOT EXISTS daily_hook_cache (
    date     DATE  NOT NULL,
    kind     TEXT  NOT NULL,                                -- 'anniversary' | 'staff_birthday' | 'debut' | 'recently_completed' | 'trending' | 'neglected_anniversary'
    payload  JSONB NOT NULL,
    PRIMARY KEY (date, kind)
);

CREATE TABLE IF NOT EXISTS daily_artifact (
    date         DATE        NOT NULL,
    kind         TEXT        NOT NULL DEFAULT 'rabbit_hole',
    payload      JSONB       NOT NULL,                      -- {title, audience, thesis, picks[], trace}
    reel_path    TEXT        NOT NULL,                      -- e.g. /daily/2026-05-19.mp4
    poster_path  TEXT        NOT NULL,                      -- e.g. /daily/2026-05-19.jpg
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (date, kind)
);
