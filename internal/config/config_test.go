package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func setBaseEnv(t *testing.T) {
	t.Helper()
	t.Setenv("TICKD_ADMIN_KEY", strings.Repeat("a", 32))
	t.Setenv("TICKD_DB_PATH", filepath.Join(t.TempDir(), "tickd.db"))
	t.Setenv("TICKD_LOG_DIR", filepath.Join(t.TempDir(), "logs"))
	t.Setenv("TICKD_WORK_DIR", filepath.Join(t.TempDir(), "work"))
}

func TestLoadDefaults(t *testing.T) {
	setBaseEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxWorkers != 4 || cfg.MaxQueue != 1000 || cfg.RetentionDays != 30 {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	if cfg.HTTPAddr != "127.0.0.1:8080" {
		t.Fatalf("default HTTP addr = %q", cfg.HTTPAddr)
	}
	if cfg.DefaultTimeout.String() != "5m0s" {
		t.Fatalf("default timeout = %s", cfg.DefaultTimeout)
	}
}

func TestLoadRejectsShortAdminKey(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("TICKD_ADMIN_KEY", "short")
	if _, err := Load(); err == nil {
		t.Fatal("expected short key to fail")
	}
}

func TestLoadReadsKeyFile(t *testing.T) {
	setBaseEnv(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "key")
	key := strings.Repeat("b", 32)
	if err := os.WriteFile(path, []byte(key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TICKD_ADMIN_KEY", "")
	t.Setenv("TICKD_ADMIN_KEY_FILE", path)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AdminKey != key {
		t.Fatalf("admin key = %q", cfg.AdminKey)
	}
}

func TestLoadRejectsBadDuration(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("TICKD_SHUTDOWN_TIMEOUT", "nope")
	if _, err := Load(); err == nil {
		t.Fatal("expected invalid duration to fail")
	}
}
