package alert

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tickd/internal/config"
	"tickd/internal/metrics"
)

func alertDeliveryCount(t *testing.T, m *metrics.Metrics, target, result string) float64 {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("metrics scrape status = %d, want 200", rec.Code)
	}
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		if !strings.HasPrefix(line, "tickd_alert_deliveries_total{") {
			continue
		}
		if !strings.Contains(line, `target="`+target+`"`) || !strings.Contains(line, `result="`+result+`"`) {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			t.Fatalf("unexpected metric line %q", line)
		}
		value, err := strconv.ParseFloat(fields[1], 64)
		if err != nil {
			t.Fatalf("parse metric value %q: %v", fields[1], err)
		}
		return value
	}
	t.Fatalf("metric target=%s result=%s not found:\n%s", target, result, rec.Body.String())
	return 0
}

func waitForAlertDelivery(t *testing.T, m *metrics.Metrics, target, result string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		rec := httptest.NewRecorder()
		m.Handler().ServeHTTP(rec, req)
		for _, line := range strings.Split(rec.Body.String(), "\n") {
			if !strings.HasPrefix(line, "tickd_alert_deliveries_total{") {
				continue
			}
			if !strings.Contains(line, `target="`+target+`"`) || !strings.Contains(line, `result="`+result+`"`) {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) == 2 {
				if value, err := strconv.ParseFloat(fields[1], 64); err == nil && value > 0 {
					return
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for metric target=%s result=%s", target, result)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestDeliverSignsPayload(t *testing.T) {
	var body []byte
	var timestamp, signature string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		timestamp = r.Header.Get("X-Tickd-Timestamp")
		signature = r.Header.Get("X-Tickd-Signature")
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	cfg := config.Config{
		AlertWebhookURL:    server.URL,
		AlertWebhookSecret: "secret",
		AlertTimeout:       2 * time.Second,
	}
	d := New(cfg, nil, nil)
	payload := Payload{
		Event: "run_failed",
		Task:  TaskInfo{ID: "task", Name: "backup", Type: "shell"},
		Run:   RunInfo{ID: "run", Status: "failed", Attempt: 1},
	}
	d.deliver(context.Background(), payload)

	if len(body) == 0 || timestamp == "" || signature == "" {
		t.Fatalf("body=%q timestamp=%q signature=%q", body, timestamp, signature)
	}
	mac := hmac.New(sha256.New, []byte(cfg.AlertWebhookSecret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	want := hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(signature), []byte(want)) {
		t.Fatalf("signature = %s, want %s", signature, want)
	}
	if !strings.Contains(string(body), `"run_failed"`) {
		t.Fatalf("body = %s", body)
	}
}

func TestWebhookRedirectIsNotFollowed(t *testing.T) {
	targetHit := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHit = true
	}))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer source.Close()

	cfg := config.Config{
		AlertWebhookURL:    source.URL,
		AlertWebhookSecret: "0123456789abcdef",
		AlertTimeout:       2 * time.Second,
	}
	d := New(cfg, nil, nil)
	if err := d.post(context.Background(), []byte("{}")); err == nil {
		t.Fatal("expected redirect to be rejected")
	}
	if targetHit {
		t.Fatal("alert redirect target was contacted")
	}
}

func TestEnqueueDisabled(t *testing.T) {
	d := New(config.Config{}, nil, nil)
	if d.Enabled() {
		t.Fatal("empty webhook URL should disable alerts")
	}
	if d.Enqueue(Payload{}) {
		t.Fatal("disabled dispatcher should reject payload")
	}
}

func TestEnqueueDropsOldestWhenFull(t *testing.T) {
	d := New(config.Config{AlertWebhookURL: "http://example.invalid/", AlertTimeout: time.Second}, nil, nil)
	for i := 0; i < queueSize; i++ {
		if !d.Enqueue(Payload{Run: RunInfo{ID: strconv.Itoa(i)}}) {
			t.Fatalf("enqueue %d failed", i)
		}
	}
	if !d.Enqueue(Payload{Run: RunInfo{ID: "newest"}}) {
		t.Fatal("enqueue newest failed")
	}
	if len(d.queue) != queueSize {
		t.Fatalf("queue len = %d, want %d", len(d.queue), queueSize)
	}
	first := <-d.queue
	if first.Run.ID != "1" {
		t.Fatalf("oldest alert = %q, want 1 (0 should be dropped)", first.Run.ID)
	}
	var last Payload
	for i := 0; i < queueSize-1; i++ {
		last = <-d.queue
	}
	if last.Run.ID != "newest" {
		t.Fatalf("last alert = %q, want newest", last.Run.ID)
	}
}

func TestWebhookRetriesWithBackoffAndMetrics(t *testing.T) {
	var delays []time.Duration
	replaceWaitBeforeRetry(t, func(ctx context.Context, delay time.Duration) bool {
		delays = append(delays, delay)
		return true
	})

	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	m := metrics.New(nil, nil)
	d := New(config.Config{
		AlertWebhookURL: server.URL,
		AlertTimeout:    2 * time.Second,
	}, nil, m)
	d.deliver(context.Background(), Payload{Event: "run_failed", Run: RunInfo{ID: "run-1", Status: "failed"}})

	if got := hits.Load(); got != maxAttempts {
		t.Fatalf("webhook hits = %d, want %d", got, maxAttempts)
	}
	if want := []time.Duration{time.Second, 2 * time.Second}; !reflect.DeepEqual(delays, want) {
		t.Fatalf("retry delays = %v, want %v", delays, want)
	}
	if got := alertDeliveryCount(t, m, "webhook", "failed"); got != 1 {
		t.Fatalf("webhook failed metric = %v, want 1", got)
	}
}

func TestAlertDeliveryMetricsPerTarget(t *testing.T) {
	webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer webhook.Close()
	notify := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"status":"success"}`))
	}))
	defer notify.Close()

	m := metrics.New(nil, nil)
	d := New(config.Config{
		AlertWebhookURL: webhook.URL,
		AlertTimeout:    2 * time.Second,
	}, nil, m)
	d.ConfigureNotifyHub(&NotifyHubConfig{
		BaseURL:  notify.URL,
		SendKey:  "nh_send_test",
		Channels: []string{"ops-mail"},
		Timeout:  2 * time.Second,
	})
	d.deliver(context.Background(), Payload{
		Event: "run_failed",
		Task:  TaskInfo{Name: "backup"},
		Run:   RunInfo{ID: "run-1", Status: "failed"},
	})

	if got := alertDeliveryCount(t, m, "webhook", "success"); got != 1 {
		t.Fatalf("webhook success metric = %v, want 1", got)
	}
	if got := alertDeliveryCount(t, m, "notify_hub", "success"); got != 1 {
		t.Fatalf("notify_hub success metric = %v, want 1", got)
	}
}

func TestQueueDropMetricsPerEnabledTarget(t *testing.T) {
	m := metrics.New(nil, nil)
	d := New(config.Config{
		AlertWebhookURL: "http://example.invalid/",
		AlertTimeout:    time.Second,
	}, nil, m)
	d.ConfigureNotifyHub(&NotifyHubConfig{
		BaseURL:  "http://example.invalid",
		SendKey:  "nh_send_test",
		Channels: []string{"ops-mail"},
		Timeout:  time.Second,
	})
	for i := 0; i < queueSize; i++ {
		if !d.Enqueue(Payload{Run: RunInfo{ID: strconv.Itoa(i)}}) {
			t.Fatalf("enqueue %d failed", i)
		}
	}
	if !d.Enqueue(Payload{Run: RunInfo{ID: "extra"}}) {
		t.Fatal("enqueue extra failed")
	}
	if got := alertDeliveryCount(t, m, "webhook", "dropped"); got != 1 {
		t.Fatalf("webhook dropped metric = %v, want 1", got)
	}
	if got := alertDeliveryCount(t, m, "notify_hub", "dropped"); got != 1 {
		t.Fatalf("notify_hub dropped metric = %v, want 1", got)
	}

	d.ConfigureNotifyHub(nil)
	if !d.Enqueue(Payload{Run: RunInfo{ID: "extra-2"}}) {
		t.Fatal("enqueue extra-2 failed")
	}
	if got := alertDeliveryCount(t, m, "webhook", "dropped"); got != 2 {
		t.Fatalf("webhook dropped metric = %v, want 2", got)
	}
	if got := alertDeliveryCount(t, m, "notify_hub", "dropped"); got != 1 {
		t.Fatalf("notify_hub dropped metric = %v, want 1", got)
	}
}
