-- Query indexes for retry-chain lookup and filtered run listings.
CREATE INDEX IF NOT EXISTS ix_runs_retry_of
    ON task_runs(retry_of_run_id) WHERE retry_of_run_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS ix_runs_status_created
    ON task_runs(status, created_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS ix_runs_alert_status_created
    ON task_runs(alert_status, created_at DESC, id DESC);
