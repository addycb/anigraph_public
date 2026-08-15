ALTER TABLE user_refresh_job
    ADD COLUMN IF NOT EXISTS list_id INTEGER REFERENCES user_lists(id) ON DELETE CASCADE;

ALTER TABLE user_refresh_job
    ADD COLUMN IF NOT EXISTS scope_key VARCHAR(64) NOT NULL DEFAULT '';

UPDATE user_refresh_job
SET scope_key = ''
WHERE scope_key IS NULL;

ALTER TABLE user_refresh_job
    DROP CONSTRAINT IF EXISTS user_refresh_job_pkey;

ALTER TABLE user_refresh_job
    ADD CONSTRAINT user_refresh_job_pkey PRIMARY KEY (job_type, user_id, scope_key);
