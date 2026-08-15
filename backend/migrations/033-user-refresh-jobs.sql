CREATE TABLE IF NOT EXISTS user_refresh_job (
    job_type VARCHAR(32) NOT NULL,
    user_id UUID NOT NULL REFERENCES users(user_id) ON DELETE CASCADE,
    generation BIGINT NOT NULL DEFAULT 1,
    status VARCHAR(20) NOT NULL DEFAULT 'pending',
    requested_at TIMESTAMP WITHOUT TIME ZONE NOT NULL DEFAULT CURRENT_TIMESTAMP,
    started_at TIMESTAMP WITHOUT TIME ZONE,
    completed_at TIMESTAMP WITHOUT TIME ZONE,
    error TEXT,
    attempts INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (job_type, user_id),
    CONSTRAINT user_refresh_job_status_check CHECK (status IN ('pending', 'running', 'ready', 'failed'))
);

CREATE INDEX IF NOT EXISTS idx_user_refresh_job_status_requested
    ON user_refresh_job(status, requested_at);
