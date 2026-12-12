package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"tickd/internal/model"
)

func snapshotFor(t *testing.T, taskType model.TaskType, cfg any) model.RunSnapshot {
	t.Helper()
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return model.RunSnapshot{TaskType: taskType, Config: data, TimeoutSeconds: 5, MaxAttempts: 1}
}

func TestShellExecutorSuccessAndEnv(t *testing.T) {
	t.Setenv("TICKD_TEST_VALUE", "expanded")
	root := t.TempDir()
	exec := &ShellExecutor{WorkdirRoot: root}
	snap := snapshotFor(t, model.TaskTypeShell, ShellConfig{
		Command: `printf '%s\n' "$TICKD_TEST_VALUE"`,
		Workdir: root + "/nested",
	})
	var log bytes.Buffer
	result := exec.Execute(context.Background(), snap, &log)
	if result.Err != nil {
		t.Fatalf("execute: %v", result.Err)
	}
	if result.ExitCode == nil || *result.ExitCode != 0 {
		t.Fatalf("exit code = %v", result.ExitCode)
	}
	if !strings.Contains(log.String(), "expanded") {
		t.Fatalf("log = %q", log.String())
	}
}

func TestShellExecutorTimeoutKillsProcessGroup(t *testing.T) {
	exec := &ShellExecutor{WorkdirRoot: t.TempDir()}
	snap := snapshotFor(t, model.TaskTypeShell, ShellConfig{Command: "sleep 10"})
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	result := exec.Execute(ctx, snap, &bytes.Buffer{})
	elapsed := time.Since(start)
	if elapsed > 3*time.Second {
		t.Fatalf("timeout took %s", elapsed)
	}
	if result.ExitCode == nil || *result.ExitCode == 0 {
		t.Fatalf("expected non-zero exit, got %v", result.ExitCode)
	}
}

func TestHTTPExecutorSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer server.Close()
	exec := &HTTPExecutor{}
	snap := snapshotFor(t, model.TaskTypeHTTP, HTTPConfig{
		Method: "POST", URL: server.URL, Body: `{}`, ExpectedStatus: []int{201}, AllowPrivateNetworks: true,
	})
	var log bytes.Buffer
	result := exec.Execute(context.Background(), snap, &log)
	if result.Err != nil {
		t.Fatalf("execute: %v", result.Err)
	}
	if result.HTTPStatus == nil || *result.HTTPStatus != 201 {
		t.Fatalf("status = %v", result.HTTPStatus)
	}
	if !strings.Contains(log.String(), `{"ok":true}`) {
		t.Fatalf("log = %q", log.String())
	}
}

func TestHTTPExecutorRetryClassification(t *testing.T) {
	tests := []struct {
		status    int
		retryable bool
	}{
		{400, false},
		{404, false},
		{429, true},
		{500, true},
	}
	for _, tt := range tests {
		t.Run(http.StatusText(tt.status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
			}))
			defer server.Close()
			exec := &HTTPExecutor{}
			snap := snapshotFor(t, model.TaskTypeHTTP, HTTPConfig{
				Method: "GET", URL: server.URL, AllowPrivateNetworks: true,
			})
			result := exec.Execute(context.Background(), snap, &bytes.Buffer{})
			if result.Err == nil {
				t.Fatal("expected an error")
			}
			if result.Retryable != tt.retryable {
				t.Fatalf("retryable = %v, want %v", result.Retryable, tt.retryable)
			}
		})
	}
}

func TestHTTPExecutorBlocksPrivateNetworks(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()
	exec := &HTTPExecutor{}
	snap := snapshotFor(t, model.TaskTypeHTTP, HTTPConfig{Method: "GET", URL: server.URL})
	result := exec.Execute(context.Background(), snap, &bytes.Buffer{})
	if result.Err == nil {
		t.Fatal("expected SSRF guard to reject loopback")
	}
}

func TestIsDeniedIP(t *testing.T) {
	for _, raw := range []string{"127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.1.1", "::1", "fd00::1"} {
		if !isDeniedIP(net.ParseIP(raw)) {
			t.Errorf("%s should be denied", raw)
		}
	}
	for _, raw := range []string{"8.8.8.8", "1.1.1.1", "2001:4860:4860::8888"} {
		if isDeniedIP(net.ParseIP(raw)) {
			t.Errorf("%s should be allowed", raw)
		}
	}
}

func TestValidateConfigRejectsUnknownFields(t *testing.T) {
	err := ValidateConfig(model.TaskTypeShell, json.RawMessage(`{"command":"true","typo":1}`), t.TempDir(), nil)
	if err == nil {
		t.Fatal("expected unknown field to be rejected")
	}
}

func TestValidateConfigWorkdirContainment(t *testing.T) {
	root := t.TempDir()
	err := ValidateConfig(model.TaskTypeShell, json.RawMessage(`{"command":"true","workdir":"/etc"}`), root, nil)
	if err == nil {
		t.Fatal("expected outside workdir to be rejected")
	}
}

func TestHostAllowed(t *testing.T) {
	allowed := []string{"example.com", ".internal.example"}
	if !HostAllowed("example.com", allowed) || !HostAllowed("a.internal.example", allowed) {
		t.Fatal("expected hosts to be allowed")
	}
	if HostAllowed("evil.com", allowed) {
		t.Fatal("expected evil.com to be rejected")
	}
}

func TestExpandEnvRefsMissing(t *testing.T) {
	if _, err := ExpandEnvRefs("${ENV:TICKD_DOES_NOT_EXIST}", LookupEnv); err == nil {
		t.Fatal("expected missing env var to fail")
	}
}
