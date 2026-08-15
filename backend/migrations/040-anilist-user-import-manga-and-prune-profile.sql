ALTER TABLE anilist_users
    DROP COLUMN IF EXISTS site_url,
    DROP COLUMN IF EXISTS avatar_medium,
    DROP COLUMN IF EXISTS avatar_large,
    DROP COLUMN IF EXISTS created_at;

ALTER TABLE anilist_users
    ADD COLUMN IF NOT EXISTS manga_custom_lists JSONB,
    ADD COLUMN IF NOT EXISTS manga_section_order JSONB,
    ADD COLUMN IF NOT EXISTS manga_split_completed_section_by_format BOOLEAN,
    ADD COLUMN IF NOT EXISTS manga_advanced_scoring JSONB,
    ADD COLUMN IF NOT EXISTS manga_advanced_scoring_enabled BOOLEAN;

ALTER TABLE anilist_user_media
    ADD COLUMN IF NOT EXISTS media_type VARCHAR(16);

UPDATE anilist_user_media
SET media_type = 'ANIME'
WHERE media_type IS NULL;

ALTER TABLE anilist_user_media
    ALTER COLUMN media_type SET DEFAULT 'ANIME',
    ALTER COLUMN media_type SET NOT NULL;

DO $$
BEGIN
    IF EXISTS (
        SELECT 1
        FROM pg_constraint
        WHERE conrelid = 'anilist_user_media'::regclass
          AND conname = 'anilist_user_media_pkey'
    ) THEN
        ALTER TABLE anilist_user_media DROP CONSTRAINT anilist_user_media_pkey;
    END IF;

    ALTER TABLE anilist_user_media
        ADD CONSTRAINT anilist_user_media_pkey PRIMARY KEY (anilist_user_id, anilist_media_id, media_type);
EXCEPTION
    WHEN duplicate_table THEN
        NULL;
    WHEN duplicate_object THEN
        NULL;
END $$;

ALTER TABLE anilist_user_favorites
    ADD COLUMN IF NOT EXISTS media_type VARCHAR(16);

UPDATE anilist_user_favorites
SET media_type = 'ANIME'
WHERE media_type IS NULL;

ALTER TABLE anilist_user_favorites
    ALTER COLUMN media_type SET DEFAULT 'ANIME',
    ALTER COLUMN media_type SET NOT NULL;

DO $$
BEGIN
    IF EXISTS (
        SELECT 1
        FROM pg_constraint
        WHERE conrelid = 'anilist_user_favorites'::regclass
          AND conname = 'anilist_user_favorites_pkey'
    ) THEN
        ALTER TABLE anilist_user_favorites DROP CONSTRAINT anilist_user_favorites_pkey;
    END IF;

    ALTER TABLE anilist_user_favorites
        ADD CONSTRAINT anilist_user_favorites_pkey PRIMARY KEY (anilist_user_id, anilist_media_id, media_type);
EXCEPTION
    WHEN duplicate_table THEN
        NULL;
    WHEN duplicate_object THEN
        NULL;
END $$;
