CREATE INDEX CONCURRENTLY idx_anilist_user_media_anime
ON anilist_user_media (anilist_user_id, anilist_media_id)
WHERE media_type = 'ANIME' AND NOT private;
