package config

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	// MinPasswordLength is the minimum accepted Web UI password length.
	MinPasswordLength = 12
	// MaxPasswordLength is the bcrypt input limit in bytes.
	MaxPasswordLength = 72
)

// Config holds runtime configuration loaded from TICKD_* environment variables.
type Config struct {
	HTTPAddr   string
	DBPath     string
	LogDir     string
	WorkDir    string
	CheckinDir string

	SecretKey   []byte
	AdminKey    string
	OperatorKey string

	// Password credentials are used for interactive Web UI login. API keys
	// above remain valid for programmatic API clients. The environment values
	// are bootstrap/reset passwords: after the first login the user must choose
	// a new password, which is persisted in SQLite. Changing an environment
	// password later resets the stored credential and forces another change.
	AdminUsername             string
	AdminPasswordHash         []byte
	AdminBootstrapPassword    string
	OperatorUsername          string
	OperatorPasswordHash      []byte
	OperatorBootstrapPassword string

	LogLevel  slog.Level
	LogFormat string

	MaxWorkers     int
	MaxQueue       int
	DefaultTimeout time.Duration
	MaxTimeout     time.Duration
	MisfireGrace   time.Duration

	ShutdownTimeout time.Duration
	RetentionDays   int
	MaxRunsPerTask  int
	LogMaxBytes     int64

	AlertWebhookURL        string
	AlertWebhookSecret     string
	AlertAllowInsecureHTTP bool
	AlertTimeout           time.Duration
	AlertOnInterrupted     bool

	PublicURL             string
	FailureDigestEnabled  bool
	FailureDigestTime     string
	FailureDigestTimezone string

	RateLimitRPS     float64
	RateLimitBurst   int
	AuthFailureLimit int
	TrustedProxies   []string

	HTTPAllowedHosts []string
}

