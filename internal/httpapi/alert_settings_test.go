package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"tickd/internal/service"
)

type alertSettingsTestDTO struct {
	NotifyHub alertNotifyHubTestDTO `json:"notify_hub"`
}

type alertNotifyHubTestDTO struct {
	Enabled        bool   `json:"enabled"`
	URL            string `json:"url"`
	TimeoutSeconds int    `json:"timeout_seconds"`
	SendKey        string `json:"send_key"`
	UpdatedAt      string `json:"updated_at"`
}

func validAlertSettingsBody() map[string]any {
	return map[string]any{
		"notify_hub": map[string]any{
			"enabled":         true,
			"url":             "https://notify.pfei.online/",
			"timeout_seconds": 25,
			"send_key":        "nh_send_plain_secret",
		},
	}
}

func decodeAlertSettingsBody(t *testing.T, data []byte) alertSettingsTestDTO {
	t.Helper()
	var got alertSettingsTestDTO
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("decode alert settings response: %v body=%s", err, data)
	}
	return got
}

func decodeErrorResponseBody(t *testing.T, data []byte) errorResponse {
	t.Helper()
	var got errorResponse
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("decode error response: %v body=%s", err, data)
	}
	return got
}

func TestAlertSettingsGetDefaultsAndAuthorization(t *testing.T) {
	router, _ := newTestRouter(t)

	if rec := doJSON(t, router, http.MethodGet, "/api/v1/settings/alerts", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, router, http.MethodGet, "/api/v1/settings/alerts", testOperatorKey, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("operator GET status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, router, http.MethodPut, "/api/v1/settings/alerts", testOperatorKey, validAlertSettingsBody()); rec.Code != http.StatusForbidden {
		t.Fatalf("operator PUT status = %d body=%s", rec.Code, rec.Body.String())
	}

	rec := doJSON(t, router, http.MethodGet, "/api/v1/settings/alerts", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin GET status = %d body=%s", rec.Code, rec.Body.String())
	}
	raw := rec.Body.String()
	if strings.Contains(raw, "nh_send") {
		t.Fatalf("default response must not contain send key data: %s", raw)
	}
	got := decodeAlertSettingsBody(t, rec.Body.Bytes())
	nh := got.NotifyHub
	if nh.Enabled || nh.URL != "" || nh.TimeoutSeconds != 25 || nh.SendKey != "" {
		t.Fatalf("default alert settings = %+v", nh)
	}
	var rawNotifyHub map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &struct {
		NotifyHub *map[string]json.RawMessage `json:"notify_hub"`
	}{NotifyHub: &rawNotifyHub}); err != nil {
		t.Fatalf("decode raw alert settings: %v", err)
	}
	if _, ok := rawNotifyHub["channels"]; ok {
		t.Fatalf("default alert settings must not include channels: %s", raw)
	}
	if nh.UpdatedAt != "" {
		t.Fatalf("default updated_at = %q, want empty", nh.UpdatedAt)
	}
}

