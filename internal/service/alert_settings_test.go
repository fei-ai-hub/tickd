package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"tickd/internal/alert"
	"tickd/internal/config"
	"tickd/internal/metrics"
	"tickd/internal/model"
)

type capturedNotifyHubCall struct {
	apiKey   string
	path     string
	channels []string
}

func requireInvalidField(t *testing.T, err error, field string) *ValidationError {
	t.Helper()
	var verr *ValidationError
	if !errors.As(err, &verr) {
		t.Fatalf("err = %v (%T), want *ValidationError", err, err)
	}
	if verr.Code != "invalid_request" || verr.Field != field {
		t.Fatalf("validation error = %+v, want code invalid_request field %s", verr, field)
	}
	if verr.Message == "" {
		t.Fatal("validation error message is empty")
	}
	return verr
}

func notifyHubSuccessCount(m *metrics.Metrics) float64 {
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, req)
	for _, line := range strings.Split(rec.Body.String(), "\n") {
		if !strings.HasPrefix(line, "tickd_alert_deliveries_total{") {
			continue
		}
		if !strings.Contains(line, `target="notify_hub"`) || !strings.Contains(line, `result="success"`) {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		if value, err := strconv.ParseFloat(fields[1], 64); err == nil {
			return value
		}
	}
	return 0
}

