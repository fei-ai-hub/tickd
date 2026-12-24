package store

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"tickd/internal/model"
	"tickd/internal/secure"
)

var alertTestKey = []byte("01234567890123456789012345678901")

func TestAlertSettingsEncryptedAtRest(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/alerts.db"
	st, err := Open(ctx, path, alertTestKey)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC)
	in := &model.AlertSettings{
		NotifyHubEnabled:        true,
		NotifyHubURL:            "https://notify.pfei.online",
		NotifyHubSendKey:        "nh_send_plain_secret",
		NotifyHubTimeoutSeconds: 25,
		UpdatedAt:               now,
	}
	if err := st.SaveAlertSettings(ctx, in); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := st.db.QueryRowContext(ctx, `SELECT notify_hub_send_key FROM alert_settings WHERE id = 1`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if !secure.IsEncrypted(raw) || strings.Contains(raw, "nh_send_plain_secret") {
		t.Fatalf("stored key = %q", raw)
	}
	got, err := st.GetAlertSettings(ctx)
	if err != nil || got.NotifyHubSendKey != "nh_send_plain_secret" ||
		!got.NotifyHubEnabled || !got.UpdatedAt.Equal(now) {
		t.Fatalf("got=%+v err=%v", got, err)
	}
}

func TestAlertSettingsDefaults(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, t.TempDir()+"/alerts.db", alertTestKey)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	got, err := st.GetAlertSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.NotifyHubEnabled || got.NotifyHubURL != "" || got.NotifyHubSendKey != "" {
		t.Fatalf("unexpected defaults: %+v", got)
	}
	if got.NotifyHubTimeoutSeconds != 25 {
		t.Fatalf("timeout = %d, want 25", got.NotifyHubTimeoutSeconds)
	}
}

func TestAlertSettingsSaveUpdatesAndStoresEmptyKey(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, t.TempDir()+"/alerts.db", alertTestKey)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC)
	if err := st.SaveAlertSettings(ctx, &model.AlertSettings{
		NotifyHubEnabled:        true,
		NotifyHubURL:            "https://notify.pfei.online",
		NotifyHubSendKey:        "nh_send_plain_secret",
		NotifyHubTimeoutSeconds: 25,
		UpdatedAt:               now,
	}); err != nil {
		t.Fatal(err)
	}
	updatedAt := now.Add(time.Hour)
	want := &model.AlertSettings{
		NotifyHubEnabled:        false,
		NotifyHubURL:            "https://notify.example.com",
		NotifyHubSendKey:        "",
		NotifyHubTimeoutSeconds: 10,
		UpdatedAt:               updatedAt,
	}
	if err := st.SaveAlertSettings(ctx, want); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := st.db.QueryRowContext(ctx, `SELECT notify_hub_send_key FROM alert_settings WHERE id = 1`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if raw != "" {
		t.Fatalf("stored key = %q, want empty", raw)
	}
	got, err := st.GetAlertSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.NotifyHubEnabled != want.NotifyHubEnabled || got.NotifyHubURL != want.NotifyHubURL ||
		got.NotifyHubTimeoutSeconds != want.NotifyHubTimeoutSeconds || !got.UpdatedAt.Equal(updatedAt) ||
		got.NotifyHubSendKey != "" {
		t.Fatalf("got=%+v want=%+v", got, want)
	}
}

func TestAlertSettingsIgnoresLegacyChannelsColumn(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, t.TempDir()+"/alerts.db", alertTestKey)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	if err := st.SaveAlertSettings(ctx, &model.AlertSettings{
		NotifyHubEnabled:        true,
		NotifyHubURL:            "https://notify.pfei.online",
		NotifyHubSendKey:        "nh_send_plain_secret",
		NotifyHubTimeoutSeconds: 25,
		UpdatedAt:               now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.ExecContext(ctx,
		`UPDATE alert_settings SET notify_hub_channels = '["legacy-channel"]' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetAlertSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !got.NotifyHubEnabled || got.NotifyHubURL != "https://notify.pfei.online" ||
		got.NotifyHubSendKey != "nh_send_plain_secret" || got.NotifyHubTimeoutSeconds != 25 {
		t.Fatalf("got=%+v", got)
	}
	if err := st.SaveAlertSettings(ctx, got); err != nil {
		t.Fatalf("save after legacy column value: %v", err)
	}
}

func TestOpenRejectsPlaintextOrMismatchedAlertSecret(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC)
	save := func(t *testing.T, path string, key []byte) {
		t.Helper()
		st, err := Open(ctx, path, key)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SaveAlertSettings(ctx, &model.AlertSettings{
			NotifyHubEnabled:        true,
			NotifyHubURL:            "https://notify.pfei.online",
			NotifyHubSendKey:        "nh_send_plain_secret",
			NotifyHubTimeoutSeconds: 25,
			UpdatedAt:               now,
		}); err != nil {
			st.Close()
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("plaintext", func(t *testing.T) {
		path := t.TempDir() + "/plain.db"
		save(t, path, alertTestKey)
		st, err := Open(ctx, path, alertTestKey)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.db.ExecContext(ctx,
			`UPDATE alert_settings SET notify_hub_send_key = 'plain-secret' WHERE id = 1`); err != nil {
			st.Close()
			t.Fatal(err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(ctx, path, alertTestKey); err == nil || !strings.Contains(err.Error(), "not encrypted") {
			t.Fatalf("Open error = %v, want not encrypted", err)
		}
	})

	t.Run("mismatched key", func(t *testing.T) {
		path := t.TempDir() + "/mismatch.db"
		save(t, path, alertTestKey)
		if _, err := Open(ctx, path, bytes.Repeat([]byte{0x99}, 32)); err == nil || !strings.Contains(err.Error(), "decrypt") {
			t.Fatalf("Open error = %v, want decrypt", err)
		}
		st, err := Open(ctx, path, alertTestKey)
		if err != nil {
			t.Fatalf("reopen with original key: %v", err)
		}
		defer st.Close()
		got, err := st.GetAlertSettings(ctx)
		if err != nil || got.NotifyHubSendKey != "nh_send_plain_secret" {
			t.Fatalf("got=%+v err=%v", got, err)
		}
	})
}
