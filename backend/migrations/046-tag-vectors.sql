-- Phase 1: materialized tag-vector features for the re-ranker.
-- Per-anime and per-AniList-user L2-normalized tag vectors stored as JSONB
-- {tag_id: weight}. Built by pipeline/recsys/build_tag_vectors.py.

CREATE TABLE IF NOT EXISTS anime_tag_vector (
    anime_id INTEGER PRIMARY KEY REFERENCES anime(id) ON DELETE CASCADE,
    tag_vec JSONB NOT NULL,
    updated_at TIMESTAMP WITHOUT TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS user_tag_profile (
    anilist_user_id INTEGER PRIMARY KEY REFERENCES anilist_users(anilist_user_id) ON DELETE CASCADE,
    tag_vec JSONB NOT NULL,
    scored_entries INTEGER NOT NULL,
    updated_at TIMESTAMP WITHOUT TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_user_tag_profile_updated_at
    ON user_tag_profile(updated_at DESC);
