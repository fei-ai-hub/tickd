-- Persistent task failure pool, action audit, and daily digest idempotency.
CREATE TABLE failure_pool (
    id               TEXT PRIMARY KEY,
    task_id          TEXT NOT NULL UNIQUE REFERENCES tasks(id) ON DELETE CASCADE,
    latest_run_id    TEXT REFERENCES task_runs(id) ON DELETE SET NULL,
    task_name        TEXT NOT NULL,
    task_type        TEXT NOT NULL CHECK (task_type IN ('shell', 'http')),
    status           TEXT NOT NULL CHECK (status IN ('failed', 'timed_out')),
    error_summary    TEXT NOT NULL DEFAULT '',
    failure_count    INTEGER NOT NULL DEFAULT 1,
    first_failed_at  INTEGER NOT NULL,
    last_failed_at   INTEGER NOT NULL,
    state            TEXT NOT NULL CHECK (state IN ('open', 'ignored', 'handled', 'resolved')),
    state_changed_at INTEGER NOT NULL,
    created_at       INTEGER NOT NULL,
    updated_at       INTEGER NOT NULL
);

CREATE INDEX ix_failure_pool_state_last_failed
    ON failure_pool(state, last_failed_at DESC, id DESC);

CREATE TABLE failure_pool_actions (
    id         TEXT PRIMARY KEY,
    pool_id    TEXT NOT NULL REFERENCES failure_pool(id) ON DELETE CASCADE,
    task_id    TEXT NOT NULL,
    run_id     TEXT NOT NULL,
    action     TEXT NOT NULL CHECK (action IN (
                   'ignored', 'handled', 'restored', 'auto_resolved', 'reopened'
               )),
    source     TEXT NOT NULL CHECK (source IN ('digest_link', 'web_ui', 'api', 'system')),
    actor      TEXT NOT NULL DEFAULT '',
    client_ip  TEXT NOT NULL DEFAULT '',
    user_agent TEXT NOT NULL DEFAULT '',
    request_id TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL
);

CREATE INDEX ix_failure_pool_actions_pool_created
    ON failure_pool_actions(pool_id, created_at DESC, id DESC);

CREATE TABLE failure_digest_runs (
    digest_date TEXT PRIMARY KEY,
    status      TEXT NOT NULL CHECK (status IN ('sending', 'sent', 'failed', 'skipped', 'unconfigured')),
    task_count  INTEGER NOT NULL DEFAULT 0,
    error       TEXT NOT NULL DEFAULT '',
    created_at  INTEGER NOT NULL,
    updated_at  INTEGER NOT NULL
);
