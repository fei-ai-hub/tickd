package alert

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"tickd/internal/config"
	"tickd/internal/metrics"
)

func replaceWaitBeforeRetry(t *testing.T, fn func(context.Context, time.Duration) bool) {
	t.Helper()
	old := waitBeforeRetry
	waitBeforeRetry = fn
	t.Cleanup(func() { waitBeforeRetry = old })
}

type capturedNotifyHubRequest struct {
	method  string
	path    string
	headers http.Header
	body    []byte
}

func TestNotifyHubRequestFormat(t *testing.T) {
	requests := make(chan capturedNotifyHubRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests <- capturedNotifyHubRequest{
			method:  r.Method,
			path:    r.URL.Path,
			headers: r.Header.Clone(),
			body:    body,
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"status":"success"}`))
	}))
	defer server.Close()

	cfg := &NotifyHubConfig{
		BaseURL: server.URL,
		SendKey: "nh_send_test",
		Timeout: 2 * time.Second,
	}
	d := New(config.Config{}, nil, nil)
	d.ConfigureNotifyHub(cfg)
	loaded := d.notifyHub.Load()
	if loaded == nil {
		t.Fatal("notify-hub config was not stored")
	}

	exitCode := 1
	payload := Payload{
		Event:      "run_failed",
		OccurredAt: "2026-12-16T08:00:00Z",
		Task:       TaskInfo{ID: "task-1", Name: "backup", Type: "shell"},
		Run: RunInfo{
			ID:         "run-1",
			Status:     "failed",
			Attempt:    2,
			ExitCode:   &exitCode,
			DurationMS: 1234,
		},
		LogTail: "line1\nline2",
	}
	if err := d.deliverNotifyHub(context.Background(), payload, *loaded); err != nil {
		t.Fatalf("deliverNotifyHub() error = %v", err)
	}

	var captured capturedNotifyHubRequest
	select {
	case captured = <-requests:
	case <-time.After(2 * time.Second):
		t.Fatal("notify-hub server did not receive a request")
	}

	if captured.method != http.MethodPost {
		t.Errorf("method = %q, want POST", captured.method)
	}
	if captured.path != "/api/v1/notifications" {
		t.Errorf("path = %q, want /api/v1/notifications", captured.path)
	}
	if got := captured.headers.Get("X-API-Key"); got != "nh_send_test" {
		t.Errorf("X-API-Key = %q, want nh_send_test", got)
	}
	if got := captured.headers.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	if got := captured.headers.Get("User-Agent"); got != "tickd/0.1" {
		t.Errorf("User-Agent = %q, want tickd/0.1", got)
	}
	if got := captured.headers.Get("Idempotency-Key"); got != "tickd-run_failed-run-1" {
		t.Errorf("Idempotency-Key = %q, want tickd-run_failed-run-1", got)
	}

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(captured.body, &raw); err != nil {
		t.Fatalf("unmarshal request body: %v (body=%s)", err, captured.body)
	}
	for _, key := range []string{"title", "content", "severity", "metadata"} {
		if _, ok := raw[key]; !ok {
			t.Errorf("request body missing %q field", key)
		}
	}
	if _, ok := raw["channels"]; ok {
		t.Errorf("request body must not include channels: %s", captured.body)
	}
	if len(raw) != 4 {
		t.Errorf("request body has %d fields, want 4: %s", len(raw), captured.body)
	}

	var got struct {
		Title    string         `json:"title"`
		Content  string         `json:"content"`
		Severity string         `json:"severity"`
		Metadata map[string]any `json:"metadata"`
	}
	if err := json.Unmarshal(captured.body, &got); err != nil {
		t.Fatalf("unmarshal request body: %v", err)
	}
	if got.Title != "[tickd] backup run_failed" {
		t.Errorf("title = %q, want [tickd] backup run_failed", got.Title)
	}
	if got.Severity != "critical" {
		t.Errorf("severity = %q, want critical", got.Severity)
	}
	for _, want := range []string{
		"task-1", "backup", "shell",
		"run-1", "failed", "attempt: 2", "exit_code: 1", "duration_ms: 1234",
		"log tail:", "line1\nline2",
	} {
		if !strings.Contains(got.Content, want) {
			t.Errorf("content missing %q: %s", want, got.Content)
		}
	}

	wantMetadata := map[string]any{
		"source":      "tickd",
		"event":       "run_failed",
		"occurred_at": "2026-12-16T08:00:00Z",
		"task_id":     "task-1",
		"task_name":   "backup",
		"task_type":   "shell",
		"run_id":      "run-1",
		"status":      "failed",
		"attempt":     float64(2),
		"exit_code":   float64(1),
		"duration_ms": float64(1234),
		"misfire":     false,
	}
	if !reflect.DeepEqual(got.Metadata, wantMetadata) {
		t.Errorf("metadata = %#v, want %#v", got.Metadata, wantMetadata)
	}
}

func TestNotifyHubSeverityAndTruncation(t *testing.T) {
	severityCases := []struct {
		event string
		want  string
	}{
		{event: "run_failed", want: "critical"},
		{event: "run_interrupted", want: "warning"},
		{event: "run_succeeded", want: "info"},
		{event: "unknown_event", want: "warning"},
	}
	for _, tc := range severityCases {
		n := buildNotifyHubNotification(Payload{Event: tc.event})
		if n.Severity != tc.want {
			t.Errorf("event %q severity = %q, want %q", tc.event, n.Severity, tc.want)
		}
	}

	exitCode := 1
	httpStatus := 503
	longPayload := Payload{
		Event:      "run_failed",
		OccurredAt: "2026-12-16T08:00:00Z",
		Task:       TaskInfo{ID: "task-1", Name: strings.Repeat("告", 250), Type: "shell"},
		Run: RunInfo{
			ID:         "run-1",
			Status:     "failed",
			Attempt:    1,
			ExitCode:   &exitCode,
			HTTPStatus: &httpStatus,
			DurationMS: 10,
			Misfire:    true,
		},
		LogTail: strings.Repeat("日", 100001),
	}
	n := buildNotifyHubNotification(longPayload)
	if got := utf8.RuneCountInString(n.Title); got != 200 {
		t.Errorf("title rune count = %d, want 200", got)
	}
	if !utf8.ValidString(n.Title) {
		t.Error("title is not valid UTF-8")
	}
	if !strings.HasPrefix(n.Title, "[tickd] ") {
		t.Errorf("title = %q, want prefix [tickd] ", n.Title)
	}
	if got := utf8.RuneCountInString(n.Content); got != 100000 {
		t.Errorf("content rune count = %d, want 100000", got)
	}
	if !utf8.ValidString(n.Content) {
		t.Error("content is not valid UTF-8")
	}
	if n.Metadata["http_status"] != httpStatus {
		t.Errorf("metadata http_status = %#v, want %d", n.Metadata["http_status"], httpStatus)
	}
	if n.Metadata["misfire"] != true {
		t.Errorf("metadata misfire = %#v, want true", n.Metadata["misfire"])
	}

	short := buildNotifyHubNotification(Payload{Event: "run_failed", LogTail: "line1\nline2"})
	if !strings.Contains(short.Content, "\nlog tail:\nline1\nline2") {
		t.Errorf("content missing appended log tail: %q", short.Content)
	}
	noTail := buildNotifyHubNotification(Payload{Event: "run_failed"})
	if strings.Contains(noTail.Content, "log tail:") {
		t.Errorf("content unexpectedly has log tail: %q", noTail.Content)
	}
	if _, ok := noTail.Metadata["exit_code"]; ok {
		t.Error("metadata unexpectedly has exit_code when task exit code is nil")
	}
	if _, ok := noTail.Metadata["http_status"]; ok {
		t.Error("metadata unexpectedly has http_status when run http status is nil")
	}
}

func TestNotifyHubResponseHandling(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		wantErr bool
	}{
		{name: "201 success", status: http.StatusCreated, body: `{"status":"success"}`, wantErr: false},
		{name: "201 skipped", status: http.StatusCreated, body: `{"status":"skipped"}`, wantErr: false},
		{name: "201 partial", status: http.StatusCreated, body: `{"status":"partial"}`, wantErr: true},
		{name: "201 failed", status: http.StatusCreated, body: `{"status":"failed"}`, wantErr: true},
		{name: "201 processing", status: http.StatusCreated, body: `{"status":"processing"}`, wantErr: true},
		{name: "201 missing status", status: http.StatusCreated, body: `{}`, wantErr: true},
		{name: "201 invalid json", status: http.StatusCreated, body: `not-json`, wantErr: true},
		{name: "400 bad request", status: http.StatusBadRequest, body: `{"error":"bad"}`, wantErr: true},
		{name: "401 unauthorized", status: http.StatusUnauthorized, body: `{"error":"unauthorized"}`, wantErr: true},
		{name: "403 forbidden", status: http.StatusForbidden, body: `{}`, wantErr: true},
		{name: "404 not found", status: http.StatusNotFound, body: `{}`, wantErr: true},
		{name: "409 conflict", status: http.StatusConflict, body: `{}`, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			replaceWaitBeforeRetry(t, func(ctx context.Context, delay time.Duration) bool {
				t.Errorf("unexpected retry after %v", delay)
				return true
			})

			d := New(config.Config{}, nil, nil)
			cfg := NotifyHubConfig{
				BaseURL: server.URL,
				SendKey: "nh_send_test",
				Timeout: 2 * time.Second,
			}
			err := d.deliverNotifyHub(context.Background(), Payload{
				Event: "run_failed",
				Task:  TaskInfo{Name: "backup"},
				Run:   RunInfo{ID: "run-1", Status: "failed"},
			}, cfg)
			if tc.wantErr && err == nil {
				t.Fatal("deliverNotifyHub() error = nil, want error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("deliverNotifyHub() error = %v, want nil", err)
			}
			if got := hits.Load(); got != 1 {
				t.Fatalf("server hits = %d, want 1", got)
			}
		})
	}
}

func TestNotifyHubErrorsDoNotLeakSecretsOrResponseBody(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
	}{
		{name: "non-201 body", status: http.StatusUnauthorized, body: `{"error":"nh_send_test secret-response-body"}`},
		{name: "unexpected 201 status", status: http.StatusCreated, body: `{"status":"secret-status"}`},
		{name: "invalid 201 body", status: http.StatusCreated, body: `secret-response-body`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			d := New(config.Config{}, nil, nil)
			err := d.deliverNotifyHub(context.Background(), Payload{
				Event: "run_failed",
				Run:   RunInfo{ID: "run-1", Status: "failed"},
			}, NotifyHubConfig{
				BaseURL: server.URL,
				SendKey: "nh_send_test",
				Timeout: 2 * time.Second,
			})
			if err == nil {
				t.Fatal("deliverNotifyHub() error = nil, want error")
			}
			if strings.Contains(err.Error(), "secret-response-body") {
				t.Errorf("error leaked response body: %v", err)
			}
			if strings.Contains(err.Error(), "secret-status") {
				t.Errorf("error leaked response status value: %v", err)
			}
			if strings.Contains(err.Error(), "nh_send_test") {
				t.Errorf("error leaked send key: %v", err)
			}
		})
	}
}

func TestNotifyHubRouteErrorCodeIsSanitized(t *testing.T) {
	cases := []struct {
		code string
	}{
		{code: "route_not_configured"},
		{code: "route_unavailable"},
		{code: "route_disabled"},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":{"code":"` + tc.code + `","message":"secret route detail nh_send_test"}}`))
			}))
			defer server.Close()

			d := New(config.Config{}, nil, nil)
			err := d.deliverNotifyHub(context.Background(), Payload{
				Event: "run_failed",
				Run:   RunInfo{ID: "run-1", Status: "failed"},
			}, NotifyHubConfig{
				BaseURL: server.URL,
				SendKey: "nh_send_test",
				Timeout: 2 * time.Second,
			})
			if err == nil {
				t.Fatal("deliverNotifyHub() error = nil, want error")
			}
			if !strings.Contains(err.Error(), tc.code) || !strings.Contains(err.Error(), "HTTP 403") {
				t.Fatalf("error = %v, want route code and HTTP 403", err)
			}
			for _, leaked := range []string{"secret route detail", "nh_send_test"} {
				if strings.Contains(err.Error(), leaked) {
					t.Fatalf("error leaked %q: %v", leaked, err)
				}
			}
		})
	}
}