func waitNotifyHubDeliveries(t *testing.T, m *metrics.Metrics, want float64) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		got := notifyHubSuccessCount(m)
		if got >= want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %v notify-hub successes, got %v", want, got)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestAlertSettingsSaveEncryptsAndRedacts(t *testing.T) {
	ctx := context.Background()
	svc, clk := newTestService(t)
	view, err := svc.AlertSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if view.NotifyHubEnabled || view.NotifyHubURL != "" || view.NotifyHubTimeoutSeconds != 25 ||
		view.NotifyHubHasSendKey || view.NotifyHubChannels == nil || len(view.NotifyHubChannels) != 0 {
		t.Fatalf("default view=%+v err=%v", view, err)
	}
	saved, err := svc.SaveAlertSettings(ctx, SaveAlertSettingsInput{
		NotifyHubEnabled:        true,
		NotifyHubURL:            "https://notify.pfei.online/",
		NotifyHubChannels:       []string{"ops-mail", "OPS-MAIL", " ops-webhook "},
		NotifyHubTimeoutSeconds: 25,
		NotifyHubSendKey:        "nh_send_plain_secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !saved.NotifyHubEnabled || saved.NotifyHubURL != "https://notify.pfei.online" ||
		len(saved.NotifyHubChannels) != 2 || saved.NotifyHubChannels[0] != "ops-mail" ||
		saved.NotifyHubChannels[1] != "ops-webhook" || saved.NotifyHubTimeoutSeconds != 25 ||
		!saved.NotifyHubHasSendKey || !saved.UpdatedAt.Equal(clk.T) {
		t.Fatalf("saved=%+v", saved)
	}
	stored, err := svc.store.GetAlertSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stored.NotifyHubSendKey != "nh_send_plain_secret" || !stored.UpdatedAt.Equal(clk.T) {
		t.Fatal("stored settings did not preserve key and timestamp")
	}
	got, err := svc.AlertSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !got.NotifyHubEnabled || got.NotifyHubURL != saved.NotifyHubURL ||
		len(got.NotifyHubChannels) != 2 || !got.NotifyHubHasSendKey ||
		got.NotifyHubTimeoutSeconds != 25 || !got.UpdatedAt.Equal(clk.T) {
		t.Fatalf("got=%+v", got)
	}
}

func TestAlertSettingsPreservesAndReplacesSendKey(t *testing.T) {
	ctx := context.Background()
	svc, clk := newTestService(t)
	save := func(t *testing.T, input SaveAlertSettingsInput) *AlertSettingsView {
		t.Helper()
		view, err := svc.SaveAlertSettings(ctx, input)
		if err != nil {
			t.Fatal(err)
		}
		return view
	}
	storedKey := func(t *testing.T) string {
		t.Helper()
		stored, err := svc.store.GetAlertSettings(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return stored.NotifyHubSendKey
	}
	baseInput := func(key string) SaveAlertSettingsInput {
		return SaveAlertSettingsInput{
			NotifyHubEnabled:        true,
			NotifyHubURL:            "https://notify.pfei.online",
			NotifyHubChannels:       []string{"ops-mail"},
			NotifyHubTimeoutSeconds: 25,
			NotifyHubSendKey:        key,
		}
	}

	save(t, baseInput("nh_send_key_one"))
	if got := storedKey(t); got != "nh_send_key_one" {
		t.Fatal("stored key did not match initial key")
	}

	clk.Advance(time.Minute)
	if view := save(t, baseInput("")); !view.NotifyHubHasSendKey || !view.UpdatedAt.Equal(clk.T) {
		t.Fatalf("empty key view=%+v", view)
	}
	if got := storedKey(t); got != "nh_send_key_one" {
		t.Fatal("empty input did not preserve stored key")
	}

	clk.Advance(time.Minute)
	if view := save(t, baseInput("  ***  ")); !view.NotifyHubHasSendKey || !view.UpdatedAt.Equal(clk.T) {
		t.Fatalf("masked key view=%+v", view)
	}
	if got := storedKey(t); got != "nh_send_key_one" {
		t.Fatal("masked input did not preserve stored key")
	}

	clk.Advance(time.Minute)
	if view := save(t, baseInput("  nh_send_key_two  ")); !view.NotifyHubHasSendKey || !view.UpdatedAt.Equal(clk.T) {
		t.Fatalf("replacement key view=%+v", view)
	}
	if got := storedKey(t); got != "nh_send_key_two" {
		t.Fatal("replacement key was not trimmed and stored")
	}

	clk.Advance(time.Minute)
	disabled, err := svc.SaveAlertSettings(ctx, SaveAlertSettingsInput{
		NotifyHubEnabled:        false,
		NotifyHubURL:            "",
		NotifyHubChannels:       []string{},
		NotifyHubTimeoutSeconds: 25,
		NotifyHubSendKey:        "",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !disabled.NotifyHubHasSendKey || !disabled.UpdatedAt.Equal(clk.T) {
		t.Fatalf("disabled view=%+v", disabled)
	}
	if got := storedKey(t); got != "nh_send_key_two" {
		t.Fatal("disabling notify-hub did not preserve stored key")
	}
}

func TestAlertSettingsValidation(t *testing.T) {
	ctx := context.Background()
	secret := "nh_send_key_secret"
	validChannels := []string{"ops-mail"}
	tooManyChannels := make([]string, 101)
	for i := range tooManyChannels {
		tooManyChannels[i] = fmt.Sprintf("channel-%03d", i)
	}
	cases := []struct {
		name          string
		input         SaveAlertSettingsInput
		allowInsecure bool
		wantField     string
		wantURL       string
		wantTimeout   int
		wantChannels  int
	}{
		{
			name: "enabled requires url",
			input: SaveAlertSettingsInput{
				NotifyHubEnabled: true, NotifyHubChannels: validChannels,
				NotifyHubTimeoutSeconds: 25, NotifyHubSendKey: secret,
			},
			wantField: "notify_hub.url",
		},
		{
			name: "enabled requires channels",
			input: SaveAlertSettingsInput{
				NotifyHubEnabled: true, NotifyHubURL: "https://notify.example.com",
				NotifyHubTimeoutSeconds: 25, NotifyHubSendKey: secret,
			},
			wantField: "notify_hub.channels",
		},
		{
			name: "enabled requires send key",
			input: SaveAlertSettingsInput{
				NotifyHubEnabled: true, NotifyHubURL: "https://notify.example.com",
				NotifyHubChannels: validChannels, NotifyHubTimeoutSeconds: 25,
			},
			wantField: "notify_hub.send_key",
		},
		{
			name: "enabled treats masked key as missing when no key stored",
			input: SaveAlertSettingsInput{
				NotifyHubEnabled: true, NotifyHubURL: "https://notify.example.com",
				NotifyHubChannels: validChannels, NotifyHubTimeoutSeconds: 25, NotifyHubSendKey: "***",
			},
			wantField: "notify_hub.send_key",
		},
		{
			name: "relative url rejected",
			input: SaveAlertSettingsInput{
				NotifyHubURL: "notify.example.com", NotifyHubTimeoutSeconds: 25,
			},
			wantField: "notify_hub.url",
		},
		{
			name: "path-only url rejected",
			input: SaveAlertSettingsInput{
				NotifyHubURL: "/api/v1", NotifyHubTimeoutSeconds: 25,
			},
			wantField: "notify_hub.url",
		},
		{
			name: "unsupported scheme rejected",
			input: SaveAlertSettingsInput{
				NotifyHubURL: "ftp://notify.example.com", NotifyHubTimeoutSeconds: 25,
			},
			wantField: "notify_hub.url",
		},
		{
			name: "userinfo rejected",
			input: SaveAlertSettingsInput{
				NotifyHubURL: "https://user:pass@notify.example.com", NotifyHubTimeoutSeconds: 25,
			},
			wantField: "notify_hub.url",
		},
		{
			name: "query rejected",
			input: SaveAlertSettingsInput{
				NotifyHubURL: "https://notify.example.com/?token=query-secret", NotifyHubTimeoutSeconds: 25,
			},
			wantField: "notify_hub.url",
		},
		{
			name: "trailing query delimiter rejected",
			input: SaveAlertSettingsInput{
				NotifyHubURL: "https://notify.example.com/?", NotifyHubTimeoutSeconds: 25,
			},
			wantField: "notify_hub.url",
		},
		{
			name: "fragment rejected",
			input: SaveAlertSettingsInput{
				NotifyHubURL: "https://notify.example.com/#frag", NotifyHubTimeoutSeconds: 25,
			},
			wantField: "notify_hub.url",
		},
		{
			name: "trailing fragment delimiter rejected",
			input: SaveAlertSettingsInput{
				NotifyHubURL: "https://notify.example.com/#", NotifyHubTimeoutSeconds: 25,
			},
			wantField: "notify_hub.url",
		},
		{
			name: "disabled rejects non-loopback http url",
			input: SaveAlertSettingsInput{
				NotifyHubEnabled: false, NotifyHubURL: "http://notify.example.com",
				NotifyHubTimeoutSeconds: 25,
			},
			wantField: "notify_hub.url",
		},
		{
			name: "loopback http allowed",
			input: SaveAlertSettingsInput{
				NotifyHubEnabled: true, NotifyHubURL: "http://127.0.0.1:8081/",
				NotifyHubChannels: validChannels, NotifyHubTimeoutSeconds: 25, NotifyHubSendKey: secret,
			},
			wantURL: "http://127.0.0.1:8081", wantTimeout: 25, wantChannels: 1,
		},
		{
			name: "localhost http allowed",
			input: SaveAlertSettingsInput{
				NotifyHubEnabled: true, NotifyHubURL: "http://localhost:8081",
				NotifyHubChannels: validChannels, NotifyHubTimeoutSeconds: 25, NotifyHubSendKey: secret,
			},
			wantURL: "http://localhost:8081", wantTimeout: 25, wantChannels: 1,
		},
		{
			name: "non-loopback http allowed with insecure flag",
			input: SaveAlertSettingsInput{
				NotifyHubEnabled: true, NotifyHubURL: "http://notify.example.com/",
				NotifyHubChannels: validChannels, NotifyHubTimeoutSeconds: 25, NotifyHubSendKey: secret,
			},
			allowInsecure: true,
			wantURL:       "http://notify.example.com", wantTimeout: 25, wantChannels: 1,
		},
		{
			name: "trailing slashes trimmed",
			input: SaveAlertSettingsInput{
				NotifyHubEnabled: true, NotifyHubURL: "https://notify.example.com///",
				NotifyHubChannels: validChannels, NotifyHubTimeoutSeconds: 25, NotifyHubSendKey: secret,
			},
			wantURL: "https://notify.example.com", wantTimeout: 25, wantChannels: 1,
		},
		{
			name: "channels over 100 rejected",
			input: SaveAlertSettingsInput{
				NotifyHubChannels: tooManyChannels, NotifyHubTimeoutSeconds: 25,
			},
			wantField: "notify_hub.channels",
		},
		{
			name: "channel over 200 bytes rejected",
			input: SaveAlertSettingsInput{
				NotifyHubChannels: []string{strings.Repeat("a", 201)}, NotifyHubTimeoutSeconds: 25,
			},
			wantField: "notify_hub.channels",
		},
		{
			name: "channel of 200 bytes accepted",
			input: SaveAlertSettingsInput{
				NotifyHubEnabled: true, NotifyHubURL: "https://notify.example.com",
				NotifyHubChannels: []string{strings.Repeat("a", 200)}, NotifyHubTimeoutSeconds: 25, NotifyHubSendKey: secret,
			},
			wantURL: "https://notify.example.com", wantTimeout: 25, wantChannels: 1,
		},
		{
			name: "empty channel entry rejected",
			input: SaveAlertSettingsInput{
				NotifyHubChannels: []string{"ops-mail", "  "}, NotifyHubTimeoutSeconds: 25,
			},
			wantField: "notify_hub.channels",
		},
		{
			name: "timeout 4 rejected",
			input: SaveAlertSettingsInput{
				NotifyHubTimeoutSeconds: 4,
			},
			wantField: "notify_hub.timeout_seconds",
		},
		{
			name: "negative timeout rejected",
			input: SaveAlertSettingsInput{
				NotifyHubTimeoutSeconds: -1,
			},
			wantField: "notify_hub.timeout_seconds",
		},
		{
			name: "timeout 301 rejected",
			input: SaveAlertSettingsInput{
				NotifyHubTimeoutSeconds: 301,
			},
			wantField: "notify_hub.timeout_seconds",
		},
		{
			name: "timeout 0 defaults to 25",
			input: SaveAlertSettingsInput{
				NotifyHubTimeoutSeconds: 0,
			},
			wantTimeout: 25,
		},
		{
			name: "timeout 5 accepted",
			input: SaveAlertSettingsInput{
				NotifyHubTimeoutSeconds: 5,
			},
			wantTimeout: 5,
		},
		{
			name: "timeout 300 accepted",
			input: SaveAlertSettingsInput{
				NotifyHubTimeoutSeconds: 300,
			},
			wantTimeout: 300,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, _ := newTestService(t)
			svc.cfg.AlertAllowInsecureHTTP = tc.allowInsecure
			view, err := svc.SaveAlertSettings(ctx, tc.input)
			if tc.wantField != "" {
				if err == nil {
					t.Fatalf("SaveAlertSettings() = %+v, want validation error on %s", view, tc.wantField)
				}
				requireInvalidField(t, err, tc.wantField)
				for _, leaked := range []string{secret, "query-secret", "user:pass"} {
					if strings.Contains(err.Error(), leaked) {
						t.Fatalf("validation error leaked sensitive input %q: %v", leaked, err)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("SaveAlertSettings() error = %v", err)
			}
			if view.NotifyHubURL != tc.wantURL || view.NotifyHubTimeoutSeconds != tc.wantTimeout {
				t.Fatalf("view=%+v, want url=%q timeout=%d", view, tc.wantURL, tc.wantTimeout)
			}
			if len(view.NotifyHubChannels) != tc.wantChannels {
				t.Fatalf("channels = %v, want %d", view.NotifyHubChannels, tc.wantChannels)
			}
			if tc.wantChannels == 0 && view.NotifyHubChannels == nil {
				t.Fatal("channels must be a non-nil empty slice")
			}
		})
	}
}

func TestAlertSettingsSaveLogsWithoutSecret(t *testing.T) {
	ctx := context.Background()
	base, clk := newTestService(t)
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	svc := New(base.store, base.cfg, clk, logger, nil, nil, nil)

	if _, err := svc.SaveAlertSettings(ctx, SaveAlertSettingsInput{
		NotifyHubEnabled:        true,
		NotifyHubURL:            "https://notify.pfei.online",
		NotifyHubChannels:       []string{"ops-mail", "ops-webhook"},
		NotifyHubTimeoutSeconds: 25,
		NotifyHubSendKey:        "nh_send_log_secret",
	}); err != nil {
		t.Fatal(err)
	}
	out := logs.String()
	if !strings.Contains(out, "alert settings saved") {
		t.Fatalf("missing save log: %s", out)
	}
	for _, want := range []string{
		"notify_hub_enabled=true",
		"notify_hub_channels=2",
		"notify_hub_has_send_key=true",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("log missing %q: %s", want, out)
		}
	}
	for _, forbidden := range []string{"nh_send_log_secret", "notify.pfei.online"} {
		if strings.Contains(out, forbidden) {
			t.Fatalf("log leaked %q: %s", forbidden, out)
		}
	}

	logs.Reset()
	_, err := svc.SaveAlertSettings(ctx, SaveAlertSettingsInput{
		NotifyHubEnabled:        true,
		NotifyHubURL:            "notify.example.com",
		NotifyHubChannels:       []string{"ops-mail"},
		NotifyHubTimeoutSeconds: 25,
		NotifyHubSendKey:        "nh_send_log_secret",
	})
	if err == nil {
		t.Fatal("expected validation error")
	}
	if strings.Contains(logs.String(), "nh_send_log_secret") {
		t.Fatalf("failed save logged send key: %s", logs.String())
	}
}

func TestAlertSettingsUpdatesDispatcher(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	m := metrics.New(nil, nil)
	dispatcher := alert.New(config.Config{}, nil, m)
	svc.alerts = dispatcher
	if dispatcher.Enabled() {
		t.Fatal("fresh dispatcher should be disabled")
	}

	requests := make(chan capturedNotifyHubCall, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload struct {
			Channels []string `json:"channels"`
		}
		_ = json.Unmarshal(body, &payload)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"status":"success"}`))
		requests <- capturedNotifyHubCall{
			apiKey: r.Header.Get("X-API-Key"), path: r.URL.Path, channels: payload.Channels,
		}
	}))
	defer server.Close()

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	dispatcher.Start(runCtx)

	if _, err := svc.SaveAlertSettings(ctx, SaveAlertSettingsInput{
		NotifyHubEnabled:        true,
		NotifyHubURL:            server.URL + "/",
		NotifyHubChannels:       []string{"ops-mail"},
		NotifyHubTimeoutSeconds: 25,
		NotifyHubSendKey:        "nh_send_key_one",
	}); err != nil {
		t.Fatal(err)
	}
	if !dispatcher.Enabled() {
		t.Fatal("dispatcher should be enabled after saving enabled notify-hub settings")
	}
	enqueueAndReceive := func(t *testing.T, runID string) capturedNotifyHubCall {
		t.Helper()
		if !dispatcher.Enqueue(alert.Payload{
			Event: "run_failed",
			Task:  alert.TaskInfo{ID: "task-1", Name: "backup", Type: "shell"},
			Run:   alert.RunInfo{ID: runID, Status: "failed", Attempt: 1},
		}) {
			t.Fatal("dispatcher rejected payload")
		}
		select {
		case got := <-requests:
			return got
		case <-time.After(2 * time.Second):
			t.Fatal("notify-hub server did not receive request")
			return capturedNotifyHubCall{}
		}
	}
	first := enqueueAndReceive(t, "run-1")
	if first.apiKey != "nh_send_key_one" || first.path != "/api/v1/notifications" ||
		!reflect.DeepEqual(first.channels, []string{"ops-mail"}) {
		t.Fatalf("first request = %+v", first)
	}
	waitNotifyHubDeliveries(t, m, 1)

	if _, err := svc.SaveAlertSettings(ctx, SaveAlertSettingsInput{
		NotifyHubEnabled:        true,
		NotifyHubURL:            server.URL,
		NotifyHubChannels:       []string{"ops-mail", "ops-webhook"},
		NotifyHubTimeoutSeconds: 30,
		NotifyHubSendKey:        "***",
	}); err != nil {
		t.Fatal(err)
	}
	second := enqueueAndReceive(t, "run-2")
	if second.apiKey != "nh_send_key_one" ||
		!reflect.DeepEqual(second.channels, []string{"ops-mail", "ops-webhook"}) {
		t.Fatalf("second request = %+v", second)
	}
	waitNotifyHubDeliveries(t, m, 2)

	if _, err := svc.SaveAlertSettings(ctx, SaveAlertSettingsInput{
		NotifyHubEnabled:        false,
		NotifyHubURL:            "",
		NotifyHubChannels:       []string{},
		NotifyHubTimeoutSeconds: 25,
		NotifyHubSendKey:        "",
	}); err != nil {
		t.Fatal(err)
	}
	if dispatcher.Enabled() {
		t.Fatal("dispatcher should be disabled after saving disabled settings without webhook")
	}

	t.Run("disabling notify-hub keeps webhook enabled", func(t *testing.T) {
		subSvc, _ := newTestService(t)
		hookDispatcher := alert.New(config.Config{AlertWebhookURL: "https://hook.example.com"}, nil, nil)
		subSvc.alerts = hookDispatcher
		if _, err := subSvc.SaveAlertSettings(ctx, SaveAlertSettingsInput{
			NotifyHubEnabled:        false,
			NotifyHubURL:            "",
			NotifyHubChannels:       []string{},
			NotifyHubTimeoutSeconds: 25,
		}); err != nil {
			t.Fatal(err)
		}
		if !hookDispatcher.Enabled() {
			t.Fatal("webhook should keep dispatcher enabled")
		}
	})
}

func TestConfigureAlertsLoadsStoredSettings(t *testing.T) {
	ctx := context.Background()
	svc, clk := newTestService(t)
	requests := make(chan capturedNotifyHubCall, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload struct {
			Channels []string `json:"channels"`
		}
		_ = json.Unmarshal(body, &payload)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"status":"success"}`))
		requests <- capturedNotifyHubCall{
			apiKey: r.Header.Get("X-API-Key"), path: r.URL.Path, channels: payload.Channels,
		}
	}))
	defer server.Close()

	if _, err := svc.SaveAlertSettings(ctx, SaveAlertSettingsInput{
		NotifyHubEnabled:        true,
		NotifyHubURL:            server.URL,
		NotifyHubChannels:       []string{"ops-mail", "ops-webhook"},
		NotifyHubTimeoutSeconds: 7,
		NotifyHubSendKey:        "nh_send_stored_secret",
	}); err != nil {
		t.Fatal(err)
	}

	m := metrics.New(nil, nil)
	dispatcher := alert.New(config.Config{}, nil, m)
	restarted := New(svc.store, svc.cfg, clk, nil, nil, nil, dispatcher)
	if dispatcher.Enabled() {
		t.Fatal("new dispatcher should start disabled")
	}
	if err := restarted.ConfigureAlerts(ctx); err != nil {
		t.Fatal(err)
	}
	if !dispatcher.Enabled() {
		t.Fatal("ConfigureAlerts did not enable dispatcher")
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	dispatcher.Start(runCtx)
	if !dispatcher.Enqueue(alert.Payload{
		Event: "run_failed",
		Task:  alert.TaskInfo{ID: "task-1", Name: "backup", Type: "shell"},
		Run:   alert.RunInfo{ID: "run-1", Status: "failed", Attempt: 1},
	}) {
		t.Fatal("dispatcher rejected payload")
	}
	select {
	case got := <-requests:
		if got.apiKey != "nh_send_stored_secret" || got.path != "/api/v1/notifications" ||
			!reflect.DeepEqual(got.channels, []string{"ops-mail", "ops-webhook"}) {
			t.Fatalf("request = %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("notify-hub server did not receive request")
	}
	waitNotifyHubDeliveries(t, m, 1)

	if _, err := svc.SaveAlertSettings(ctx, SaveAlertSettingsInput{
		NotifyHubEnabled:        false,
		NotifyHubURL:            "",
		NotifyHubChannels:       []string{},
		NotifyHubTimeoutSeconds: 25,
	}); err != nil {
		t.Fatal(err)
	}
	if err := restarted.ConfigureAlerts(ctx); err != nil {
		t.Fatal(err)
	}
	if dispatcher.Enabled() {
		t.Fatal("ConfigureAlerts should disable notify-hub when stored settings are disabled")
	}
}

func TestConfigureAlertsRejectsInvalidStoredSettings(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 16, 8, 0, 0, 0, time.UTC)
	tooManyChannels := make([]string, 101)
	for i := range tooManyChannels {
		tooManyChannels[i] = fmt.Sprintf("channel-%03d", i)
	}
	cases := []struct {
		name      string
		settings  *model.AlertSettings
		wantField string
	}{
		{
			name: "disabled invalid url rejected",
			settings: &model.AlertSettings{
				NotifyHubURL:            "https://notify.example.com/?token=query-secret",
				NotifyHubChannels:       []string{},
				NotifyHubTimeoutSeconds: 25,
				UpdatedAt:               now,
			},
			wantField: "notify_hub.url",
		},
		{
			name: "enabled non-loopback http rejected",
			settings: &model.AlertSettings{
				NotifyHubEnabled:        true,
				NotifyHubURL:            "http://notify.example.com",
				NotifyHubChannels:       []string{"ops-mail"},
				NotifyHubSendKey:        "nh_send_secret",
				NotifyHubTimeoutSeconds: 25,
				UpdatedAt:               now,
			},
			wantField: "notify_hub.url",
		},
		{
			name: "enabled missing channels rejected",
			settings: &model.AlertSettings{
				NotifyHubEnabled:        true,
				NotifyHubURL:            "https://notify.example.com",
				NotifyHubChannels:       []string{},
				NotifyHubSendKey:        "nh_send_secret",
				NotifyHubTimeoutSeconds: 25,
				UpdatedAt:               now,
			},
			wantField: "notify_hub.channels",
		},
		{
			name: "enabled too many channels rejected",
			settings: &model.AlertSettings{
				NotifyHubEnabled:        true,
				NotifyHubURL:            "https://notify.example.com",
				NotifyHubChannels:       tooManyChannels,
				NotifyHubSendKey:        "nh_send_secret",
				NotifyHubTimeoutSeconds: 25,
				UpdatedAt:               now,
			},
			wantField: "notify_hub.channels",
		},
		{
			name: "enabled missing send key rejected",
			settings: &model.AlertSettings{
				NotifyHubEnabled:        true,
				NotifyHubURL:            "https://notify.example.com",
				NotifyHubChannels:       []string{"ops-mail"},
				NotifyHubTimeoutSeconds: 25,
				UpdatedAt:               now,
			},
			wantField: "notify_hub.send_key",
		},
		{
			name: "invalid timeout rejected",
			settings: &model.AlertSettings{
				NotifyHubChannels:       []string{},
				NotifyHubTimeoutSeconds: 4,
				UpdatedAt:               now,
			},
			wantField: "notify_hub.timeout_seconds",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, _ := newTestService(t)
			if err := svc.store.SaveAlertSettings(ctx, tc.settings); err != nil {
				t.Fatal(err)
			}
			dispatcher := alert.New(config.Config{}, nil, nil)
			svc.alerts = dispatcher
			err := svc.ConfigureAlerts(ctx)
			if err == nil {
				t.Fatal("ConfigureAlerts() error = nil, want validation error")
			}
			requireInvalidField(t, err, tc.wantField)
			if dispatcher.Enabled() {
				t.Fatal("invalid stored settings must not enable dispatcher")
			}
			for _, leaked := range []string{"nh_send_secret", "query-secret"} {
				if strings.Contains(err.Error(), leaked) {
					t.Fatalf("error leaked %q: %v", leaked, err)
				}
			}
		})
	}
}

