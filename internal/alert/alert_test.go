package alert

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"tickd/internal/config"
)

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
