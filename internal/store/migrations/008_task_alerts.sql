ALTER TABLE tasks ADD COLUMN alert_enabled INTEGER NOT NULL DEFAULT 1
    CHECK (alert_enabled IN (0, 1));

ALTER TABLE task_runs ADD COLUMN alert_status TEXT NOT NULL DEFAULT ''
    CHECK (alert_status IN (
        '', 'disabled', 'unconfigured', 'pending', 'sent', 'partial', 'failed', 'dropped'
    ));

CREATE TABLE run_alert_deliveries (
    run_id     TEXT NOT NULL REFERENCES task_runs(id) ON DELETE CASCADE,
    target     TEXT NOT NULL CHECK (target IN ('webhook', 'notify_hub')),
    status     TEXT NOT NULL CHECK (status IN ('success', 'failed', 'dropped')),
    error      TEXT NOT NULL DEFAULT '',
    updated_at INTEGER NOT NULL,
    PRIMARY KEY (run_id, target)
);
