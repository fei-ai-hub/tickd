package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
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
	return model.RunSnapshot{
		TaskID: "task-test", TaskType: taskType, Config: data, TimeoutSeconds: 5, MaxAttempts: 1,
	}
}

func TestShellExecutorDefaultWorkdirIsPerTask(t *testing.T) {
	root := t.TempDir()
	exec := &ShellExecutor{WorkdirRoot: root}

	run := func(taskID, command string) string {
		t.Helper()
		snap := snapshotFor(t, model.TaskTypeShell, ShellConfig{Command: command})
		snap.TaskID = taskID
		var log bytes.Buffer
		result := exec.Execute(context.Background(), snap, &log)
		if result.Err != nil {
			t.Fatalf("execute %s: %v (log=%q)", taskID, result.Err, log.String())
		}
		return log.String()
	}

	logA := run("task-a", "pwd; printf task-a > marker.txt")
	logB := run("task-b", "pwd; test ! -e marker.txt && printf task-b > marker.txt")
	wantA := filepath.Join(root, "tasks", "task-a")
	wantB := filepath.Join(root, "tasks", "task-b")
	if !strings.Contains(logA, "workdir="+wantA) || !strings.Contains(logA, wantA+"\n") {
		t.Fatalf("task A log = %q, want workdir and pwd %q", logA, wantA)
	}
	if !strings.Contains(logB, "workdir="+wantB) || !strings.Contains(logB, wantB+"\n") {
		t.Fatalf("task B log = %q, want workdir and pwd %q", logB, wantB)
	}
	contentA, err := os.ReadFile(filepath.Join(wantA, "marker.txt"))
	if err != nil || string(contentA) != "task-a" {
		t.Fatalf("task A marker = %q err=%v", contentA, err)
	}
	contentB, err := os.ReadFile(filepath.Join(wantB, "marker.txt"))
	if err != nil || string(contentB) != "task-b" {
		t.Fatalf("task B marker = %q err=%v", contentB, err)
	}
	if _, err := os.Stat(filepath.Join(root, "marker.txt")); !os.IsNotExist(err) {
		t.Fatalf("task wrote marker into shared root: err=%v", err)
	}

	logA2 := run("task-a", "cat marker.txt")
	if !strings.Contains(logA2, "task-a") {
		t.Fatalf("same task did not keep workdir contents across runs: %q", logA2)
	}
}

