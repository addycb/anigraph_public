-- Precomputed similar anime by description vector cosine similarity (top 20 per anime)
CREATE TABLE IF NOT EXISTS anime_similar_description (
    anime_id INTEGER NOT NULL REFERENCES anime(id) ON DELETE CASCADE,
    similar_anime_id INTEGER NOT NULL REFERENCES anime(id) ON DELETE CASCADE,
    similarity NUMERIC(10,6) NOT NULL,
    rank INTEGER NOT NULL,
    PRIMARY KEY (anime_id, similar_anime_id)
);
CREATE INDEX IF NOT EXISTS idx_similar_desc_anime ON anime_similar_description(anime_id, rank);