func TestNotifyHubRetriesAndRetryAfter(t *testing.T) {
	runRetryCase := func(t *testing.T, status int, retryAfter string, wantDelays []time.Duration) {
		t.Helper()
		var hits atomic.Int32
		var mu sync.Mutex
		var keys []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			mu.Lock()
			keys = append(keys, r.Header.Get("Idempotency-Key"))
			mu.Unlock()
			if retryAfter != "" {
				w.Header().Set("Retry-After", retryAfter)
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"status":"failed"}`))
		}))
		defer server.Close()

		var delays []time.Duration
		replaceWaitBeforeRetry(t, func(ctx context.Context, delay time.Duration) bool {
			delays = append(delays, delay)
			return true
		})

		d := New(config.Config{}, nil, nil)
		cfg := NotifyHubConfig{
			BaseURL: server.URL,
			SendKey: "nh_send_test",
			Timeout: 2 * time.Second,
		}
		err := d.deliverNotifyHub(context.Background(), Payload{
			Event: "run_failed",
			Task:  TaskInfo{Name: "backup"},
			Run:   RunInfo{ID: "run-1", Status: "failed"},
		}, cfg)
		if err == nil {
			t.Fatal("deliverNotifyHub() error = nil, want error")
		}
		if got := hits.Load(); got != maxAttempts {
			t.Fatalf("server hits = %d, want %d", got, maxAttempts)
		}
		if !reflect.DeepEqual(delays, wantDelays) {
			t.Fatalf("retry delays = %v, want %v", delays, wantDelays)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(keys) != maxAttempts {
			t.Fatalf("captured %d idempotency keys, want %d", len(keys), maxAttempts)
		}
		for i, key := range keys {
			if key != "tickd-run_failed-run-1" {
				t.Errorf("request %d Idempotency-Key = %q, want tickd-run_failed-run-1", i, key)
			}
		}
	}

	t.Run("500 retries with 1s and 2s backoff", func(t *testing.T) {
		runRetryCase(t, http.StatusInternalServerError, "", []time.Duration{time.Second, 2 * time.Second})
	})
	t.Run("429 Retry-After overrides backoff", func(t *testing.T) {
		runRetryCase(t, http.StatusTooManyRequests, "7", []time.Duration{7 * time.Second, 7 * time.Second})
	})
	t.Run("429 Retry-After below backoff keeps backoff", func(t *testing.T) {
		runRetryCase(t, http.StatusTooManyRequests, "1", []time.Duration{time.Second, 2 * time.Second})
	})
	t.Run("429 Retry-After capped at 30s", func(t *testing.T) {
		runRetryCase(t, http.StatusTooManyRequests, "120", []time.Duration{30 * time.Second, 30 * time.Second})
	})
}

func TestNotifyHubRedirectNotFollowed(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"status":"success"}`))
	}))
	defer target.Close()
	var sourceHits atomic.Int32
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sourceHits.Add(1)
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer source.Close()

	replaceWaitBeforeRetry(t, func(ctx context.Context, delay time.Duration) bool {
		t.Errorf("unexpected retry after %v", delay)
		return true
	})

	d := New(config.Config{}, nil, nil)
	cfg := NotifyHubConfig{
		BaseURL: source.URL,
		SendKey: "nh_send_test",
		Timeout: 2 * time.Second,
	}
	if err := d.deliverNotifyHub(context.Background(), Payload{
		Event: "run_failed",
		Task:  TaskInfo{Name: "backup"},
		Run:   RunInfo{ID: "run-1", Status: "failed"},
	}, cfg); err == nil {
		t.Fatal("expected redirect to be rejected")
	}
	if got := targetHits.Load(); got != 0 {
		t.Fatalf("redirect target hits = %d, want 0", got)
	}
	if got := sourceHits.Load(); got != 1 {
		t.Fatalf("source hits = %d, want 1", got)
	}
}