func TestAlertSettingsSaveRedactsAndPreservesSendKey(t *testing.T) {
	router, _ := newTestRouter(t)
	const (
		initialSecret = "nh_send_plain_secret"
		rotatedSecret = "nh_send_rotated_secret"
	)

	rec := doJSON(t, router, http.MethodPut, "/api/v1/settings/alerts", testAdminKey, validAlertSettingsBody())
	if rec.Code != http.StatusOK {
		t.Fatalf("save alert settings status = %d body=%s", rec.Code, rec.Body.String())
	}
	raw := rec.Body.String()
	if strings.Contains(raw, initialSecret) {
		t.Fatalf("save response leaked send key: %s", raw)
	}
	got := decodeAlertSettingsBody(t, rec.Body.Bytes())
	nh := got.NotifyHub
	if !nh.Enabled || nh.URL != "https://notify.pfei.online" || nh.TimeoutSeconds != 25 {
		t.Fatalf("saved alert settings = %+v", nh)
	}
	if nh.SendKey != "***" || nh.UpdatedAt == "" {
		t.Fatalf("saved send_key=%q updated_at=%q, want *** and non-empty", nh.SendKey, nh.UpdatedAt)
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/settings/alerts", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET after save status = %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), initialSecret) {
		t.Fatalf("GET after save leaked send key: %s", rec.Body.String())
	}
	if got := decodeAlertSettingsBody(t, rec.Body.Bytes()); got.NotifyHub.SendKey != "***" {
		t.Fatalf("GET after save send_key = %q, want ***", got.NotifyHub.SendKey)
	}

	omitted := validAlertSettingsBody()
	delete(omitted["notify_hub"].(map[string]any), "send_key")
	rec = doJSON(t, router, http.MethodPut, "/api/v1/settings/alerts", testAdminKey, omitted)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT omitting send_key status = %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), initialSecret) {
		t.Fatalf("PUT omitting send_key leaked send key: %s", rec.Body.String())
	}
	if got := decodeAlertSettingsBody(t, rec.Body.Bytes()); got.NotifyHub.SendKey != "***" {
		t.Fatalf("PUT omitting send_key send_key = %q, want ***", got.NotifyHub.SendKey)
	}

	masked := validAlertSettingsBody()
	masked["notify_hub"].(map[string]any)["send_key"] = "***"
	rec = doJSON(t, router, http.MethodPut, "/api/v1/settings/alerts", testAdminKey, masked)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT with *** send_key status = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := decodeAlertSettingsBody(t, rec.Body.Bytes()); got.NotifyHub.SendKey != "***" {
		t.Fatalf("PUT with *** send_key send_key = %q, want ***", got.NotifyHub.SendKey)
	}

	rotated := validAlertSettingsBody()
	rotated["notify_hub"].(map[string]any)["send_key"] = rotatedSecret
	rec = doJSON(t, router, http.MethodPut, "/api/v1/settings/alerts", testAdminKey, rotated)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT rotating send_key status = %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), rotatedSecret) {
		t.Fatalf("PUT rotating send_key leaked send key: %s", rec.Body.String())
	}
	if got := decodeAlertSettingsBody(t, rec.Body.Bytes()); got.NotifyHub.SendKey != "***" {
		t.Fatalf("PUT rotating send_key send_key = %q, want ***", got.NotifyHub.SendKey)
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/settings/alerts", testAdminKey, nil)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), rotatedSecret) {
		t.Fatalf("GET after rotation status = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := decodeAlertSettingsBody(t, rec.Body.Bytes()); got.NotifyHub.SendKey != "***" {
		t.Fatalf("GET after rotation send_key = %q, want ***", got.NotifyHub.SendKey)
	}
}

func TestAlertSettingsValidationErrors(t *testing.T) {
	router, _ := newTestRouter(t)
	const assumedSecret = "nh_send_plain_secret"

	missingKey := validAlertSettingsBody()
	delete(missingKey["notify_hub"].(map[string]any), "send_key")
	rec := doJSON(t, router, http.MethodPut, "/api/v1/settings/alerts", testAdminKey, missingKey)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing send_key status = %d body=%s", rec.Code, rec.Body.String())
	}
	errResp := decodeErrorResponseBody(t, rec.Body.Bytes())
	if errResp.Error.Code != "invalid_request" || errResp.Error.Field != "notify_hub.send_key" {
		t.Fatalf("missing send_key error = %+v", errResp.Error)
	}
	if strings.Contains(rec.Body.String(), assumedSecret) {
		t.Fatalf("missing send_key error leaked assumed key: %s", rec.Body.String())
	}
	rec = doJSON(t, router, http.MethodGet, "/api/v1/settings/alerts", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET after failed save status = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := decodeAlertSettingsBody(t, rec.Body.Bytes()); got.NotifyHub.SendKey != "" {
		t.Fatalf("failed save persisted a send key: %+v", got.NotifyHub)
	}

	unknown := validAlertSettingsBody()
	unknown["notify_hub"].(map[string]any)["typo"] = true
	rec = doJSON(t, router, http.MethodPut, "/api/v1/settings/alerts", testAdminKey, unknown)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field status = %d body=%s", rec.Code, rec.Body.String())
	}
	errResp = decodeErrorResponseBody(t, rec.Body.Bytes())
	if errResp.Error.Code != "invalid_request" || errResp.Error.Field != "body" {
		t.Fatalf("unknown field error = %+v", errResp.Error)
	}
	if strings.Contains(rec.Body.String(), assumedSecret) {
		t.Fatalf("unknown field error leaked assumed key: %s", rec.Body.String())
	}

	removed := validAlertSettingsBody()
	removed["notify_hub"].(map[string]any)["channels"] = []string{"ops-mail"}
	rec = doJSON(t, router, http.MethodPut, "/api/v1/settings/alerts", testAdminKey, removed)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("removed channels field status = %d body=%s", rec.Code, rec.Body.String())
	}
	errResp = decodeErrorResponseBody(t, rec.Body.Bytes())
	if errResp.Error.Code != "invalid_request" || errResp.Error.Field != "body" {
		t.Fatalf("removed channels field error = %+v", errResp.Error)
	}

	cases := []struct {
		name   string
		field  string
		mutate func(map[string]any)
	}{
		{
			name:  "invalid URL",
			field: "notify_hub.url",
			mutate: func(nh map[string]any) {
				nh["url"] = "notify.pfei.online"
			},
		},
		{
			name:  "non-loopback HTTP without allow",
			field: "notify_hub.url",
			mutate: func(nh map[string]any) {
				nh["url"] = "http://notify.example.com"
			},
		},
		{
			name:  "timeout below minimum",
			field: "notify_hub.timeout_seconds",
			mutate: func(nh map[string]any) {
				nh["timeout_seconds"] = 1
			},
		},
		{
			name:  "timeout above maximum",
			field: "notify_hub.timeout_seconds",
			mutate: func(nh map[string]any) {
				nh["timeout_seconds"] = 301
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := validAlertSettingsBody()
			tc.mutate(body["notify_hub"].(map[string]any))
			rec := doJSON(t, router, http.MethodPut, "/api/v1/settings/alerts", testAdminKey, body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
			}
			errResp := decodeErrorResponseBody(t, rec.Body.Bytes())
			if errResp.Error.Code != "invalid_request" || errResp.Error.Field != tc.field {
				t.Fatalf("error = %+v, want invalid_request field %s", errResp.Error, tc.field)
			}
			if strings.Contains(rec.Body.String(), assumedSecret) {
				t.Fatalf("validation error leaked assumed key: %s", rec.Body.String())
			}
		})
	}
}

