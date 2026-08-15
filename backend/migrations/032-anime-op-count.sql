ALTER TABLE anime
    ADD COLUMN IF NOT EXISTS op_count integer NOT NULL DEFAULT 0;

CREATE OR REPLACE FUNCTION public.refresh_anime_op_count(p_anime_id integer) RETURNS void
    LANGUAGE plpgsql
    AS $$
BEGIN
    UPDATE anime
    SET op_count = COALESCE((
        SELECT COUNT(*)
        FROM anime_op_embedding aoe
        WHERE aoe.anime_id = p_anime_id
    ), 0)
    WHERE id = p_anime_id;
END;
$$;

CREATE OR REPLACE FUNCTION public.sync_anime_op_count() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        PERFORM refresh_anime_op_count(NEW.anime_id);
        RETURN NEW;
    ELSIF TG_OP = 'UPDATE' THEN
        IF NEW.anime_id IS DISTINCT FROM OLD.anime_id THEN
            PERFORM refresh_anime_op_count(OLD.anime_id);
        END IF;
        PERFORM refresh_anime_op_count(NEW.anime_id);
        RETURN NEW;
    ELSIF TG_OP = 'DELETE' THEN
        PERFORM refresh_anime_op_count(OLD.anime_id);
        RETURN OLD;
    END IF;
    RETURN NULL;
END;
$$;

DROP TRIGGER IF EXISTS trigger_sync_anime_op_count ON anime_op_embedding;

CREATE TRIGGER trigger_sync_anime_op_count
    AFTER INSERT OR DELETE OR UPDATE ON anime_op_embedding
    FOR EACH ROW EXECUTE FUNCTION public.sync_anime_op_count();

UPDATE anime a
SET op_count = COALESCE(subq.op_count, 0)
FROM (
    SELECT anime_id, COUNT(*)::integer AS op_count
    FROM anime_op_embedding
    GROUP BY anime_id
) subq
WHERE a.id = subq.anime_id;

UPDATE anime
SET op_count = 0
WHERE op_count IS DISTINCT FROM 0
  AND id NOT IN (
      SELECT DISTINCT anime_id
      FROM anime_op_embedding
  );
