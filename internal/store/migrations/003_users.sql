-- Web UI credentials. Passwords seeded from TICKD_*_PASSWORD are temporary and
-- must_change_password forces the user to replace them on first login.
CREATE TABLE users (
    role                    TEXT PRIMARY KEY CHECK (role IN ('admin', 'operator')),
    username                TEXT NOT NULL UNIQUE,
    password_hash           TEXT NOT NULL,
    must_change_password    INTEGER NOT NULL DEFAULT 0,
    bootstrap_hash          TEXT NOT NULL DEFAULT '',
    password_updated_at     INTEGER NOT NULL,
    created_at              INTEGER NOT NULL,
    updated_at              INTEGER NOT NULL
);