func TestShellExecutorExplicitWorkdirOverride(t *testing.T) {
	root := t.TempDir()
	exec := &ShellExecutor{WorkdirRoot: root}
	custom := filepath.Join(root, "custom", "nested")
	snap := snapshotFor(t, model.TaskTypeShell, ShellConfig{
		Command: "pwd; printf custom > marker.txt",
		Workdir: custom,
	})
	snap.TaskID = "task-explicit"
	var log bytes.Buffer
	result := exec.Execute(context.Background(), snap, &log)
	if result.Err != nil {
		t.Fatalf("execute: %v (log=%q)", result.Err, log.String())
	}
	if !strings.Contains(log.String(), "workdir="+custom) || !strings.Contains(log.String(), custom+"\n") {
		t.Fatalf("log = %q, want explicit workdir %q", log.String(), custom)
	}
	if _, err := os.Stat(filepath.Join(custom, "marker.txt")); err != nil {
		t.Fatalf("marker not in explicit workdir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "tasks", snap.TaskID)); !os.IsNotExist(err) {
		t.Fatalf("default task workdir should not be used: err=%v", err)
	}
}

func TestShellExecutorLegacyRootWorkdirUsesTaskDir(t *testing.T) {
	root := t.TempDir()
	exec := &ShellExecutor{WorkdirRoot: root}
	snap := snapshotFor(t, model.TaskTypeShell, ShellConfig{
		Command: "pwd; printf legacy > marker.txt",
		Workdir: root + string(os.PathSeparator),
	})
	snap.TaskID = "task-legacy"
	var log bytes.Buffer
	result := exec.Execute(context.Background(), snap, &log)
	if result.Err != nil {
		t.Fatalf("execute: %v (log=%q)", result.Err, log.String())
	}
	want := filepath.Join(root, "tasks", "task-legacy")
	if !strings.Contains(log.String(), "workdir="+want) || !strings.Contains(log.String(), want+"\n") {
		t.Fatalf("log = %q, want task dir %q", log.String(), want)
	}
	if _, err := os.Stat(filepath.Join(want, "marker.txt")); err != nil {
		t.Fatalf("marker not in task dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "marker.txt")); !os.IsNotExist(err) {
		t.Fatalf("legacy root workdir still wrote shared marker: err=%v", err)
	}
}

func TestShellExecutorRejectsInvalidTaskIDForDefaultWorkdir(t *testing.T) {
	root := t.TempDir()
	exec := &ShellExecutor{WorkdirRoot: root}
	for _, taskID := range []string{"", ".", "..", "../escape", "a/b", `a\b`} {
		t.Run(fmt.Sprintf("%q", taskID), func(t *testing.T) {
			snap := snapshotFor(t, model.TaskTypeShell, ShellConfig{Command: "true"})
			snap.TaskID = taskID
			result := exec.Execute(context.Background(), snap, &bytes.Buffer{})
			if result.Err == nil || !strings.Contains(result.Err.Error(), "task id") {
				t.Fatalf("task id %q error = %v, want invalid task id", taskID, result.Err)
			}
		})
	}
}

func TestShellExecutorSuccessAndEnv(t *testing.T) {
	t.Setenv("TEST_VALUE", "expanded")
	root := t.TempDir()
	exec := &ShellExecutor{WorkdirRoot: root}
	snap := snapshotFor(t, model.TaskTypeShell, ShellConfig{
		Command: `printf '%s\n' "$TEST_VALUE"`,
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

func TestShellExecutorHidesTickdEnvironment(t *testing.T) {
	t.Setenv("TICKD_ADMIN_KEY", "super-secret-admin-key")
	t.Setenv("TEST_PUBLIC_VALUE", "visible")
	exec := &ShellExecutor{WorkdirRoot: t.TempDir()}
	snap := snapshotFor(t, model.TaskTypeShell, ShellConfig{Command: "env"})
	var log bytes.Buffer
	result := exec.Execute(context.Background(), snap, &log)
	if result.Err != nil {
		t.Fatalf("execute: %v", result.Err)
	}
	if strings.Contains(log.String(), "super-secret-admin-key") || strings.Contains(log.String(), "TICKD_ADMIN_KEY") {
		t.Fatalf("tickd secret leaked into child environment: %q", log.String())
	}
	if !strings.Contains(log.String(), "TEST_PUBLIC_VALUE=visible") {
		t.Fatalf("expected public env var, log = %q", log.String())
	}
}

func TestShellExecutorDoesNotEvaluateEnvValues(t *testing.T) {
	marker := t.TempDir() + "/pwned"
	t.Setenv("TEST_INJECT", "$(touch "+marker+")")
	exec := &ShellExecutor{WorkdirRoot: t.TempDir()}
	snap := snapshotFor(t, model.TaskTypeShell, ShellConfig{Command: "echo ${ENV:TEST_INJECT}"})
	var log bytes.Buffer
	result := exec.Execute(context.Background(), snap, &log)
	if result.Err != nil {
		t.Fatalf("execute: %v", result.Err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("environment value was evaluated as shell code")
	}
	if !strings.Contains(log.String(), "$(touch "+marker+")") {
		t.Fatalf("unexpected output: %q", log.String())
	}
}

func TestShellExecutorRejectsReservedExpansion(t *testing.T) {
	t.Setenv("TICKD_ADMIN_KEY", "super-secret-admin-key")
	exec := &ShellExecutor{WorkdirRoot: t.TempDir()}
	snap := snapshotFor(t, model.TaskTypeShell, ShellConfig{Command: "echo ${ENV:TICKD_ADMIN_KEY}"})
	result := exec.Execute(context.Background(), snap, &bytes.Buffer{})
	if result.Err == nil {
		t.Fatal("expected reserved environment expansion to fail")
	}
	if strings.Contains(result.Err.Error(), "super-secret-admin-key") {
		t.Fatalf("error leaked secret: %v", result.Err)
	}
}

func TestShellExecutorDetachedChildDoesNotBlock(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid is not available")
	}
	exec := &ShellExecutor{WorkdirRoot: t.TempDir(), WaitDelay: 200 * time.Millisecond}
	snap := snapshotFor(t, model.TaskTypeShell, ShellConfig{Command: "setsid sleep 5 &"})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_ = exec.Execute(ctx, snap, &bytes.Buffer{})
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("detached child blocked execution for %s", elapsed)
	}
}

func TestShellExecutorDetachedChildExitZeroIsSuccess(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid is not available")
	}
	exec := &ShellExecutor{WorkdirRoot: t.TempDir(), WaitDelay: 100 * time.Millisecond}
	snap := snapshotFor(t, model.TaskTypeShell, ShellConfig{Command: "setsid sleep 2 &"})
	var log bytes.Buffer
	result := exec.Execute(context.Background(), snap, &log)
	if result.Err != nil {
		t.Fatalf("detached child must not fail the command: %v (log=%q)", result.Err, log.String())
	}
	if result.ExitCode == nil || *result.ExitCode != 0 {
		t.Fatalf("exit code = %v, want 0", result.ExitCode)
	}
	if !strings.Contains(log.String(), "background process") {
		t.Fatalf("log should record the detached child note: %q", log.String())
	}
}

func TestHTTPExecutorRedactsExpandedURL(t *testing.T) {
	t.Setenv("TEST_URL_SECRET", "super-secret-token")
	exec := &HTTPExecutor{}
	snap := snapshotFor(t, model.TaskTypeHTTP, HTTPConfig{
		Method: "GET", URL: "http://127.0.0.1:1/path/${ENV:TEST_URL_SECRET}",
		AllowPrivateNetworks: true,
	})
	var log bytes.Buffer
	result := exec.Execute(context.Background(), snap, &log)
	if result.Err == nil {
		t.Fatal("expected request failure")
	}
	if strings.Contains(result.Err.Error(), "super-secret-token") || strings.Contains(log.String(), "super-secret-token") {
		t.Fatalf("expanded secret leaked: err=%v log=%q", result.Err, log.String())
	}
}

func TestHTTPExecutorRejectsCrossHostRedirect(t *testing.T) {
	targetHit := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHit = true
	}))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer source.Close()

	exec := &HTTPExecutor{}
	snap := snapshotFor(t, model.TaskTypeHTTP, HTTPConfig{
		Method: "GET", URL: source.URL, FollowRedirects: true, AllowPrivateNetworks: true,
	})
	result := exec.Execute(context.Background(), snap, &bytes.Buffer{})
	if result.Err == nil {
		t.Fatal("expected cross-host redirect to be rejected")
	}
	if result.Retryable {
		t.Fatal("cross-host redirect policy error must not be retryable")
	}
	if targetHit {
		t.Fatal("cross-host redirect target was contacted")
	}
}

