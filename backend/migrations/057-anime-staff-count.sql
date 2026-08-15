-- Denormalize the per-anime distinct-staff count into anime.staff_count.
--
-- The "for-you" browse pool and the minStaff / most-staff filters previously ran
-- a correlated `SELECT COUNT(DISTINCT staff_id) FROM anime_staff WHERE anime_id = a.id`
-- once per candidate row (~45k subplan executions on a cache miss, ~125ms). A
-- trigger-maintained column turns that into an indexed scan.

ALTER TABLE anime
    ADD COLUMN IF NOT EXISTS staff_count integer NOT NULL DEFAULT 0;

CREATE OR REPLACE FUNCTION public.refresh_anime_staff_count(p_anime_id integer) RETURNS void
    LANGUAGE plpgsql
    AS $$
BEGIN
    UPDATE anime
    SET staff_count = COALESCE((
        SELECT COUNT(DISTINCT staff_id)
        FROM anime_staff ast
        WHERE ast.anime_id = p_anime_id
    ), 0)
    WHERE id = p_anime_id;
END;
$$;

CREATE OR REPLACE FUNCTION public.sync_anime_staff_count() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        PERFORM refresh_anime_staff_count(NEW.anime_id);
        RETURN NEW;
    ELSIF TG_OP = 'UPDATE' THEN
        IF NEW.anime_id IS DISTINCT FROM OLD.anime_id THEN
            PERFORM refresh_anime_staff_count(OLD.anime_id);
        END IF;
        PERFORM refresh_anime_staff_count(NEW.anime_id);
        RETURN NEW;
    ELSIF TG_OP = 'DELETE' THEN
        PERFORM refresh_anime_staff_count(OLD.anime_id);
        RETURN OLD;
    END IF;
    RETURN NULL;
END;
$$;

DROP TRIGGER IF EXISTS trigger_sync_anime_staff_count ON anime_staff;

CREATE TRIGGER trigger_sync_anime_staff_count
    AFTER INSERT OR DELETE OR UPDATE ON anime_staff
    FOR EACH ROW EXECUTE FUNCTION public.sync_anime_staff_count();

-- Bulk backfill (one pass) for anime that have staff rows.
UPDATE anime a
SET staff_count = COALESCE(subq.staff_count, 0)
FROM (
    SELECT anime_id, COUNT(DISTINCT staff_id)::integer AS staff_count
    FROM anime_staff
    GROUP BY anime_id
) subq
WHERE a.id = subq.anime_id;

-- Zero out anime with no staff rows at all.
UPDATE anime
SET staff_count = 0
WHERE staff_count IS DISTINCT FROM 0
  AND id NOT IN (
      SELECT DISTINCT anime_id
      FROM anime_staff
  );

CREATE INDEX IF NOT EXISTS idx_anime_staff_count ON anime USING btree (staff_count);
