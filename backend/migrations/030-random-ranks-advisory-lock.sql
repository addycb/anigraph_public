-- Use an advisory lock to prevent concurrent refresh_random_ranks() calls
-- from deadlocking on the full-table UPDATE.
CREATE OR REPLACE FUNCTION public.refresh_random_ranks() RETURNS void
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF pg_try_advisory_lock(787213) THEN
        UPDATE anime SET random_rank = random();
        PERFORM pg_advisory_unlock(787213);
    END IF;
END;
$$;
