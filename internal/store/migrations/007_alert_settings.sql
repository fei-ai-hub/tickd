-- Singleton alert delivery configuration. notify_hub_send_key only stores
-- enc:v1: ciphertext (or an empty string when unset).
CREATE TABLE alert_settings (
    id                          INTEGER PRIMARY KEY CHECK (id = 1),
    notify_hub_enabled          INTEGER NOT NULL DEFAULT 0,
    notify_hub_url              TEXT NOT NULL DEFAULT '',
    notify_hub_channels         TEXT NOT NULL DEFAULT '[]',
    notify_hub_send_key         TEXT NOT NULL DEFAULT '',
    notify_hub_timeout_seconds  INTEGER NOT NULL DEFAULT 25,
    updated_at                  INTEGER NOT NULL
);