// Load reads and validates configuration from the environment.
func Load() (Config, error) {
	secretKeyRaw, err := loadSecret("TICKD_SECRET_KEY", "TICKD_SECRET_KEY_FILE")
	if err != nil {
		return Config{}, err
	}
	if secretKeyRaw == "" {
		return Config{}, fmt.Errorf("TICKD_SECRET_KEY or TICKD_SECRET_KEY_FILE must be set")
	}
	secretKey, err := parseSecretKey(secretKeyRaw)
	if err != nil {
		return Config{}, err
	}

	adminKey, err := loadSecret("TICKD_ADMIN_KEY", "TICKD_ADMIN_KEY_FILE")
	if err != nil {
		return Config{}, err
	}
	if len(adminKey) < 32 {
		return Config{}, fmt.Errorf("TICKD_ADMIN_KEY must be at least 32 characters")
	}

	operatorKey, err := loadSecret("TICKD_OPERATOR_KEY", "TICKD_OPERATOR_KEY_FILE")
	if err != nil {
		return Config{}, err
	}
	if operatorKey != "" && len(operatorKey) < 32 {
		return Config{}, fmt.Errorf("TICKD_OPERATOR_KEY must be at least 32 characters")
	}
	if operatorKey != "" && operatorKey == adminKey {
		return Config{}, fmt.Errorf("TICKD_OPERATOR_KEY must differ from TICKD_ADMIN_KEY")
	}

	adminUsername, adminPasswordHash, adminBootstrapPassword, err := loadPassword(
		"TICKD_ADMIN_USERNAME", "admin",
		"TICKD_ADMIN_PASSWORD", "TICKD_ADMIN_PASSWORD_FILE",
	)
	if err != nil {
		return Config{}, err
	}
	operatorUsername, operatorPasswordHash, operatorBootstrapPassword, err := loadPassword(
		"TICKD_OPERATOR_USERNAME", "operator",
		"TICKD_OPERATOR_PASSWORD", "TICKD_OPERATOR_PASSWORD_FILE",
	)
	if err != nil {
		return Config{}, err
	}
	if adminPasswordHash != nil && operatorPasswordHash != nil && adminUsername == operatorUsername {
		return Config{}, fmt.Errorf("TICKD_OPERATOR_USERNAME must differ from TICKD_ADMIN_USERNAME")
	}

	cfg := Config{
		HTTPAddr:                  strings.TrimSpace(getenv("TICKD_HTTP_ADDR", "127.0.0.1:8080")),
		DBPath:                    strings.TrimSpace(getenv("TICKD_DB_PATH", "./data/tickd.db")),
		LogDir:                    strings.TrimSpace(getenv("TICKD_LOG_DIR", "./data/logs")),
		WorkDir:                   strings.TrimSpace(getenv("TICKD_WORK_DIR", "./data/work")),
		CheckinDir:                strings.TrimSpace(getenv("TICKD_CHECKIN_DIR", "./checkins")),
		SecretKey:                 secretKey,
		AdminKey:                  adminKey,
		OperatorKey:               operatorKey,
		AdminUsername:             adminUsername,
		AdminPasswordHash:         adminPasswordHash,
		AdminBootstrapPassword:    adminBootstrapPassword,
		OperatorUsername:          operatorUsername,
		OperatorPasswordHash:      operatorPasswordHash,
		OperatorBootstrapPassword: operatorBootstrapPassword,
		LogFormat:                 strings.ToLower(strings.TrimSpace(getenv("TICKD_LOG_FORMAT", "text"))),
		RetentionDays:             0,
		RateLimitRPS:              0,
		RateLimitBurst:            0,
		AlertOnInterrupted:        true,
		FailureDigestTime:         "09:00",
		FailureDigestTimezone:     "Asia/Shanghai",
	}
	if cfg.HTTPAddr == "" {
		return Config{}, fmt.Errorf("TICKD_HTTP_ADDR must not be empty")
	}
	if cfg.DBPath == "" || cfg.LogDir == "" || cfg.WorkDir == "" || cfg.CheckinDir == "" {
		return Config{}, fmt.Errorf("TICKD_DB_PATH, TICKD_LOG_DIR, TICKD_WORK_DIR and TICKD_CHECKIN_DIR must not be empty")
	}
	if cfg.LogFormat != "text" && cfg.LogFormat != "json" {
		return Config{}, fmt.Errorf("TICKD_LOG_FORMAT must be \"text\" or \"json\", got %q", cfg.LogFormat)
	}

	level := slog.LevelInfo
	if err := level.UnmarshalText([]byte(strings.ToUpper(strings.TrimSpace(getenv("TICKD_LOG_LEVEL", "info"))))); err != nil {
		return Config{}, fmt.Errorf("invalid TICKD_LOG_LEVEL: %w", err)
	}
	cfg.LogLevel = level

	if cfg.MaxWorkers, err = parseInt("TICKD_MAX_WORKERS", "4", 1, 1024); err != nil {
		return Config{}, err
	}
	if cfg.MaxQueue, err = parseInt("TICKD_MAX_QUEUE", "1000", 1, 1_000_000); err != nil {
		return Config{}, err
	}
	if cfg.DefaultTimeout, err = parseDuration("TICKD_DEFAULT_TIMEOUT", "300s"); err != nil {
		return Config{}, err
	}
	if cfg.MaxTimeout, err = parseDuration("TICKD_MAX_TIMEOUT", "3600s"); err != nil {
		return Config{}, err
	}
	if cfg.DefaultTimeout > cfg.MaxTimeout {
		return Config{}, fmt.Errorf("TICKD_DEFAULT_TIMEOUT must not exceed TICKD_MAX_TIMEOUT")
	}
	if cfg.MisfireGrace, err = parseDuration("TICKD_MISFIRE_GRACE", "60s"); err != nil {
		return Config{}, err
	}
	if cfg.ShutdownTimeout, err = parseDuration("TICKD_SHUTDOWN_TIMEOUT", "30s"); err != nil {
		return Config{}, err
	}
	if cfg.ShutdownTimeout < 10*time.Second {
		return Config{}, fmt.Errorf("TICKD_SHUTDOWN_TIMEOUT must be at least 10s")
	}

	if cfg.RetentionDays, err = parseInt("TICKD_RETENTION_DAYS", "30", 0, 3650); err != nil {
		return Config{}, err
	}
	if cfg.MaxRunsPerTask, err = parseInt("TICKD_MAX_RUNS_PER_TASK", "1000", 1, 1_000_000); err != nil {
		return Config{}, err
	}

	cfg.LogMaxBytes, err = parseInt64("TICKD_LOG_MAX_BYTES", "10485760", 1024, 1<<30)
	if err != nil {
		return Config{}, err
	}

	cfg.AlertWebhookURL = strings.TrimSpace(getenv("TICKD_ALERT_WEBHOOK_URL", ""))
	alertSecret, err := loadSecret("TICKD_ALERT_WEBHOOK_SECRET", "TICKD_ALERT_WEBHOOK_SECRET_FILE")
	if err != nil {
		return Config{}, err
	}
	cfg.AlertWebhookSecret = alertSecret
	if cfg.AlertAllowInsecureHTTP, err = parseBool("TICKD_ALERT_ALLOW_INSECURE_HTTP", false); err != nil {
		return Config{}, err
	}
	if cfg.AlertWebhookURL != "" {
		u, err := url.Parse(cfg.AlertWebhookURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			return Config{}, fmt.Errorf("TICKD_ALERT_WEBHOOK_URL must be an absolute http or https URL without userinfo")
		}
		if u.Scheme == "http" && !cfg.AlertAllowInsecureHTTP && !IsLoopbackHost(u.Hostname()) {
			return Config{}, fmt.Errorf("TICKD_ALERT_WEBHOOK_URL must use https unless TICKD_ALERT_ALLOW_INSECURE_HTTP=true (loopback is allowed)")
		}
	}
	if cfg.AlertWebhookSecret != "" && len(cfg.AlertWebhookSecret) < 16 {
		return Config{}, fmt.Errorf("TICKD_ALERT_WEBHOOK_SECRET must be at least 16 characters")
	}
	if cfg.AlertTimeout, err = parseDuration("TICKD_ALERT_TIMEOUT", "10s"); err != nil {
		return Config{}, err
	}
	cfg.AlertOnInterrupted, err = parseBool("TICKD_ALERT_ON_INTERRUPTED", true)
	if err != nil {
		return Config{}, err
	}

	cfg.PublicURL = strings.TrimRight(strings.TrimSpace(getenv("TICKD_PUBLIC_URL", "")), "/")
	if cfg.PublicURL != "" {
		if err := validatePublicURL(cfg.PublicURL, cfg.AlertAllowInsecureHTTP); err != nil {
			return Config{}, err
		}
	}
	cfg.FailureDigestEnabled, err = parseBool("TICKD_FAILURE_DIGEST_ENABLED", false)
	if err != nil {
		return Config{}, err
	}
	cfg.FailureDigestTime = strings.TrimSpace(getenv("TICKD_FAILURE_DIGEST_TIME", "09:00"))
	if err := validateDailyTime(cfg.FailureDigestTime); err != nil {
		return Config{}, fmt.Errorf("invalid TICKD_FAILURE_DIGEST_TIME: %w", err)
	}
	cfg.FailureDigestTimezone = strings.TrimSpace(getenv("TICKD_FAILURE_DIGEST_TIMEZONE", "Asia/Shanghai"))
	if cfg.FailureDigestTimezone == "" {
		return Config{}, fmt.Errorf("TICKD_FAILURE_DIGEST_TIMEZONE must not be empty")
	}
	if _, err := time.LoadLocation(cfg.FailureDigestTimezone); err != nil {
		return Config{}, fmt.Errorf("invalid TICKD_FAILURE_DIGEST_TIMEZONE: %w", err)
	}
	if cfg.FailureDigestEnabled && cfg.PublicURL == "" {
		return Config{}, fmt.Errorf("TICKD_PUBLIC_URL is required when TICKD_FAILURE_DIGEST_ENABLED=true")
	}

	cfg.RateLimitRPS, err = parseFloat("TICKD_RATE_LIMIT_RPS", "20")
	if err != nil {
		return Config{}, err
	}
	if cfg.RateLimitRPS < 0 {
		return Config{}, fmt.Errorf("TICKD_RATE_LIMIT_RPS must not be negative")
	}
	if cfg.RateLimitBurst, err = parseInt("TICKD_RATE_LIMIT_BURST", "40", 0, 1_000_000); err != nil {
		return Config{}, err
	}
	if cfg.RateLimitRPS > 0 && cfg.RateLimitBurst == 0 {
		return Config{}, fmt.Errorf("TICKD_RATE_LIMIT_BURST must be positive when rate limiting is enabled")
	}
	if cfg.AuthFailureLimit, err = parseInt("TICKD_AUTH_FAILURE_LIMIT", "10", 0, 10000); err != nil {
		return Config{}, err
	}

	cfg.TrustedProxies, err = parseTrustedProxies(getenv("TICKD_TRUSTED_PROXIES", ""))
	if err != nil {
		return Config{}, err
	}
	cfg.HTTPAllowedHosts = parseList(getenv("TICKD_HTTP_ALLOWED_HOSTS", ""))

	// Normalize paths so task workdir containment checks and log paths are
	// stable regardless of how the process was started.
	if cfg.DBPath, err = filepath.Abs(cfg.DBPath); err != nil {
		return Config{}, fmt.Errorf("resolve TICKD_DB_PATH: %w", err)
	}
	if cfg.LogDir, err = filepath.Abs(cfg.LogDir); err != nil {
		return Config{}, fmt.Errorf("resolve TICKD_LOG_DIR: %w", err)
	}
	if cfg.WorkDir, err = filepath.Abs(cfg.WorkDir); err != nil {
		return Config{}, fmt.Errorf("resolve TICKD_WORK_DIR: %w", err)
	}
	if cfg.CheckinDir, err = filepath.Abs(cfg.CheckinDir); err != nil {
		return Config{}, fmt.Errorf("resolve TICKD_CHECKIN_DIR: %w", err)
	}

	return cfg, nil
}

