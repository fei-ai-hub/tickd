package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func doRaw(t *testing.T, router http.Handler, method, path, key, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("X-API-Key", key)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestBindJSONRejectsTopLevelNull(t *testing.T) {
	router, _ := newTestRouter(t)

	rec := doJSON(t, router, http.MethodPost, "/api/v1/tasks", testAdminKey, taskBody("null-body-task"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create task status = %d body=%s", rec.Code, rec.Body.String())
	}
	var task taskDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &task); err != nil {
		t.Fatal(err)
	}

	rec = doRaw(t, router, http.MethodPatch, "/api/v1/tasks/"+task.ID, testAdminKey, "null")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("null patch status = %d body=%s", rec.Code, rec.Body.String())
	}
	var errorBody errorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &errorBody); err != nil {
		t.Fatal(err)
	}
	if errorBody.Error.Code != "invalid_request" {
		t.Fatalf("null patch error code = %q, want invalid_request", errorBody.Error.Code)
	}
	rec = doJSON(t, router, http.MethodGet, "/api/v1/tasks/"+task.ID, testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get task status = %d body=%s", rec.Code, rec.Body.String())
	}
	var after taskDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &after); err != nil {
		t.Fatal(err)
	}
	if after.Revision != task.Revision {
		t.Fatalf("revision after rejected null patch = %d, want %d", after.Revision, task.Revision)
	}

	validSettings := map[string]any{
		"notify_hub": map[string]any{
			"enabled":         true,
			"url":             "https://notify.example.com",
			"timeout_seconds": 25,
			"send_key":        "nh_send_secret",
		},
	}
	rec = doJSON(t, router, http.MethodPut, "/api/v1/settings/alerts", testAdminKey, validSettings)
	if rec.Code != http.StatusOK {
		t.Fatalf("save alert settings status = %d body=%s", rec.Code, rec.Body.String())
	}

	rec = doRaw(t, router, http.MethodPut, "/api/v1/settings/alerts", testAdminKey, "null")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("null alert settings status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, router, http.MethodGet, "/api/v1/settings/alerts", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get alert settings status = %d body=%s", rec.Code, rec.Body.String())
	}
	var settings alertSettingsDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &settings); err != nil {
		t.Fatal(err)
	}
	if !settings.NotifyHub.Enabled || settings.NotifyHub.URL != "https://notify.example.com" {
		t.Fatalf("alert settings changed after rejected null body: %+v", settings.NotifyHub)
	}
	if settings.NotifyHub.SendKey != "***" {
		t.Fatalf("alert send key = %q, want masked", settings.NotifyHub.SendKey)
	}
}
