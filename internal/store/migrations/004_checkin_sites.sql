-- Stable mapping between discovered check-in plugins and their generated
-- tickd tasks. Tasks can be renamed without breaking the check-in page.
CREATE TABLE checkin_sites (
    plugin_id  TEXT PRIMARY KEY,
    task_id    TEXT NOT NULL UNIQUE,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
);
