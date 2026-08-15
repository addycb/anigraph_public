-- Dense index mappings (contiguous IDs for CF model training)
CREATE TABLE IF NOT EXISTS cf_user_index (
    anilist_user_id INTEGER PRIMARY KEY,
    train_idx INTEGER NOT NULL UNIQUE
);

CREATE TABLE IF NOT EXISTS cf_item_index (
    anilist_media_id INTEGER PRIMARY KEY,
    anime_id INTEGER REFERENCES anime(id),
    train_idx INTEGER NOT NULL UNIQUE
);

-- CF embeddings (128-dim float4[], matching anime_op_embedding pattern)
CREATE TABLE IF NOT EXISTS cf_user_embedding (
    anilist_user_id INTEGER PRIMARY KEY,
    embedding float4[] NOT NULL,
    is_provisional BOOLEAN DEFAULT FALSE,
    model_version INTEGER NOT NULL DEFAULT 1,
    created_at TIMESTAMP WITHOUT TIME ZONE DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS cf_item_embedding (
    anime_id INTEGER PRIMARY KEY REFERENCES anime(id),
    embedding float4[] NOT NULL,
    cluster_id INTEGER,
    model_version INTEGER NOT NULL DEFAULT 1,
    created_at TIMESTAMP WITHOUT TIME ZONE DEFAULT CURRENT_TIMESTAMP
);

-- Anonymous path: precomputed per-cluster top items
CREATE TABLE IF NOT EXISTS cf_cluster_recommendation (
    cluster_id INTEGER NOT NULL,
    anime_id INTEGER NOT NULL REFERENCES anime(id),
    score REAL NOT NULL,
    rank INTEGER NOT NULL,
    is_bridge BOOLEAN NOT NULL DEFAULT FALSE,
    model_version INTEGER NOT NULL DEFAULT 1,
    PRIMARY KEY (cluster_id, anime_id)
);

CREATE INDEX IF NOT EXISTS idx_cf_cluster_rec_rank
    ON cf_cluster_recommendation(cluster_id, rank);

-- Direct item-item CF neighbors for models with a native item-item matrix
CREATE TABLE IF NOT EXISTS cf_item_recommendation (
    anime_id INTEGER NOT NULL REFERENCES anime(id),
    recommended_anime_id INTEGER NOT NULL REFERENCES anime(id),
    score REAL NOT NULL,
    rank INTEGER NOT NULL,
    model_version INTEGER NOT NULL DEFAULT 1,
    PRIMARY KEY (anime_id, recommended_anime_id)
);

CREATE INDEX IF NOT EXISTS idx_cf_item_rec_rank
    ON cf_item_recommendation(anime_id, rank);

-- Link app users to AniList users for CF lookup
CREATE TABLE IF NOT EXISTS user_anilist_link (
    user_id UUID PRIMARY KEY,
    anilist_user_id INTEGER NOT NULL UNIQUE,
    linked_at TIMESTAMP WITHOUT TIME ZONE DEFAULT CURRENT_TIMESTAMP
);

-- Add CF columns to existing predictions table
ALTER TABLE user_anime_predictions
    ADD COLUMN IF NOT EXISTS cf_score DOUBLE PRECISION,
    ADD COLUMN IF NOT EXISTS content_score DOUBLE PRECISION,
    ADD COLUMN IF NOT EXISTS blend_method VARCHAR(16) DEFAULT 'content';
