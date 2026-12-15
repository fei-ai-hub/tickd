-- Rebuild checkin_sites with a foreign key to tasks.
DELETE FROM checkin_sites WHERE task_id NOT IN (SELECT id FROM tasks);

CREATE TABLE checkin_sites_new (
    plugin_id  TEXT PRIMARY KEY,
    task_id    TEXT NOT NULL UNIQUE REFERENCES tasks(id) ON DELETE CASCADE,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);

INSERT INTO checkin_sites_new (plugin_id, task_id, created_at, updated_at)
SELECT plugin_id, task_id, created_at, updated_at FROM checkin_sites;

DROP TABLE checkin_sites;
ALTER TABLE checkin_sites_new RENAME TO checkin_sites;
