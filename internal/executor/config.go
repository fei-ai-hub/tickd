package executor

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"tickd/internal/model"
)

const (
	maxCommandBytes  = 64 << 10
	maxEnvValueBytes = 16 << 10
	maxHTTPBodyBytes = 1 << 20
	maxHeaderBytes   = 16 << 10
)

// ShellConfig is the execution config for a shell task.
type ShellConfig struct {
	Command string            `json:"command"`
	Workdir string            `json:"workdir,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Shell   string            `json:"shell,omitempty"`
}

// HTTPConfig is the execution config for an HTTP task.
type HTTPConfig struct {
	Method               string            `json:"method"`
	URL                  string            `json:"url"`
	Headers              map[string]string `json:"headers,omitempty"`
	Body                 string            `json:"body,omitempty"`
	ExpectedStatus       []int             `json:"expected_status,omitempty"`
	FollowRedirects      bool              `json:"follow_redirects,omitempty"`
	AllowPrivateNetworks bool              `json:"allow_private_networks,omitempty"`
}

// ParseConfig decodes and structurally validates a task config without
// checking filesystem paths or resolving environment references.
func ParseConfig(taskType model.TaskType, raw json.RawMessage) (any, error) {
	switch taskType {
	case model.TaskTypeShell:
		var cfg ShellConfig
		if err := decodeStrict(raw, &cfg); err != nil {
			return nil, fmt.Errorf("invalid shell config: %w", err)
		}
		return cfg, nil
	case model.TaskTypeHTTP:
		var cfg HTTPConfig
		if err := decodeStrict(raw, &cfg); err != nil {
			return nil, fmt.Errorf("invalid http config: %w", err)
		}
		return cfg, nil
	default:
		return nil, fmt.Errorf("unsupported task type %q", taskType)
	}
}

// ValidateConfig validates a task config for creation or update.
func ValidateConfig(taskType model.TaskType, raw json.RawMessage, workdirRoot string, allowedHosts []string) error {
	parsed, err := ParseConfig(taskType, raw)
	if err != nil {
		return err
	}
	switch cfg := parsed.(type) {
	case ShellConfig:
		return validateShell(cfg, workdirRoot)
	case HTTPConfig:
		return validateHTTP(cfg, allowedHosts)
	default:
		return fmt.Errorf("unsupported config type")
	}
}

func validateShell(cfg ShellConfig, workdirRoot string) error {
	command := strings.TrimSpace(cfg.Command)
	if command == "" {
		return fmt.Errorf("shell command is required")
	}
	if len(cfg.Command) > maxCommandBytes {
		return fmt.Errorf("shell command exceeds %d bytes", maxCommandBytes)
	}
	if strings.ContainsRune(cfg.Command, 0) {
		return fmt.Errorf("shell command contains a NUL byte")
	}
	if cfg.Shell != "" {
		if !filepath.IsAbs(cfg.Shell) {
			return fmt.Errorf("shell must be an absolute path")
		}
		if strings.ContainsRune(cfg.Shell, 0) {
			return fmt.Errorf("shell contains a NUL byte")
		}
	}
	if cfg.Workdir != "" {
		if !filepath.IsAbs(cfg.Workdir) {
			return fmt.Errorf("workdir must be an absolute path")
		}
		if err := ensureWithin(workdirRoot, cfg.Workdir); err != nil {
			return err
		}
	}
	for key, value := range cfg.Env {
		if !envNamePattern.MatchString(key) {
			return fmt.Errorf("invalid environment variable name %q", key)
		}
		if strings.HasPrefix(key, "TICKD_") {
			return fmt.Errorf("environment variable name %q is reserved", key)
		}
		if len(value) > maxEnvValueBytes {
			return fmt.Errorf("environment variable %s exceeds %d bytes", key, maxEnvValueBytes)
		}
		if strings.ContainsRune(value, 0) {
			return fmt.Errorf("environment variable %s contains a NUL byte", key)
		}
	}
	return nil
}

func validateHTTP(cfg HTTPConfig, allowedHosts []string) error {
	method := strings.ToUpper(strings.TrimSpace(cfg.Method))
	if method == "" {
		return fmt.Errorf("http method is required")
	}
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodHead, http.MethodOptions:
	default:
		return fmt.Errorf("unsupported http method %q", cfg.Method)
	}
	if strings.TrimSpace(cfg.URL) == "" {
		return fmt.Errorf("http url is required")
	}
	if len(cfg.URL) > 8192 {
		return fmt.Errorf("http url is too long")
	}
	if !containsEnvRef(cfg.URL) {
		if err := validateURL(cfg.URL, allowedHosts); err != nil {
			return err
		}
	}
	if len(cfg.Headers) > 64 {
		return fmt.Errorf("too many http headers")
	}
	for name, value := range cfg.Headers {
		if !validHeaderName(name) {
			return fmt.Errorf("invalid http header name %q", name)
		}
		if len(name)+len(value) > maxHeaderBytes {
			return fmt.Errorf("http header %s is too large", name)
		}
		if strings.ContainsAny(value, "\r\n") {
			return fmt.Errorf("http header %s contains a line break", name)
		}
	}
	if len(cfg.Body) > maxHTTPBodyBytes {
		return fmt.Errorf("http body exceeds %d bytes", maxHTTPBodyBytes)
	}
	for _, code := range cfg.ExpectedStatus {
		if code < 100 || code > 599 {
			return fmt.Errorf("invalid expected status code %d", code)
		}
	}
	return nil
}

func validateURL(raw string, allowedHosts []string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid http url")
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("http url scheme must be http or https")
	}
	if u.Host == "" {
		return fmt.Errorf("http url must include a host")
	}
	if u.User != nil {
		return fmt.Errorf("http url must not contain userinfo")
	}
	if !HostAllowed(u.Hostname(), allowedHosts) {
		return fmt.Errorf("http host %q is not in TICKD_HTTP_ALLOWED_HOSTS", u.Hostname())
	}
	return nil
}

func ensureWithin(root, path string) error {
	root = filepath.Clean(root)
	path = filepath.Clean(path)
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("workdir %q must be inside %q", path, root)
	}
	return nil
}

// TaskWorkdir returns the default persistent working directory for a task.
func TaskWorkdir(workdirRoot, taskID string) (string, error) {
	if taskID == "" || taskID == "." || taskID == ".." || strings.ContainsAny(taskID, `/\`) {
		return "", fmt.Errorf("invalid task id %q for workdir", taskID)
	}
	root := filepath.Clean(workdirRoot)
	workdir := filepath.Join(root, "tasks", taskID)
	if err := ensureWithin(root, workdir); err != nil {
		return "", err
	}
	return workdir, nil
}

// resolveShellWorkdir selects a task-specific default for empty or legacy root
// workdirs, while preserving explicit subdirectories inside the workdir root.
func resolveShellWorkdir(workdirRoot string, snapshot model.RunSnapshot, cfg ShellConfig) (string, error) {
	root := filepath.Clean(workdirRoot)
	if cfg.Workdir != "" && filepath.Clean(cfg.Workdir) != root {
		workdir := filepath.Clean(cfg.Workdir)
		if !filepath.IsAbs(workdir) {
			return "", fmt.Errorf("workdir must be an absolute path")
		}
		if err := ensureWithin(root, workdir); err != nil {
			return "", err
		}
		return workdir, nil
	}
	return TaskWorkdir(root, snapshot.TaskID)
}

func decodeStrict(raw json.RawMessage, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return fmt.Errorf("unexpected trailing JSON data")
	}
	return nil
}

var envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

var envRefPattern = regexp.MustCompile(`\$\{ENV:([A-Za-z_][A-Za-z0-9_]*)\}`)

// ExpandEnvRefs replaces ${ENV:NAME} references using lookup. Missing
// variables are an error so a task does not silently run with an empty secret.
func ExpandEnvRefs(value string, lookup func(string) (string, bool)) (string, error) {
	var firstErr error
	expanded := envRefPattern.ReplaceAllStringFunc(value, func(match string) string {
		if firstErr != nil {
			return match
		}
		name := envRefPattern.FindStringSubmatch(match)[1]
		replacement, ok := lookup(name)
		if !ok {
			firstErr = fmt.Errorf("environment variable %s is not set", name)
			return match
		}
		return replacement
	})
	if firstErr != nil {
		return "", firstErr
	}
	return expanded, nil
}

// ExpandEnvMap expands ${ENV:NAME} in every value.
func ExpandEnvMap(values map[string]string, lookup func(string) (string, bool)) (map[string]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	out := make(map[string]string, len(values))
	for key, value := range values {
		expanded, err := ExpandEnvRefs(value, lookup)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", key, err)
		}
		out[key] = expanded
	}
	return out, nil
}

func containsEnvRef(value string) bool {
	return envRefPattern.MatchString(value)
}

// LookupEnv resolves a process environment variable.
func LookupEnv(name string) (string, bool) {
	return os.LookupEnv(name)
}

// HostAllowed checks an exact host or a dot-prefixed suffix entry.
func HostAllowed(host string, allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, entry := range allowed {
		entry = strings.ToLower(strings.TrimSpace(entry))
		if entry == "" {
			continue
		}
		if strings.HasPrefix(entry, ".") {
			if strings.HasSuffix(host, entry) {
				return true
			}
			continue
		}
		if host == entry {
			return true
		}
	}
	return false
}

func validHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case strings.ContainsRune("!#$%&'*+-.^_`|~", r):
		default:
			return false
		}
	}
	if strings.EqualFold(name, "Host") || strings.EqualFold(name, "Content-Length") {
		return false
	}
	return true
}
