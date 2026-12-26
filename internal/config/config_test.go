package config

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

func TestFailureDigestConfigDefaults(t *testing.T) {
	setBaseEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PublicURL != "" || cfg.FailureDigestEnabled {
		t.Fatalf("failure digest defaults = public=%q enabled=%v", cfg.PublicURL, cfg.FailureDigestEnabled)
	}
	if cfg.FailureDigestTime != "09:00" || cfg.FailureDigestTimezone != "Asia/Shanghai" {
		t.Fatalf("failure digest time defaults = %q / %q", cfg.FailureDigestTime, cfg.FailureDigestTimezone)
	}
}

func TestFailureDigestConfigValidAndInvalid(t *testing.T) {
	t.Run("valid custom", func(t *testing.T) {
		setBaseEnv(t)
		t.Setenv("TICKD_FAILURE_DIGEST_ENABLED", "true")
		t.Setenv("TICKD_PUBLIC_URL", "https://tickd.example.com/")
		t.Setenv("TICKD_FAILURE_DIGEST_TIME", "23:59")
		t.Setenv("TICKD_FAILURE_DIGEST_TIMEZONE", "UTC")
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.FailureDigestEnabled || cfg.PublicURL != "https://tickd.example.com" ||
			cfg.FailureDigestTime != "23:59" || cfg.FailureDigestTimezone != "UTC" {
			t.Fatalf("failure digest config = %+v", cfg)
		}
	})

	t.Run("loopback http allowed", func(t *testing.T) {
		setBaseEnv(t)
		t.Setenv("TICKD_PUBLIC_URL", "http://127.0.0.1:8080/")
		cfg, err := Load()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.PublicURL != "http://127.0.0.1:8080" {
			t.Fatalf("public url = %q", cfg.PublicURL)
		}
	})

	t.Run("non-loopback http allowed only with opt-in", func(t *testing.T) {
		setBaseEnv(t)
		t.Setenv("TICKD_PUBLIC_URL", "http://tickd.example.com")
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "TICKD_PUBLIC_URL") {
			t.Fatalf("expected TICKD_PUBLIC_URL https error, got %v", err)
		}
		t.Setenv("TICKD_ALERT_ALLOW_INSECURE_HTTP", "true")
		if _, err := Load(); err != nil {
			t.Fatalf("insecure opt-in should allow http: %v", err)
		}
	})

	cases := []struct {
		name    string
		env     map[string]string
		wantKey string
	}{
		{"enabled without url", map[string]string{"TICKD_FAILURE_DIGEST_ENABLED": "true", "TICKD_PUBLIC_URL": ""}, "TICKD_PUBLIC_URL"},
		{"relative url", map[string]string{"TICKD_PUBLIC_URL": "tickd.example.com"}, "TICKD_PUBLIC_URL"},
		{"userinfo url", map[string]string{"TICKD_PUBLIC_URL": "https://user:pass@tickd.example.com"}, "TICKD_PUBLIC_URL"},
		{"query url", map[string]string{"TICKD_PUBLIC_URL": "https://tickd.example.com/?a=1"}, "TICKD_PUBLIC_URL"},
		{"fragment url", map[string]string{"TICKD_PUBLIC_URL": "https://tickd.example.com/#x"}, "TICKD_PUBLIC_URL"},
		{"path url", map[string]string{"TICKD_PUBLIC_URL": "https://tickd.example.com/prefix"}, "TICKD_PUBLIC_URL"},
		{"invalid time no leading zero", map[string]string{"TICKD_FAILURE_DIGEST_TIME": "9:00"}, "TICKD_FAILURE_DIGEST_TIME"},
		{"invalid time hour", map[string]string{"TICKD_FAILURE_DIGEST_TIME": "24:00"}, "TICKD_FAILURE_DIGEST_TIME"},
		{"invalid time minute", map[string]string{"TICKD_FAILURE_DIGEST_TIME": "09:60"}, "TICKD_FAILURE_DIGEST_TIME"},
		{"invalid timezone", map[string]string{"TICKD_FAILURE_DIGEST_TIMEZONE": "Mars/Olympus"}, "TICKD_FAILURE_DIGEST_TIMEZONE"},
		{"invalid enabled bool", map[string]string{"TICKD_FAILURE_DIGEST_ENABLED": "maybe"}, "TICKD_FAILURE_DIGEST_ENABLED"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setBaseEnv(t)
			for key, value := range tc.env {
				t.Setenv(key, value)
			}
			_, err := Load()
			if err == nil {
				t.Fatalf("expected error containing %s", tc.wantKey)
			}
			if !strings.Contains(err.Error(), tc.wantKey) {
				t.Fatalf("error = %q, want key %s", err, tc.wantKey)
			}
		})
	}

	t.Run("blank time and timezone fail", func(t *testing.T) {
		setBaseEnv(t)
		t.Setenv("TICKD_FAILURE_DIGEST_TIME", "  ")
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), "TICKD_FAILURE_DIGEST_TIME") {
			t.Fatalf("blank time error = %v", err)
		}
	})
}