func TestConfigureNotifyHubCopiesAndDefaults(t *testing.T) {
	d := New(config.Config{}, nil, nil)
	cfg := &NotifyHubConfig{
		BaseURL: "https://notify.example",
		SendKey: "nh_send_test",
	}
	d.ConfigureNotifyHub(cfg)
	cfg.BaseURL = "https://mutated.example"

	stored := d.notifyHub.Load()
	if stored == nil {
		t.Fatal("notify-hub config was not stored")
	}
	if stored.BaseURL != "https://notify.example" {
		t.Errorf("stored BaseURL = %q, want original value", stored.BaseURL)
	}
	if stored.Timeout != 25*time.Second {
		t.Errorf("stored Timeout = %v, want 25s", stored.Timeout)
	}
	if !d.Enabled() {
		t.Fatal("dispatcher with notify-hub config should be enabled")
	}
	d.ConfigureNotifyHub(nil)
	if d.Enabled() {
		t.Fatal("dispatcher should be disabled after clearing notify-hub config")
	}
}

func TestNotifyHubRuntimeEnableAndBothTargets(t *testing.T) {
	t.Run("runtime enable", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		m := metrics.New(nil, nil)
		d := New(config.Config{}, nil, m)
		d.Start(ctx)
		if d.Enabled() {
			t.Fatal("empty dispatcher should be disabled")
		}
		if d.Enqueue(Payload{Event: "run_failed"}) {
			t.Fatal("disabled dispatcher should reject payload")
		}

		hit := make(chan struct{}, 1)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"status":"success"}`))
			select {
			case hit <- struct{}{}:
			default:
			}
		}))
		defer server.Close()

		d.ConfigureNotifyHub(&NotifyHubConfig{
			BaseURL: server.URL,
			SendKey: "nh_send_test",
			Timeout: 2 * time.Second,
		})
		if !d.Enabled() {
			t.Fatal("dispatcher with notify-hub config should be enabled")
		}
		if !d.Enqueue(Payload{
			Event: "run_failed",
			Task:  TaskInfo{Name: "backup"},
			Run:   RunInfo{ID: "run-1", Status: "failed"},
		}) {
			t.Fatal("enabled dispatcher should accept payload")
		}
		select {
		case <-hit:
		case <-time.After(3 * time.Second):
			t.Fatal("notify-hub server was not contacted after runtime enable")
		}
		waitForAlertDelivery(t, m, "notify_hub", "success", 3*time.Second)

		d.ConfigureNotifyHub(nil)
		if d.Enabled() {
			t.Fatal("dispatcher should be disabled after clearing notify-hub without webhook")
		}
		if d.Enqueue(Payload{}) {
			t.Fatal("dispatcher should reject payload after notify-hub disabled")
		}
	})

	t.Run("webhook and notify-hub both deliver", func(t *testing.T) {
		replaceWaitBeforeRetry(t, func(ctx context.Context, delay time.Duration) bool {
			return true
		})

		var webhookHits atomic.Int32
		webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			webhookHits.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer webhook.Close()

		var notifyHits atomic.Int32
		notify := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			notifyHits.Add(1)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"status":"success"}`))
		}))
		defer notify.Close()

		d := New(config.Config{
			AlertWebhookURL:    webhook.URL,
			AlertWebhookSecret: "0123456789abcdef",
			AlertTimeout:       2 * time.Second,
		}, nil, nil)
		d.ConfigureNotifyHub(&NotifyHubConfig{
			BaseURL: notify.URL,
			SendKey: "nh_send_test",
			Timeout: 2 * time.Second,
		})
		if !d.Enabled() {
			t.Fatal("dispatcher with both targets should be enabled")
		}

		d.deliver(context.Background(), Payload{
			Event: "run_failed",
			Task:  TaskInfo{Name: "backup"},
			Run:   RunInfo{ID: "run-1", Status: "failed"},
		})
		if got := webhookHits.Load(); got != maxAttempts {
			t.Errorf("webhook hits = %d, want %d", got, maxAttempts)
		}
		if got := notifyHits.Load(); got != 1 {
			t.Errorf("notify-hub hits = %d, want 1", got)
		}

		d.ConfigureNotifyHub(nil)
		if !d.Enabled() {
			t.Fatal("webhook should keep dispatcher enabled after clearing notify-hub")
		}
	})
}