func loadSecret(keyEnv, fileEnv string) (string, error) {
	value := strings.TrimSpace(os.Getenv(keyEnv))
	path := strings.TrimSpace(os.Getenv(fileEnv))
	if value != "" && path != "" {
		return "", fmt.Errorf("%s and %s are mutually exclusive", keyEnv, fileEnv)
	}
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("read %s: %w", fileEnv, err)
		}
		value = strings.TrimSpace(string(data))
	}
	return value, nil
}

// loadPassword loads a Web UI username/password pair. An empty password
// disables password login for that role; the username is only meaningful when
// a password is configured. The returned fingerprint identifies the
// environment-provided password so a later environment change can reset the
// password stored in the database without overwriting user-chosen passwords on
// every restart.
func loadPassword(usernameEnv, defaultUsername, passwordEnv, passwordFileEnv string) (string, []byte, string, error) {
	password, err := loadSecret(passwordEnv, passwordFileEnv)
	if err != nil {
		return "", nil, "", err
	}
	if password == "" {
		return "", nil, "", nil
	}
	username := strings.TrimSpace(getenv(usernameEnv, defaultUsername))
	if username == "" {
		username = defaultUsername
	}
	if err := validateUsername(usernameEnv, username); err != nil {
		return "", nil, "", err
	}
	if len(password) < MinPasswordLength {
		return "", nil, "", fmt.Errorf("%s must be at least %d characters", passwordEnv, MinPasswordLength)
	}
	if len(password) > MaxPasswordLength {
		return "", nil, "", fmt.Errorf("%s must not exceed %d bytes", passwordEnv, MaxPasswordLength)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", nil, "", fmt.Errorf("hash %s: %w", passwordEnv, err)
	}
	return username, hash, password, nil
}

