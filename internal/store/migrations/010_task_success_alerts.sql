ALTER TABLE tasks ADD COLUMN alert_on_success INTEGER NOT NULL DEFAULT 0
    CHECK (alert_on_success IN (0, 1));
