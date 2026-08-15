CREATE TABLE IF NOT EXISTS ultragcn_item_embedding (
    anime_id INTEGER PRIMARY KEY REFERENCES anime(id),
    embedding float4[] NOT NULL,
    cluster_id INTEGER NOT NULL,
    model_version INTEGER NOT NULL DEFAULT 1,
    created_at TIMESTAMP WITHOUT TIME ZONE DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_ultragcn_item_embedding_cluster
    ON ultragcn_item_embedding(cluster_id);

CREATE TABLE IF NOT EXISTS ultragcn_cluster_recommendation (
    cluster_id INTEGER NOT NULL,
    anime_id INTEGER NOT NULL REFERENCES anime(id),
    score REAL NOT NULL,
    rank INTEGER NOT NULL,
    is_bridge BOOLEAN NOT NULL DEFAULT FALSE,
    model_version INTEGER NOT NULL DEFAULT 1,
    PRIMARY KEY (cluster_id, anime_id)
);

CREATE INDEX IF NOT EXISTS idx_ultragcn_cluster_rec_rank
    ON ultragcn_cluster_recommendation(cluster_id, is_bridge, rank);

CREATE TABLE IF NOT EXISTS ultragcn_item_recommendation (
    anime_id INTEGER NOT NULL REFERENCES anime(id),
    recommended_anime_id INTEGER NOT NULL REFERENCES anime(id),
    score REAL NOT NULL,
    rank INTEGER NOT NULL,
    model_version INTEGER NOT NULL DEFAULT 1,
    PRIMARY KEY (anime_id, recommended_anime_id)
);

CREATE INDEX IF NOT EXISTS idx_ultragcn_item_rec_rank
    ON ultragcn_item_recommendation(anime_id, rank);
