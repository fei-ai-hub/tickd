-- Indexes for global run listing, overlap checks and retention ranking.
CREATE INDEX IF NOT EXISTS ix_runs_created_id
    ON task_runs(created_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS ix_runs_task_status
    ON task_runs(task_id, status);

CREATE INDEX IF NOT EXISTS ix_runs_task_created_id
    ON task_runs(task_id, created_at DESC, id DESC);