func TestAlertSettingsSessionCSRF(t *testing.T) {
	router, _ := newTestRouter(t)

	loginRec := doLogin(t, router, testAdminUsername, testAdminPassword)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login status = %d body=%s", loginRec.Code, loginRec.Body.String())
	}
	var login sessionResponse
	if err := json.Unmarshal(loginRec.Body.Bytes(), &login); err != nil {
		t.Fatal(err)
	}
	cookies := loginRec.Result().Cookies()
	if len(cookies) != 1 || login.CSRFToken == "" {
		t.Fatalf("login cookies=%+v csrf=%q", cookies, login.CSRFToken)
	}
	cookie := cookies[0]

	rec := doSession(t, router, http.MethodPut, "/api/v1/settings/alerts", validAlertSettingsBody(), cookie, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("session PUT without CSRF status = %d body=%s", rec.Code, rec.Body.String())
	}
	if errResp := decodeErrorResponseBody(t, rec.Body.Bytes()); errResp.Error.Code != "csrf_invalid" {
		t.Fatalf("session PUT without CSRF error = %+v", errResp.Error)
	}

	rec = doSession(t, router, http.MethodPut, "/api/v1/settings/alerts", validAlertSettingsBody(), cookie, login.CSRFToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("session PUT with CSRF status = %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "nh_send_plain_secret") {
		t.Fatalf("session PUT leaked send key: %s", rec.Body.String())
	}
	if got := decodeAlertSettingsBody(t, rec.Body.Bytes()); got.NotifyHub.SendKey != "***" {
		t.Fatalf("session PUT send_key = %q, want ***", got.NotifyHub.SendKey)
	}
}

func TestAlertSettingsAuditLogRedactsSecrets(t *testing.T) {
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	router, _ := newTestRouter(t)
	rec := doJSON(t, router, http.MethodPut, "/api/v1/settings/alerts", testAdminKey, validAlertSettingsBody())
	if rec.Code != http.StatusOK {
		t.Fatalf("save alert settings status = %d body=%s", rec.Code, rec.Body.String())
	}

	logs := buf.String()
	if strings.Contains(logs, "nh_send_plain_secret") || strings.Contains(logs, "notify.pfei.online") {
		t.Fatalf("logs leaked alert secret or URL: %s", logs)
	}
	found := false
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("decode log line %q: %v", line, err)
		}
		if entry["msg"] != "alert settings updated" {
			continue
		}
		found = true
		if entry["auth_scope"] != "admin" || entry["notify_hub_enabled"] != true ||
			entry["notify_hub_has_send_key"] != true {
			t.Fatalf("audit log entry = %+v", entry)
		}
		for _, removed := range []string{"notify_hub_channel_count", "notify_hub_channels"} {
			if _, ok := entry[removed]; ok {
				t.Fatalf("audit log entry unexpectedly has %s: %+v", removed, entry)
			}
		}
		if requestID, _ := entry["request_id"].(string); requestID == "" {
			t.Fatalf("audit log entry missing request_id: %+v", entry)
		}
	}
	if !found {
		t.Fatalf("missing audit log entry in logs: %s", logs)
	}
}

