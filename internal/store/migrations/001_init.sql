CREATE TABLE tasks (
    id                      TEXT PRIMARY KEY,
    name                    TEXT NOT NULL,
    description             TEXT NOT NULL DEFAULT '',
    type                    TEXT NOT NULL CHECK (type IN ('shell', 'http')),
    config_json             TEXT NOT NULL,
    schedule_kind           TEXT NOT NULL CHECK (schedule_kind IN ('cron', 'interval', 'once')),
    cron_expr               TEXT,
    interval_seconds        INTEGER,
    run_at                  INTEGER,
    timezone                TEXT NOT NULL DEFAULT 'UTC',
    enabled                 INTEGER NOT NULL DEFAULT 1,
    next_run_at             INTEGER,
    misfire_policy          TEXT NOT NULL DEFAULT 'skip'
                            CHECK (misfire_policy IN ('skip', 'run_once')),
    concurrency_policy      TEXT NOT NULL DEFAULT 'forbid'
                            CHECK (concurrency_policy IN ('forbid', 'allow')),
    timeout_seconds         INTEGER NOT NULL DEFAULT 300,
    max_attempts            INTEGER NOT NULL DEFAULT 1,
    retry_backoff_seconds   INTEGER NOT NULL DEFAULT 30,
    jitter_seconds          INTEGER NOT NULL DEFAULT 0,
    idempotent              INTEGER NOT NULL DEFAULT 0,
    created_at              INTEGER NOT NULL,
    updated_at              INTEGER NOT NULL,
    deleted_at              INTEGER
);

CREATE UNIQUE INDEX ux_tasks_active_name
    ON tasks(name) WHERE deleted_at IS NULL;

CREATE INDEX ix_tasks_due
    ON tasks(next_run_at) WHERE enabled = 1 AND deleted_at IS NULL;

CREATE TABLE task_runs (
    id                    TEXT PRIMARY KEY,
    task_id               TEXT NOT NULL REFERENCES tasks(id),
    task_name             TEXT NOT NULL,
    task_type             TEXT NOT NULL CHECK (task_type IN ('shell', 'http')),
    trigger               TEXT NOT NULL CHECK (trigger IN ('schedule', 'manual', 'retry')),
    status                TEXT NOT NULL CHECK (status IN (
                              'queued', 'running', 'succeeded', 'failed',
                              'timed_out', 'canceled', 'skipped', 'interrupted')),
    attempt               INTEGER NOT NULL DEFAULT 1,
    retry_of_run_id       TEXT REFERENCES task_runs(id) ON DELETE SET NULL,
    scheduled_at          INTEGER NOT NULL,
    started_at            INTEGER,
    finished_at           INTEGER,
    duration_ms           INTEGER NOT NULL DEFAULT 0,
    exit_code             INTEGER,
    http_status           INTEGER,
    error                 TEXT NOT NULL DEFAULT '',
    reason                TEXT NOT NULL DEFAULT '',
    misfire               INTEGER NOT NULL DEFAULT 0,
    config_snapshot_json  TEXT NOT NULL,
    log_path              TEXT NOT NULL DEFAULT '',
    log_size              INTEGER NOT NULL DEFAULT 0,
    log_truncated         INTEGER NOT NULL DEFAULT 0,
    cancel_requested      INTEGER NOT NULL DEFAULT 0,
    created_at            INTEGER NOT NULL
);

CREATE INDEX ix_runs_dispatch
    ON task_runs(status, scheduled_at);

CREATE INDEX ix_runs_task_created
    ON task_runs(task_id, created_at DESC);

CREATE INDEX ix_runs_finished
    ON task_runs(finished_at);