const testSecretKeyHex = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func setBaseEnv(t *testing.T) {
	t.Helper()
	t.Setenv("TICKD_ADMIN_KEY", strings.Repeat("a", 32))
	t.Setenv("TICKD_SECRET_KEY", testSecretKeyHex)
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

func TestLoadSecretKeyHexAndBase64(t *testing.T) {
	setBaseEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.SecretKey) != 32 {
		t.Fatalf("secret key len = %d", len(cfg.SecretKey))
	}
	want, err := hex.DecodeString(testSecretKeyHex)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(cfg.SecretKey, want) {
		t.Fatalf("secret key = %x, want %x", cfg.SecretKey, want)
	}
	t.Setenv("TICKD_SECRET_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x7f}, 32)))
	cfg, err = Load()
	if err != nil || len(cfg.SecretKey) != 32 || cfg.SecretKey[0] != 0x7f {
		t.Fatalf("base64 key: cfg=%v err=%v", cfg.SecretKey, err)
	}
}

func TestLoadSecretKeyBase64Variants(t *testing.T) {
	key := bytes.Repeat([]byte{0x7f}, 32)
	for name, enc := range map[string]*base64.Encoding{
		"std":    base64.StdEncoding,
		"rawstd": base64.RawStdEncoding,
		"url":    base64.URLEncoding,
		"rawurl": base64.RawURLEncoding,
	} {
		t.Run(name, func(t *testing.T) {
			setBaseEnv(t)
			t.Setenv("TICKD_SECRET_KEY", enc.EncodeToString(key))
			cfg, err := Load()
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(cfg.SecretKey, key) {
				t.Fatalf("secret key = %x", cfg.SecretKey)
			}
		})
	}
}

func TestLoadSecretKeyFile(t *testing.T) {
	setBaseEnv(t)
	path := filepath.Join(t.TempDir(), "secret-key")
	if err := os.WriteFile(path, []byte(testSecretKeyHex+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TICKD_SECRET_KEY", "")
	t.Setenv("TICKD_SECRET_KEY_FILE", path)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.SecretKey) != 32 {
		t.Fatalf("secret key len = %d", len(cfg.SecretKey))
	}
	want, err := hex.DecodeString(testSecretKeyHex)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(cfg.SecretKey, want) {
		t.Fatalf("secret key = %x, want %x", cfg.SecretKey, want)
	}
}

func TestLoadSecretKeyRejectsMissingOrEmpty(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		setBaseEnv(t)
		if err := os.Unsetenv("TICKD_SECRET_KEY"); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(); err == nil {
			t.Fatal("expected missing secret key to fail")
		}
	})
	t.Run("empty", func(t *testing.T) {
		setBaseEnv(t)
		t.Setenv("TICKD_SECRET_KEY", "")
		if _, err := Load(); err == nil {
			t.Fatal("expected empty secret key to fail")
		}
	})
}

func TestLoadSecretKeyRejectsBothEnvAndFile(t *testing.T) {
	setBaseEnv(t)
	path := filepath.Join(t.TempDir(), "secret-key")
	if err := os.WriteFile(path, []byte(testSecretKeyHex+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TICKD_SECRET_KEY_FILE", path)
	if _, err := Load(); err == nil {
		t.Fatal("expected secret key env and file together to fail")
	}
}

func TestLoadSecretKeyRejectsInvalidFormats(t *testing.T) {
	cases := map[string]string{
		"invalid hex":       strings.Repeat("z", 64),
		"short base64":      base64.StdEncoding.EncodeToString(make([]byte, 31)),
		"long base64":       base64.StdEncoding.EncodeToString(make([]byte, 33)),
		"raw wrong length":  "short",
		"not base64 or hex": strings.Repeat("!", 64),
	}
	for name, value := range cases {
		t.Run(name, func(t *testing.T) {
			setBaseEnv(t)
			t.Setenv("TICKD_SECRET_KEY", value)
			_, err := Load()
			if err == nil {
				t.Fatal("expected invalid secret key to fail")
			}
			if !strings.Contains(err.Error(), "TICKD_SECRET_KEY must be 32 bytes encoded as 64 hex characters or base64") {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestIsLoopbackHost(t *testing.T) {
	if !IsLoopbackHost("127.0.0.1") {
		t.Fatal("127.0.0.1 should be loopback")
	}
	if !IsLoopbackHost("localhost") {
		t.Fatal("localhost should be loopback")
	}
	if IsLoopbackHost("notify.example.com") {
		t.Fatal("notify.example.com should not be loopback")
	}
}
