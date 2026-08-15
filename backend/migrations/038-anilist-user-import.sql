CREATE TABLE IF NOT EXISTS anilist_users (
    anilist_user_id INTEGER PRIMARY KEY,
    name TEXT NOT NULL,
    site_url TEXT,
    avatar_medium TEXT,
    avatar_large TEXT,
    created_at INTEGER,
    updated_at INTEGER,
    score_format VARCHAR(32),
    row_order VARCHAR(32),
    anime_custom_lists JSONB,
    anime_section_order JSONB,
    anime_split_completed_section_by_format BOOLEAN,
    anime_advanced_scoring JSONB,
    anime_advanced_scoring_enabled BOOLEAN,
    last_scraped_at TIMESTAMP WITHOUT TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    raw_profile JSONB
);

CREATE TABLE IF NOT EXISTS anilist_user_media (
    anilist_user_id INTEGER NOT NULL REFERENCES anilist_users(anilist_user_id) ON DELETE CASCADE,
    anilist_media_id INTEGER NOT NULL,
    status VARCHAR(32),
    score_raw NUMERIC(8,2),
    score_normalized_100 NUMERIC(8,2),
    progress INTEGER,
    progress_volumes INTEGER,
    repeat_count INTEGER,
    priority INTEGER,
    private BOOLEAN NOT NULL DEFAULT FALSE,
    hidden_from_status_lists BOOLEAN NOT NULL DEFAULT FALSE,
    notes TEXT,
    started_at_year INTEGER,
    started_at_month INTEGER,
    started_at_day INTEGER,
    completed_at_year INTEGER,
    completed_at_month INTEGER,
    completed_at_day INTEGER,
    created_at INTEGER,
    updated_at INTEGER,
    list_name TEXT,
    is_custom_list BOOLEAN NOT NULL DEFAULT FALSE,
    is_split_completed_list BOOLEAN NOT NULL DEFAULT FALSE,
    custom_lists JSONB,
    advanced_scores JSONB,
    raw_entry JSONB,
    PRIMARY KEY (anilist_user_id, anilist_media_id)
);

CREATE INDEX IF NOT EXISTS idx_anilist_user_media_media_id
    ON anilist_user_media(anilist_media_id);

CREATE INDEX IF NOT EXISTS idx_anilist_user_media_updated_at
    ON anilist_user_media(updated_at DESC);

CREATE TABLE IF NOT EXISTS anilist_user_favorites (
    anilist_user_id INTEGER NOT NULL REFERENCES anilist_users(anilist_user_id) ON DELETE CASCADE,
    anilist_media_id INTEGER NOT NULL,
    position INTEGER NOT NULL,
    PRIMARY KEY (anilist_user_id, anilist_media_id)
);

CREATE INDEX IF NOT EXISTS idx_anilist_user_favorites_media_id
    ON anilist_user_favorites(anilist_media_id);

CREATE TABLE IF NOT EXISTS anilist_user_follows (
    src_user_id INTEGER NOT NULL REFERENCES anilist_users(anilist_user_id) ON DELETE CASCADE,
    dst_user_id INTEGER NOT NULL,
    edge_type VARCHAR(32) NOT NULL,
    position INTEGER,
    PRIMARY KEY (src_user_id, dst_user_id, edge_type),
    CONSTRAINT anilist_user_follows_edge_type_check CHECK (edge_type IN ('following'))
);

CREATE INDEX IF NOT EXISTS idx_anilist_user_follows_dst
    ON anilist_user_follows(dst_user_id);

CREATE TABLE IF NOT EXISTS anilist_user_reviews (
    anilist_review_id INTEGER PRIMARY KEY,
    anilist_user_id INTEGER NOT NULL REFERENCES anilist_users(anilist_user_id) ON DELETE CASCADE,
    anilist_media_id INTEGER,
    score INTEGER,
    rating INTEGER,
    rating_amount INTEGER,
    summary TEXT,
    created_at INTEGER,
    updated_at INTEGER,
    raw_review JSONB
);

CREATE INDEX IF NOT EXISTS idx_anilist_user_reviews_user
    ON anilist_user_reviews(anilist_user_id);

CREATE INDEX IF NOT EXISTS idx_anilist_user_reviews_media
    ON anilist_user_reviews(anilist_media_id);

CREATE TABLE IF NOT EXISTS anilist_user_import_state (
    anilist_user_id INTEGER PRIMARY KEY REFERENCES anilist_users(anilist_user_id) ON DELETE CASCADE,
    last_user_updated_at INTEGER,
    last_full_sync_at TIMESTAMP WITHOUT TIME ZONE,
    last_status VARCHAR(20) NOT NULL DEFAULT 'pending',
    last_error TEXT,
    CONSTRAINT anilist_user_import_state_status_check CHECK (last_status IN ('pending', 'running', 'ok', 'failed', 'skipped'))
);