func parseSecretKey(raw string) ([]byte, error) {
	raw = strings.TrimSpace(raw)
	if len(raw) == 64 {
		if key, err := hex.DecodeString(raw); err == nil && len(key) == 32 {
			return key, nil
		}
	}
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	} {
		if key, err := enc.DecodeString(raw); err == nil && len(key) == 32 {
			return key, nil
		}
	}
	return nil, fmt.Errorf("TICKD_SECRET_KEY must be 32 bytes encoded as 64 hex characters or base64")
}

// IsLoopbackHost reports whether host is localhost or a loopback IP address.
func IsLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func validatePublicURL(raw string, allowInsecure bool) error {
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || (u.Scheme != "http" && u.Scheme != "https") ||
		u.Host == "" || u.Hostname() == "" {
		return fmt.Errorf("TICKD_PUBLIC_URL must be an absolute http or https URL")
	}
	if u.User != nil {
		return fmt.Errorf("TICKD_PUBLIC_URL must not contain userinfo")
	}
	if u.RawQuery != "" || strings.Contains(raw, "?") {
		return fmt.Errorf("TICKD_PUBLIC_URL must not contain a query string")
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return fmt.Errorf("TICKD_PUBLIC_URL must not contain a fragment")
	}
	if u.Path != "" && u.Path != "/" {
		return fmt.Errorf("TICKD_PUBLIC_URL must not contain a path")
	}
	if u.Scheme == "http" && !allowInsecure && !IsLoopbackHost(u.Hostname()) {
		return fmt.Errorf("TICKD_PUBLIC_URL must use https unless TICKD_ALERT_ALLOW_INSECURE_HTTP=true (loopback is allowed)")
	}
	return nil
}