func TestListNotifyHubChannels(t *testing.T) {
	type captured struct {
		method string
		path   string
		key    string
		accept string
	}
	requests := make(chan captured, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- captured{method: r.Method, path: r.URL.Path, key: r.Header.Get("X-API-Key"), accept: r.Header.Get("Accept")}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"route_id":"route-1","route_name":"production","route_enabled":true,"channels":[{"id":"ch-1","name":"ops-mail","type":"email","min_severity":"warning"},{"id":"ch-2","name":"ops-webhook","type":"webhook","min_severity":"info"}]}`))
	}))
	defer server.Close()

	channels, err := ListNotifyHubChannels(context.Background(), server.URL+"/", "nh_send_channels_secret", 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	want := []NotifyHubChannel{
		{ID: "ch-1", Name: "ops-mail", Type: "email", MinSeverity: "warning"},
		{ID: "ch-2", Name: "ops-webhook", Type: "webhook", MinSeverity: "info"},
	}
	if !reflect.DeepEqual(channels, want) {
		t.Fatalf("channels = %+v, want %+v", channels, want)
	}
	req := <-requests
	if req.method != http.MethodGet || req.path != "/api/v1/send/context" ||
		req.key != "nh_send_channels_secret" || req.accept != "application/json" {
		t.Fatalf("request = %+v", req)
	}
}

func TestListNotifyHubChannelsDoesNotFollowRedirect(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"route_enabled":true,"channels":[]}`))
	}))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/api/v1/send/context", http.StatusFound)
	}))
	defer redirect.Close()

	_, err := ListNotifyHubChannels(context.Background(), redirect.URL, "nh_send_redirect_secret", 2*time.Second)
	if err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Fatalf("redirect error = %v, want HTTP 302", err)
	}
	if strings.Contains(err.Error(), "nh_send_redirect_secret") {
		t.Fatalf("redirect error leaked secret: %v", err)
	}
	if hits := targetHits.Load(); hits != 0 {
		t.Fatalf("redirect target hits = %d, want 0", hits)
	}
}

