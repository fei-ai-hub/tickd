package alert

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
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

func TestEnqueueDisabled(t *testing.T) {
	d := New(config.Config{}, nil, nil)
	if d.Enabled() {
		t.Fatal("empty webhook URL should disable alerts")
	}
	if d.Enqueue(Payload{}) {
		t.Fatal("disabled dispatcher should reject payload")
	}
}
