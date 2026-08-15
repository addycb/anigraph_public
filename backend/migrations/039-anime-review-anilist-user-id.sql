ALTER TABLE anime_review
    ADD COLUMN IF NOT EXISTS anilist_user_id INTEGER;

CREATE INDEX IF NOT EXISTS idx_anime_review_anilist_user_id
    ON anime_review(anilist_user_id)
    WHERE anilist_user_id IS NOT NULL;