func TestListNotifyHubChannelsErrorsAreSanitized(t *testing.T) {
	const secret = "nh_send_error_secret"
	cases := []struct {
		name       string
		status     int
		body       string
		wantErrSub string
	}{
		{name: "http 401", status: http.StatusUnauthorized, body: `{"error":"bad key ` + secret + `"}`, wantErrSub: "HTTP 401"},
		{name: "http 403 route code", status: http.StatusForbidden, body: `{"error":{"code":"route_not_configured","message":"` + secret + `"}}`, wantErrSub: "route_not_configured (HTTP 403)"},
		{name: "http 403 unknown code", status: http.StatusForbidden, body: `{"error":{"code":"secret_` + secret + `"}}`, wantErrSub: "HTTP 403"},
		{name: "invalid json", status: http.StatusOK, body: `not-json`, wantErrSub: "invalid response body"},
		{name: "empty object", status: http.StatusOK, body: `{}`, wantErrSub: "invalid response body"},
		{name: "null body", status: http.StatusOK, body: `null`, wantErrSub: "invalid response body"},
		{name: "missing route_enabled", status: http.StatusOK, body: `{"channels":[]}`, wantErrSub: "invalid response body"},
		{name: "missing channels", status: http.StatusOK, body: `{"route_enabled":true}`, wantErrSub: "invalid response body"},
		{name: "null route_enabled", status: http.StatusOK, body: `{"route_enabled":null,"channels":[]}`, wantErrSub: "invalid response body"},
		{name: "null channels", status: http.StatusOK, body: `{"route_enabled":true,"channels":null}`, wantErrSub: "invalid response body"},
		{name: "non-bool route_enabled", status: http.StatusOK, body: `{"route_enabled":"yes","channels":[]}`, wantErrSub: "invalid response body"},
		{name: "too large", status: http.StatusOK, body: strings.Repeat("x", (1<<20)+1), wantErrSub: "too large"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			_, err := ListNotifyHubChannels(context.Background(), server.URL, secret, 2*time.Second)
			if err == nil || !strings.Contains(err.Error(), tc.wantErrSub) {
				t.Fatalf("error = %v, want substring %q", err, tc.wantErrSub)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error leaked secret: %v", err)
			}
		})
	}
}

