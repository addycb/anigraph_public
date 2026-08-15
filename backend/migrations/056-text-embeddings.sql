-- Dense text ("vibes") embeddings, one row per anime. Populated by the
-- admin endpoint POST /api/admin/embed-text (internal/textembed). Each
-- row is the embedding of a per-anime text blob (title + HTML-stripped
-- description + genres + tags) produced by OpenAI text-embedding-3-large.
--
-- Postgres is the source of truth so the backfill is resumable (skip
-- rows that already exist) and survives Elasticsearch reindexes; the
-- vibes-search query path indexes these vectors into ES dense_vector for
-- kNN. model + model_version let us re-embed with a better/cheaper model
-- later without losing track of which rows are stale; content_hash lets a
-- future run re-embed only rows whose source text actually changed.
--
-- embedding is stored as float4[] (matching cf_item_embedding /
-- anime_op_embedding); dims records its length so a query can validate it
-- against the configured model before comparing.

CREATE TABLE IF NOT EXISTS anime_text_embedding (
    anime_id      INTEGER     PRIMARY KEY REFERENCES anime(id) ON DELETE CASCADE,
    embedding     float4[]    NOT NULL,
    dims          INTEGER     NOT NULL,
    model         VARCHAR(64) NOT NULL,
    model_version INTEGER     NOT NULL DEFAULT 1,
    content_hash  BIGINT      NOT NULL,   -- FNV-1a of the embedded blob
    updated_at    TIMESTAMP WITHOUT TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_anime_text_embedding_updated_at
    ON anime_text_embedding (updated_at);
