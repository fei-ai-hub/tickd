package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"tickd/internal/model"
	"tickd/internal/secure"
)

// GetAlertSettings returns the singleton alert configuration. An unconfigured
// database yields defaults with a 25 second notify-hub timeout. The legacy
// notify_hub_channels column is intentionally ignored.
func (s *SQLiteStore) GetAlertSettings(ctx context.Context) (*model.AlertSettings, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT notify_hub_enabled, notify_hub_url, notify_hub_send_key,
		       notify_hub_timeout_seconds, updated_at
		FROM alert_settings WHERE id = 1`)
	var (
		settings  model.AlertSettings
		enabled   int
		sendKey   string
		updatedAt int64
	)
	err := row.Scan(
		&enabled, &settings.NotifyHubURL, &sendKey,
		&settings.NotifyHubTimeoutSeconds, &updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return &model.AlertSettings{
			NotifyHubTimeoutSeconds: 25,
		}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get alert settings: %w", err)
	}
	if sendKey != "" {
		if !secure.IsEncrypted(sendKey) {
			return nil, errors.New("alert settings secret is not encrypted")
		}
		plaintext, err := s.cipher.Decrypt(sendKey)
		if err != nil {
			return nil, fmt.Errorf("decrypt alert settings send key: %w", err)
		}
		settings.NotifyHubSendKey = string(plaintext)
	}
	settings.NotifyHubEnabled = enabled != 0
	settings.UpdatedAt = timeFromMillis(updatedAt)
	return &settings, nil
}

// SaveAlertSettings writes the singleton alert configuration, encrypting the
// notify-hub send key before it reaches SQLite. The legacy
// notify_hub_channels column is left untouched for database compatibility.
func (s *SQLiteStore) SaveAlertSettings(ctx context.Context, settings *model.AlertSettings) error {
	if settings == nil {
		return errors.New("alert settings are required")
	}
	storedKey := ""
	if settings.NotifyHubSendKey != "" {
		var err error
		storedKey, err = s.cipher.Encrypt([]byte(settings.NotifyHubSendKey))
		if err != nil {
			return fmt.Errorf("encrypt alert settings send key: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO alert_settings (
			id, notify_hub_enabled, notify_hub_url,
			notify_hub_send_key, notify_hub_timeout_seconds, updated_at
		) VALUES (1, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			notify_hub_enabled = excluded.notify_hub_enabled,
			notify_hub_url = excluded.notify_hub_url,
			notify_hub_send_key = excluded.notify_hub_send_key,
			notify_hub_timeout_seconds = excluded.notify_hub_timeout_seconds,
			updated_at = excluded.updated_at`,
		boolToInt(settings.NotifyHubEnabled), settings.NotifyHubURL,
		storedKey, settings.NotifyHubTimeoutSeconds, timeToMillis(settings.UpdatedAt),
	); err != nil {
		return fmt.Errorf("save alert settings: %w", err)
	}
	return nil
}