func TestListNotifyHubChannelsAcceptsEmptyChannels(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"route_enabled":true,"route_id":"route-1","route_name":"production","channels":[]}`))
	}))
	defer server.Close()
	channels, err := ListNotifyHubChannels(context.Background(), server.URL, "nh_send_empty_secret", 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if channels == nil || len(channels) != 0 {
		t.Fatalf("channels = %#v, want non-nil empty slice", channels)
	}
}

func TestListNotifyHubChannelsInactiveRouteCodes(t *testing.T) {
	const secret = "nh_send_inactive_route_secret"
	cases := []struct {
		name     string
		body     string
		wantCode string
	}{
		{
			name:     "unbound legacy key",
			body:     `{"route_id":"","route_name":"","route_enabled":false,"channels":[]}`,
			wantCode: "route_not_configured",
		},
		{
			name:     "missing or foreign route",
			body:     `{"route_id":"route-1","route_name":"","route_enabled":false,"channels":[]}`,
			wantCode: "route_unavailable",
		},
		{
			name:     "disabled route",
			body:     `{"route_id":"route-1","route_name":"production","route_enabled":false,"channels":[]}`,
			wantCode: "route_disabled",
		},
		{
			name:     "disabled route ignores stale channels",
			body:     `{"route_id":"route-1","route_name":"production","route_enabled":false,"channels":[{"id":"ch-1","name":"ops-mail","type":"email","min_severity":"warning"}]}`,
			wantCode: "route_disabled",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			channels, err := ListNotifyHubChannels(context.Background(), server.URL, secret, 2*time.Second)
			if err == nil || !strings.Contains(err.Error(), tc.wantCode) ||
				!strings.Contains(err.Error(), "route_enabled=false") {
				t.Fatalf("error = %v, want code %q and route_enabled=false", err, tc.wantCode)
			}
			if channels != nil {
				t.Fatalf("channels = %#v, want nil for inactive route", channels)
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("error leaked secret: %v", err)
			}
		})
	}
}

func TestListNotifyHubChannelsTimesOut(t *testing.T) {
	const secret = "nh_send_timeout_secret"
	block := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-block
	}))
	defer func() {
		close(block)
		server.Close()
	}()
	start := time.Now()
	_, err := ListNotifyHubChannels(context.Background(), server.URL, secret, 50*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("timeout error = %v, want timed out", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("timeout took %s, want under 500ms", elapsed)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("timeout error leaked secret: %v", err)
	}
}

func TestListNotifyHubChannelsSanitizesNetworkError(t *testing.T) {
	const secret = "nh_send_network_secret"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	serverURL := server.URL
	server.Close()
	_, err := ListNotifyHubChannels(context.Background(), serverURL, secret, 2*time.Second)
	if err == nil {
		t.Fatal("expected network error")
	}
	if !strings.Contains(err.Error(), "request failed") {
		t.Fatalf("network error = %v, want sanitized request failed", err)
	}
	for _, leaked := range []string{secret, "127.0.0.1", "connection refused"} {
		if strings.Contains(err.Error(), leaked) {
			t.Fatalf("network error leaked %q: %v", leaked, err)
		}
	}
}