func TestHTTPExecutorHidesReservedTICKDEnv(t *testing.T) {
	t.Setenv("TICKD_TEST_SECRET", "super-secret")
	exec := &HTTPExecutor{}
	snap := snapshotFor(t, model.TaskTypeHTTP, HTTPConfig{
		Method: "GET", URL: "http://127.0.0.1:1/${ENV:TICKD_TEST_SECRET}",
		AllowPrivateNetworks: true,
	})
	var log bytes.Buffer
	result := exec.Execute(context.Background(), snap, &log)
	if result.Err == nil {
		t.Fatal("expected reserved TICKD_ env expansion to fail")
	}
	if strings.Contains(result.Err.Error(), "super-secret") || strings.Contains(log.String(), "super-secret") {
		t.Fatalf("reserved env leaked: err=%v log=%q", result.Err, log.String())
	}
}

func TestHTTPRedirectRejectsHTTPSDowngrade(t *testing.T) {
	via := []*http.Request{
		httptest.NewRequest(http.MethodGet, "http://example.com/", nil),
		httptest.NewRequest(http.MethodGet, "https://example.com/", nil),
	}
	next := httptest.NewRequest(http.MethodGet, "http://example.com/next", nil)
	if err := checkHTTPRedirect(next, via, true, nil); err == nil {
		t.Fatal("expected https to http redirect to be rejected")
	}
}

func TestIsDeniedIP(t *testing.T) {
	for _, raw := range []string{"0.0.0.1", "127.0.0.1", "10.1.2.3", "172.16.0.1", "192.168.1.1", "169.254.1.1", "192.88.99.1", "::1", "::127.0.0.1", "fd00::1", "64:ff9b::a9fe:a9fe", "64:ff9b:1::1", "2002:a9fe:a9fe::1", "2001:db8::1"} {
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

func TestValidateHTTPRejectsUnsafeConfigs(t *testing.T) {
	cases := []struct {
		name string
		cfg  HTTPConfig
	}{
		{"unsupported scheme", HTTPConfig{Method: "GET", URL: "file:///etc/passwd"}},
		{"userinfo", HTTPConfig{Method: "GET", URL: "http://user:pass@example.com/"}},
		{"unsupported method", HTTPConfig{Method: "TRACE", URL: "https://example.com/"}},
		{"header line break", HTTPConfig{Method: "GET", URL: "https://example.com/", Headers: map[string]string{"X-Test": "a\r\nb"}}},
		{"host header", HTTPConfig{Method: "GET", URL: "https://example.com/", Headers: map[string]string{"Host": "evil.example"}}},
		{"expected status out of range", HTTPConfig{Method: "GET", URL: "https://example.com/", ExpectedStatus: []int{700}}},
		{"body too large", HTTPConfig{Method: "POST", URL: "https://example.com/", Body: strings.Repeat("x", maxHTTPBodyBytes+1)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.cfg)
			if err != nil {
				t.Fatal(err)
			}
			if err := ValidateConfig(model.TaskTypeHTTP, raw, t.TempDir(), nil); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}

	valid, err := json.Marshal(HTTPConfig{Method: "GET", URL: "https://example.com/"})
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateConfig(model.TaskTypeHTTP, valid, t.TempDir(), nil); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
}

func TestValidHeaderName(t *testing.T) {
	valid := []string{"Content-Type", "X-Trace", "x-api-key", "A!#$%&'*+-.^_`|~"}
	for _, name := range valid {
		if !validHeaderName(name) {
			t.Fatalf("validHeaderName(%q) = false", name)
		}
	}
	invalid := []string{"", "Bad Header", "Host", "content-length", "Bad\r\nName"}
	for _, name := range invalid {
		if validHeaderName(name) {
			t.Fatalf("validHeaderName(%q) = true", name)
		}
	}
}
