package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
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
	if !filepath.IsAbs(cfg.CheckinDir) {
		t.Fatalf("checkin dir is not absolute: %q", cfg.CheckinDir)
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

func TestLoadPasswordCredentials(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("TICKD_ADMIN_USERNAME", "alice")
	t.Setenv("TICKD_ADMIN_PASSWORD", "strong-password-123")
	t.Setenv("TICKD_OPERATOR_USERNAME", "bob")
	t.Setenv("TICKD_OPERATOR_PASSWORD", "strong-password-456")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AdminUsername != "alice" || cfg.OperatorUsername != "bob" {
		t.Fatalf("usernames = %q / %q", cfg.AdminUsername, cfg.OperatorUsername)
	}
	if err := bcrypt.CompareHashAndPassword(cfg.AdminPasswordHash, []byte("strong-password-123")); err != nil {
		t.Fatalf("admin password hash does not match: %v", err)
	}
	if cfg.AdminBootstrapPassword != "strong-password-123" {
		t.Fatalf("admin bootstrap password mismatch")
	}
	if cfg.OperatorBootstrapPassword != "strong-password-456" {
		t.Fatalf("operator bootstrap password mismatch")
	}
	if err := bcrypt.CompareHashAndPassword(cfg.OperatorPasswordHash, []byte("strong-password-456")); err != nil {
		t.Fatalf("operator password hash does not match: %v", err)
	}
}

func TestLoadReadsPasswordFile(t *testing.T) {
	setBaseEnv(t)
	path := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(path, []byte("strong-password-123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TICKD_ADMIN_PASSWORD", "")
	t.Setenv("TICKD_ADMIN_PASSWORD_FILE", path)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := bcrypt.CompareHashAndPassword(cfg.AdminPasswordHash, []byte("strong-password-123")); err != nil {
		t.Fatalf("password hash does not match file content: %v", err)
	}
}

func TestLoadAlertWebhookRequiresHTTPSForNonLoopback(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("TICKD_ALERT_WEBHOOK_URL", "http://alerts.example.com/hook")
	if _, err := Load(); err == nil {
		t.Fatal("expected non-loopback http alert URL to be rejected")
	}
	t.Setenv("TICKD_ALERT_ALLOW_INSECURE_HTTP", "true")
	if _, err := Load(); err != nil {
		t.Fatalf("explicit insecure opt-in should allow http: %v", err)
	}
}

func TestLoadAlertWebhookAllowsLoopbackHTTP(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("TICKD_ALERT_WEBHOOK_URL", "http://127.0.0.1:9000/hook")
	if _, err := Load(); err != nil {
		t.Fatalf("loopback http alert URL should be allowed: %v", err)
	}
}

func TestLoadPasswordDefaultsUsernames(t *testing.T) {
	setBaseEnv(t)
	// Compose always defines these variables, using an empty value when the
	// user did not set them.
	t.Setenv("TICKD_ADMIN_USERNAME", "")
	t.Setenv("TICKD_OPERATOR_USERNAME", "")
	t.Setenv("TICKD_ADMIN_PASSWORD", "strong-password-123")
	t.Setenv("TICKD_OPERATOR_PASSWORD", "strong-password-456")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AdminUsername != "admin" || cfg.OperatorUsername != "operator" {
		t.Fatalf("default usernames = %q / %q", cfg.AdminUsername, cfg.OperatorUsername)
	}
}

func TestLoadRejectsShortPassword(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("TICKD_ADMIN_PASSWORD", "short")
	if _, err := Load(); err == nil {
		t.Fatal("expected short password to fail")
	}
}

func TestLoadRejectsLongPassword(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("TICKD_ADMIN_PASSWORD", strings.Repeat("a", 73))
	if _, err := Load(); err == nil {
		t.Fatal("expected password over 72 bytes to fail")
	}
}

func TestLoadDisablesLoginWithoutPassword(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("TICKD_ADMIN_USERNAME", "alice")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AdminUsername != "" || len(cfg.AdminPasswordHash) != 0 {
		t.Fatalf("password login should be disabled: %+v", cfg)
	}
}

func TestLoadRejectsDuplicateUsernames(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("TICKD_ADMIN_USERNAME", "same")
	t.Setenv("TICKD_ADMIN_PASSWORD", "strong-password-123")
	t.Setenv("TICKD_OPERATOR_USERNAME", "same")
	t.Setenv("TICKD_OPERATOR_PASSWORD", "strong-password-456")
	if _, err := Load(); err == nil {
		t.Fatal("expected duplicate usernames to fail")
	}
}

func TestLoadRejectsBadDuration(t *testing.T) {
	setBaseEnv(t)
	t.Setenv("TICKD_SHUTDOWN_TIMEOUT", "nope")
	if _, err := Load(); err == nil {
		t.Fatal("expected invalid duration to fail")
	}
}
