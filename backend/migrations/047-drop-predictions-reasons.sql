-- Drop the now-unused reasons column from user_anime_predictions. The column
-- was populated by the legacy hybrid path but is no longer written by either
-- the hybrid or Phase 2 reranker path, and no consumer reads it.

ALTER TABLE user_anime_predictions DROP COLUMN IF EXISTS reasons;
