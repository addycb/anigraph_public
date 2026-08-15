ALTER TABLE anime
    ADD COLUMN IF NOT EXISTS sakugabooru_clip_count integer NOT NULL DEFAULT 0;

CREATE OR REPLACE FUNCTION public.refresh_anime_sakugabooru_clip_count(p_anime_id integer) RETURNS void
    LANGUAGE plpgsql
    AS $$
BEGIN
    UPDATE anime
    SET sakugabooru_clip_count = COALESCE((
        SELECT COUNT(*)
        FROM anime_sakugabooru_post asp
        JOIN sakugabooru_post sp ON asp.post_id = sp.post_id
        WHERE asp.anime_id = p_anime_id
          AND LOWER(REVERSE(SPLIT_PART(REVERSE(sp.file_url), '.', 1))) IN ('mp4', 'webm')
    ), 0)
    WHERE id = p_anime_id;
END;
$$;

CREATE OR REPLACE FUNCTION public.sync_anime_sakugabooru_clip_count() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        PERFORM refresh_anime_sakugabooru_clip_count(NEW.anime_id);
        RETURN NEW;
    ELSIF TG_OP = 'UPDATE' THEN
        IF NEW.anime_id IS DISTINCT FROM OLD.anime_id THEN
            PERFORM refresh_anime_sakugabooru_clip_count(OLD.anime_id);
        END IF;
        PERFORM refresh_anime_sakugabooru_clip_count(NEW.anime_id);
        RETURN NEW;
    ELSIF TG_OP = 'DELETE' THEN
        PERFORM refresh_anime_sakugabooru_clip_count(OLD.anime_id);
        RETURN OLD;
    END IF;
    RETURN NULL;
END;
$$;

DROP TRIGGER IF EXISTS trigger_sync_anime_sakugabooru_clip_count ON anime_sakugabooru_post;

CREATE TRIGGER trigger_sync_anime_sakugabooru_clip_count
    AFTER INSERT OR DELETE OR UPDATE ON anime_sakugabooru_post
    FOR EACH ROW EXECUTE FUNCTION public.sync_anime_sakugabooru_clip_count();

UPDATE anime a
SET sakugabooru_clip_count = COALESCE(subq.clip_count, 0)
FROM (
    SELECT asp.anime_id, COUNT(*)::integer AS clip_count
    FROM anime_sakugabooru_post asp
    JOIN sakugabooru_post sp ON asp.post_id = sp.post_id
    WHERE LOWER(REVERSE(SPLIT_PART(REVERSE(sp.file_url), '.', 1))) IN ('mp4', 'webm')
    GROUP BY asp.anime_id
) subq
WHERE a.id = subq.anime_id;

UPDATE anime
SET sakugabooru_clip_count = 0
WHERE sakugabooru_clip_count IS DISTINCT FROM 0
  AND id NOT IN (
      SELECT DISTINCT asp.anime_id
      FROM anime_sakugabooru_post asp
      JOIN sakugabooru_post sp ON asp.post_id = sp.post_id
      WHERE LOWER(REVERSE(SPLIT_PART(REVERSE(sp.file_url), '.', 1))) IN ('mp4', 'webm')
  );