func TestListNotifyHubChannelsUsesStoredSettings(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	type captured struct {
		method string
		path   string
		key    string
	}
	requests := make(chan captured, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- captured{method: r.Method, path: r.URL.Path, key: r.Header.Get("X-API-Key")}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"items":[{"id":"ch-1","name":" ops-mail ","type":"email"},{"id":"ch-2","name":"ops-webhook","type":"webhook"}]}`))
	}))
	defer server.Close()

	if _, err := svc.SaveAlertSettings(ctx, SaveAlertSettingsInput{
		NotifyHubEnabled:        false,
		NotifyHubURL:            server.URL + "/",
		NotifyHubChannels:       []string{},
		NotifyHubTimeoutSeconds: 7,
		NotifyHubSendKey:        "nh_send_stored_list_secret",
	}); err != nil {
		t.Fatal(err)
	}
	channels, err := svc.ListNotifyHubChannels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []alert.NotifyHubChannel{
		{ID: "ch-1", Name: "ops-mail", Type: "email"},
		{ID: "ch-2", Name: "ops-webhook", Type: "webhook"},
	}
	if !reflect.DeepEqual(channels, want) {
		t.Fatalf("channels = %+v, want %+v", channels, want)
	}
	req := <-requests
	if req.method != http.MethodGet || req.path != "/api/v1/send/channels" || req.key != "nh_send_stored_list_secret" {
		t.Fatalf("request = %+v", req)
	}
}

func TestListNotifyHubChannelsErrors(t *testing.T) {
	ctx := context.Background()
	t.Run("not configured", func(t *testing.T) {
		svc, _ := newTestService(t)
		_, err := svc.ListNotifyHubChannels(ctx)
		requireInvalidField(t, err, "notify_hub")
	})
	t.Run("upstream error sanitized", func(t *testing.T) {
		const secret = "nh_send_upstream_error_secret"
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`bad key ` + secret))
		}))
		defer server.Close()
		svc, _ := newTestService(t)
		if _, err := svc.SaveAlertSettings(ctx, SaveAlertSettingsInput{
			NotifyHubEnabled:        false,
			NotifyHubURL:            server.URL,
			NotifyHubChannels:       []string{},
			NotifyHubTimeoutSeconds: 7,
			NotifyHubSendKey:        secret,
		}); err != nil {
			t.Fatal(err)
		}
		_, err := svc.ListNotifyHubChannels(ctx)
		var upstream *UpstreamError
		if !errors.As(err, &upstream) {
			t.Fatalf("err = %v (%T), want *UpstreamError", err, err)
		}
		if !strings.Contains(err.Error(), "HTTP 401") {
			t.Fatalf("upstream error = %v, want HTTP 401", err)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("upstream error leaked secret: %v", err)
		}
	})
}

func TestNotifyHubChannelListTimeoutCap(t *testing.T) {
	cases := []struct {
		seconds int
		want    time.Duration
	}{
		{seconds: 0, want: 25 * time.Second},
		{seconds: 7, want: 7 * time.Second},
		{seconds: 25, want: 25 * time.Second},
		{seconds: 300, want: 25 * time.Second},
	}
	for _, tc := range cases {
		if got := notifyHubChannelListTimeout(tc.seconds); got != tc.want {
			t.Fatalf("notifyHubChannelListTimeout(%d) = %s, want %s", tc.seconds, got, tc.want)
		}
	}
}
