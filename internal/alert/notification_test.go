package alert

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tickd/internal/config"
)

func TestNotifyHubConfigured(t *testing.T) {
	var nilDispatcher *Dispatcher
	if nilDispatcher.NotifyHubConfigured() {
		t.Fatal("nil dispatcher should not be configured")
	}
	d := New(config.Config{}, nil, nil)
	if d.NotifyHubConfigured() {
		t.Fatal("new dispatcher should not be configured")
	}
	d.ConfigureNotifyHub(&NotifyHubConfig{BaseURL: "https://notify.example.com", SendKey: "nh_send_test", Timeout: time.Second})
	if !d.NotifyHubConfigured() {
		t.Fatal("dispatcher should be configured")
	}
	d.ConfigureNotifyHub(nil)
	if d.NotifyHubConfigured() {
		t.Fatal("dispatcher should be unconfigured after clear")
	}
}

func TestSendNotificationUnconfigured(t *testing.T) {
	notification := Notification{
		Title: "title", Content: "content", Severity: "warning",
		Metadata: map[string]any{"event": "failure_digest"},
	}
	if err := (*Dispatcher)(nil).SendNotification(context.Background(), notification, "key-1"); !errors.Is(err, ErrNotifyHubUnconfigured) {
		t.Fatalf("nil dispatcher error = %v, want ErrNotifyHubUnconfigured", err)
	}
	d := New(config.Config{}, nil, nil)
	if err := d.SendNotification(context.Background(), notification, "key-1"); !errors.Is(err, ErrNotifyHubUnconfigured) {
		t.Fatalf("unconfigured error = %v, want ErrNotifyHubUnconfigured", err)
	}
}

func TestSendNotificationRequestFormat(t *testing.T) {
	requests := make(chan capturedNotifyHubRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests <- capturedNotifyHubRequest{
			method: r.Method, path: r.URL.Path, headers: r.Header.Clone(), body: body,
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"status":"skipped"}`))
	}))
	defer server.Close()

	d := New(config.Config{}, nil, nil)
	d.ConfigureNotifyHub(&NotifyHubConfig{BaseURL: server.URL, SendKey: "nh_send_test", Timeout: 2 * time.Second})
	notification := Notification{
		Title: "[tickd] 每日异常任务汇总（1 个待处理）", Content: "body line",
		Severity: "warning", Metadata: map[string]any{"event": "failure_digest", "task_count": 1},
	}
	if err := d.SendNotification(context.Background(), notification, "tickd-failure-digest-2026-12-26"); err != nil {
		t.Fatalf("SendNotification() error = %v", err)
	}
	captured := <-requests
	if captured.method != http.MethodPost || captured.path != "/api/v1/notifications" {
		t.Fatalf("request = %s %s", captured.method, captured.path)
	}
	if got := captured.headers.Get("X-API-Key"); got != "nh_send_test" {
		t.Fatalf("X-API-Key = %q", got)
	}
	if got := captured.headers.Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q", got)
	}
	if got := captured.headers.Get("Idempotency-Key"); got != "tickd-failure-digest-2026-12-26" {
		t.Fatalf("Idempotency-Key = %q", got)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(captured.body, &raw); err != nil {
		t.Fatal(err)
	}
	if len(raw) != 4 {
		t.Fatalf("body fields = %v, want 4", raw)
	}
	for _, field := range []string{"title", "content", "severity", "metadata"} {
		if _, ok := raw[field]; !ok {
			t.Fatalf("body missing %s", field)
		}
	}
	if _, ok := raw["channels"]; ok {
		t.Fatalf("body must not include channels: %s", captured.body)
	}
	var got Notification
	if err := json.Unmarshal(captured.body, &got); err != nil {
		t.Fatal(err)
	}
	if got.Title != notification.Title || got.Content != notification.Content || got.Severity != notification.Severity {
		t.Fatalf("notification = %+v", got)
	}
	if got.Metadata["event"] != "failure_digest" || got.Metadata["task_count"] != float64(1) {
		t.Fatalf("metadata = %#v", got.Metadata)
	}
}

func TestSendNotificationRetriesAndErrors(t *testing.T) {
	replaceWaitBeforeRetry(t, func(context.Context, time.Duration) bool { return true })

	t.Run("retries and reuses idempotency key", func(t *testing.T) {
		var calls atomic.Int32
		keys := make(chan string, 4)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			keys <- r.Header.Get("Idempotency-Key")
			call := calls.Add(1)
			if call == 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			if call == 2 {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"status":"success"}`))
		}))
		defer server.Close()
		d := New(config.Config{}, nil, nil)
		d.ConfigureNotifyHub(&NotifyHubConfig{BaseURL: server.URL, SendKey: "key", Timeout: time.Second})
		if err := d.SendNotification(context.Background(), Notification{Title: "t", Content: "c", Severity: "warning"}, "idem-key"); err != nil {
			t.Fatalf("SendNotification() error = %v", err)
		}
		if calls.Load() != 3 {
			t.Fatalf("calls = %d, want 3", calls.Load())
		}
		close(keys)
		for key := range keys {
			if key != "idem-key" {
				t.Fatalf("idempotency key = %q", key)
			}
		}
	})

	t.Run("permanent error is sanitized and not retried", func(t *testing.T) {
		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"nh_sensitive_secret body-secret"}`))
		}))
		defer server.Close()
		d := New(config.Config{}, nil, nil)
		d.ConfigureNotifyHub(&NotifyHubConfig{BaseURL: server.URL, SendKey: "nh_sensitive_secret", Timeout: time.Second})
		err := d.SendNotification(context.Background(), Notification{Title: "t", Content: "c", Severity: "warning"}, "idem-key")
		if err == nil {
			t.Fatal("expected error")
		}
		if calls.Load() != 1 {
			t.Fatalf("calls = %d, want 1", calls.Load())
		}
		if strings.Contains(err.Error(), "nh_sensitive_secret") || strings.Contains(err.Error(), "body-secret") {
			t.Fatalf("error leaked sensitive content: %v", err)
		}
	})

	for _, tc := range []struct {
		name string
		body string
	}{
		{"partial status", `{"status":"partial"}`},
		{"invalid json", `not-json`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			d := New(config.Config{}, nil, nil)
			d.ConfigureNotifyHub(&NotifyHubConfig{BaseURL: server.URL, SendKey: "key", Timeout: time.Second})
			if err := d.SendNotification(context.Background(), Notification{Title: "t", Content: "c", Severity: "warning"}, "idem-key"); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}