func validateDailyTime(value string) error {
	if len(value) != 5 || value[2] != ':' {
		return fmt.Errorf("must use HH:MM")
	}
	for _, index := range []int{0, 1, 3, 4} {
		if value[index] < '0' || value[index] > '9' {
			return fmt.Errorf("must use HH:MM")
		}
	}
	hour := int(value[0]-'0')*10 + int(value[1]-'0')
	minute := int(value[3]-'0')*10 + int(value[4]-'0')
	if hour > 23 || minute > 59 {
		return fmt.Errorf("must be a valid 24-hour time")
	}
	return nil
}

func validateUsername(env, username string) error {
	if username == "" {
		return fmt.Errorf("%s must not be empty", env)
	}
	if len(username) > 64 {
		return fmt.Errorf("%s must not exceed 64 bytes", env)
	}
	for _, r := range username {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '.', r == '_', r == '-', r == '@':
		default:
			return fmt.Errorf("%s contains unsupported character %q", env, r)
		}
	}
	return nil
}

func parseInt(key, fallback string, min, max int) (int, error) {
	raw := strings.TrimSpace(getenv(key, fallback))
	value, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("invalid %s: %w", key, err)
	}
	if value < min || value > max {
		return 0, fmt.Errorf("%s must be between %d and %d", key, min, max)
	}
	return value, nil
}

func parseInt64(key, fallback string, min, max int64) (int64, error) {
	raw := strings.TrimSpace(getenv(key, fallback))
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid %s: %w", key, err)
	}
	if value < min || value > max {
		return 0, fmt.Errorf("%s must be between %d and %d", key, min, max)
	}
	return value, nil
}

func parseFloat(key, fallback string) (float64, error) {
	raw := strings.TrimSpace(getenv(key, fallback))
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid %s: %w", key, err)
	}
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, fmt.Errorf("invalid %s: must be a finite number", key)
	}
	return value, nil
}

func parseBool(key string, fallback bool) (bool, error) {
	raw := strings.TrimSpace(getenv(key, strconv.FormatBool(fallback)))
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("invalid %s: %w", key, err)
	}
	return value, nil
}

func parseDuration(key, fallback string) (time.Duration, error) {
	d, err := time.ParseDuration(strings.TrimSpace(getenv(key, fallback)))
	if err != nil {
		return 0, fmt.Errorf("invalid %s: %w", key, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("%s must be positive", key)
	}
	return d, nil
}

func parseList(raw string) []string {
	var values []string
	seen := make(map[string]struct{})
	for _, part := range strings.Split(raw, ",") {
		value := strings.TrimSpace(part)
		if value == "" {
			continue
		}
		key := strings.ToLower(value)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		values = append(values, value)
	}
	return values
}

func parseTrustedProxies(raw string) ([]string, error) {
	var proxies []string
	for _, part := range strings.Split(raw, ",") {
		entry := strings.TrimSpace(part)
		if entry == "" {
			continue
		}
		if net.ParseIP(entry) == nil {
			if _, _, err := net.ParseCIDR(entry); err != nil {
				return nil, fmt.Errorf("invalid TICKD_TRUSTED_PROXIES entry %q: must be an IP address or CIDR", entry)
			}
		}
		proxies = append(proxies, entry)
	}
	return proxies, nil
}

func getenv(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return fallback
}