func TestAlertSettingsListNotifyHubChannels(t *testing.T) {
	router, svc := newTestRouter(t)
	const path = "/api/v1/settings/alerts/notify-hub/channels"

	if rec := doJSON(t, router, http.MethodGet, path, "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated channels status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, router, http.MethodGet, path, testOperatorKey, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("operator channels status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec := doJSON(t, router, http.MethodGet, path, testAdminKey, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unconfigured channels status = %d body=%s", rec.Code, rec.Body.String())
	}
	errResp := decodeErrorResponseBody(t, rec.Body.Bytes())
	if errResp.Error.Code != "invalid_request" || errResp.Error.Field != "notify_hub" {
		t.Fatalf("unconfigured channels error = %+v", errResp.Error)
	}

	const sendKey = "nh_send_http_channels_secret"
	notifyHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/send/context" || r.Header.Get("X-API-Key") != sendKey {
			t.Errorf("unexpected notify-hub request method=%s path=%s key=%q", r.Method, r.URL.Path, r.Header.Get("X-API-Key"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"route_id":"route-1","route_name":"production","route_enabled":true,"channels":[{"id":"ch-1","name":"ops-mail","type":"email","min_severity":"warning"},{"id":"ch-2","name":"ops-webhook","type":"webhook","min_severity":"info"}]}`))
	}))
	defer notifyHub.Close()
	ctx := context.Background()
	if _, err := svc.SaveAlertSettings(ctx, service.SaveAlertSettingsInput{
		NotifyHubEnabled:        false,
		NotifyHubURL:            notifyHub.URL,
		NotifyHubTimeoutSeconds: 25,
		NotifyHubSendKey:        sendKey,
	}); err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, router, http.MethodGet, path, testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("channels status = %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), sendKey) || strings.Contains(rec.Body.String(), notifyHub.URL) {
		t.Fatalf("channels response leaked secret or URL: %s", rec.Body.String())
	}
	var got struct {
		Items []struct {
			ID          string `json:"id"`
			Name        string `json:"name"`
			Type        string `json:"type"`
			MinSeverity string `json:"min_severity"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Items) != 2 || got.Items[0].ID != "ch-1" || got.Items[0].Name != "ops-mail" ||
		got.Items[0].Type != "email" || got.Items[0].MinSeverity != "warning" ||
		got.Items[1].Name != "ops-webhook" || got.Items[1].MinSeverity != "info" {
		t.Fatalf("channels response = %+v", got.Items)
	}
}

func TestAlertSettingsListNotifyHubChannelsUpstreamFailure(t *testing.T) {
	router, svc := newTestRouter(t)
	notifyHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("bad key"))
	}))
	defer notifyHub.Close()
	const sendKey = "nh_send_http_upstream_secret"
	if _, err := svc.SaveAlertSettings(context.Background(), service.SaveAlertSettingsInput{
		NotifyHubEnabled:        false,
		NotifyHubURL:            notifyHub.URL,
		NotifyHubTimeoutSeconds: 25,
		NotifyHubSendKey:        sendKey,
	}); err != nil {
		t.Fatal(err)
	}
	rec := doJSON(t, router, http.MethodGet, "/api/v1/settings/alerts/notify-hub/channels", testAdminKey, nil)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("upstream failure status = %d body=%s", rec.Code, rec.Body.String())
	}
	errResp := decodeErrorResponseBody(t, rec.Body.Bytes())
	if errResp.Error.Code != "upstream_error" || !strings.Contains(errResp.Error.Message, "HTTP 401") {
		t.Fatalf("upstream failure error = %+v", errResp.Error)
	}
	if strings.Contains(rec.Body.String(), sendKey) {
		t.Fatalf("upstream failure leaked send key: %s", rec.Body.String())
	}
}

func TestAlertSettingsListNotifyHubChannelsDisabledRoute(t *testing.T) {
	router, svc := newTestRouter(t)
	notifyHub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/send/context" {
			t.Errorf("unexpected notify-hub request method=%s path=%s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"route_id":"route-1","route_name":"production","route_enabled":false,"channels":[]}`))
	}))
	defer notifyHub.Close()
	const sendKey = "nh_send_http_disabled_route_secret"
	if _, err := svc.SaveAlertSettings(context.Background(), service.SaveAlertSettingsInput{
		NotifyHubEnabled:        false,
		NotifyHubURL:            notifyHub.URL,
		NotifyHubTimeoutSeconds: 25,
		NotifyHubSendKey:        sendKey,
	}); err != nil {
		t.Fatal(err)
	}
	rec := doJSON(t, router, http.MethodGet, "/api/v1/settings/alerts/notify-hub/channels", testAdminKey, nil)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("disabled route status = %d body=%s", rec.Code, rec.Body.String())
	}
	errResp := decodeErrorResponseBody(t, rec.Body.Bytes())
	if errResp.Error.Code != "upstream_error" || !strings.Contains(errResp.Error.Message, "route_disabled") {
		t.Fatalf("disabled route error = %+v", errResp.Error)
	}
	for _, leaked := range []string{sendKey, notifyHub.URL, "production"} {
		if strings.Contains(rec.Body.String(), leaked) {
			t.Fatalf("disabled route response leaked %q: %s", leaked, rec.Body.String())
		}
	}
}
