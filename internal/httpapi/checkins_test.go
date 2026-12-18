package httpapi

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tickd/internal/config"
)

func writeCheckinTestPlugin(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "v2ex")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "checkin.py"), []byte("print('ok')\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := `{
		"id": "v2ex",
		"name": "V2EX",
		"description": "test plugin",
		"entry": "checkin.py",
		"args": ["--json"],
		"timeout_seconds": 10,
		"schedule": {"cron": "30 9,10 * * *", "timezone": "Asia/Shanghai"},
		"fields": [
			{"key": "V2EX_COOKIE", "label": "Cookie", "type": "textarea", "required": true, "secret": true}
		]
	}`
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestCheckinEndpoints(t *testing.T) {
	pluginRoot := writeCheckinTestPlugin(t)
	badDir := filepath.Join(pluginRoot, "bad")
	if err := os.MkdirAll(badDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badDir, "plugin.json"), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	router, _ := newTestRouter(t, func(cfg *config.Config) {
		cfg.CheckinDir = pluginRoot
	})

	if rec := doJSON(t, router, http.MethodGet, "/api/v1/checkins", testOperatorKey, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("operator checkins status = %d body=%s", rec.Code, rec.Body.String())
	}

	rec := doJSON(t, router, http.MethodGet, "/api/v1/checkins", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list checkins status = %d body=%s", rec.Code, rec.Body.String())
	}
	var list checkinListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 || list.Items[0].ID != "v2ex" || list.Items[0].Configured {
		t.Fatalf("checkin list = %+v", list)
	}
	if len(list.Warnings) != 1 {
		t.Fatalf("checkin warnings = %v", list.Warnings)
	}

	if rec := doJSON(t, router, http.MethodPut, "/api/v1/checkins/v2ex", testAdminKey, map[string]any{
		"values": map[string]string{},
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing required status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, router, http.MethodPut, "/api/v1/checkins/v2ex", testAdminKey, map[string]any{
		"values": map[string]string{"UNKNOWN": "x"},
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, router, http.MethodPut, "/api/v1/checkins/missing", testAdminKey, map[string]any{
		"values": map[string]string{},
	}); rec.Code != http.StatusNotFound {
		t.Fatalf("missing plugin status = %d body=%s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, router, http.MethodPut, "/api/v1/checkins/v2ex", testAdminKey, map[string]any{
		"values": map[string]string{"V2EX_COOKIE": "A2=abc; PB3_SESSION=def"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("save checkin status = %d body=%s", rec.Code, rec.Body.String())
	}
	var saved checkinDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	if !saved.Configured || saved.TaskID == "" || saved.Values["V2EX_COOKIE"] != "***" {
		t.Fatalf("saved checkin = %+v", saved)
	}
	if saved.Schedule.Cron != "30 9,10 * * *" || saved.Schedule.Timezone != "Asia/Shanghai" {
		t.Fatalf("saved schedule = %+v", saved.Schedule)
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/tasks/"+saved.TaskID, testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get task status = %d body=%s", rec.Code, rec.Body.String())
	}
	var task taskDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &task); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(task.Config), "V2EX_COOKIE") || !strings.Contains(string(task.Config), "A2=abc") {
		t.Fatalf("task config = %s", task.Config)
	}

	// An empty secret field means "keep the existing value".
	rec = doJSON(t, router, http.MethodPut, "/api/v1/checkins/v2ex", testAdminKey, map[string]any{
		"values": map[string]string{"V2EX_COOKIE": ""},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("save empty secret status = %d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Values["V2EX_COOKIE"] != "***" {
		t.Fatalf("secret mask after empty save = %+v", saved.Values)
	}

	rec = doJSON(t, router, http.MethodPost, "/api/v1/checkins/v2ex/run", testAdminKey, nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("run checkin status = %d body=%s", rec.Code, rec.Body.String())
	}
	var run runIDResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &run); err != nil || run.RunID == "" {
		t.Fatalf("run response = %+v err=%v", run, err)
	}
	rec = doJSON(t, router, http.MethodGet, "/api/v1/runs/"+run.RunID, testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get run status = %d body=%s", rec.Code, rec.Body.String())
	}
	var gotRun runDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &gotRun); err != nil {
		t.Fatal(err)
	}
	if gotRun.Status != "queued" {
		t.Fatalf("run status = %s", gotRun.Status)
	}

	if rec := doJSON(t, router, http.MethodPost, "/api/v1/checkins/v2ex/run", testOperatorKey, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("operator run status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestCheckinTypedFieldDTOAndValidation(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "typed")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "checkin.py"), []byte("print('{}')\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := `{
		"id": "typed", "name": "Typed", "entry": "checkin.py", "timeout_seconds": 10,
		"schedule": {"cron": "0 9 * * *"},
		"fields": [
			{
				"key": "MODE", "label": "Mode", "type": "select", "default": "a",
				"options": [{"value": "a", "label": "A"}, {"value": "b", "label": "B"}]
			},
			{"key": "ENABLED", "label": "Enabled", "type": "checkbox", "default": "true"}
		]
	}`
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	router, _ := newTestRouter(t, func(cfg *config.Config) {
		cfg.CheckinDir = root
	})
	rec := doJSON(t, router, http.MethodGet, "/api/v1/checkins", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Items []struct {
			ID     string `json:"id"`
			Fields []struct {
				Key     string `json:"key"`
				Type    string `json:"type"`
				Default string `json:"default"`
				Options []struct {
					Value string `json:"value"`
					Label string `json:"label"`
				} `json:"options"`
			} `json:"fields"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Items) != 1 || payload.Items[0].ID != "typed" || len(payload.Items[0].Fields) != 2 {
		t.Fatalf("payload = %+v", payload)
	}
	mode := payload.Items[0].Fields[0]
	if mode.Type != "select" || mode.Default != "a" || len(mode.Options) != 2 ||
		mode.Options[0].Value != "a" || mode.Options[0].Label != "A" ||
		mode.Options[1].Value != "b" || mode.Options[1].Label != "B" {
		t.Fatalf("mode field = %+v", mode)
	}
	flag := payload.Items[0].Fields[1]
	if flag.Type != "checkbox" || flag.Default != "true" || len(flag.Options) != 0 {
		t.Fatalf("checkbox field = %+v", flag)
	}
	var rawPayload struct {
		Items []struct {
			Fields []map[string]json.RawMessage `json:"fields"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rawPayload); err != nil {
		t.Fatal(err)
	}
	if _, ok := rawPayload.Items[0].Fields[0]["options"]; !ok {
		t.Fatal("select field DTO must include options")
	}
	if _, ok := rawPayload.Items[0].Fields[1]["options"]; ok {
		t.Fatal("checkbox field DTO must omit options")
	}

	rec = doJSON(t, router, http.MethodPut, "/api/v1/checkins/typed", testAdminKey, map[string]any{
		"values": map[string]string{"MODE": "invalid", "ENABLED": "false"},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid select status = %d body=%s", rec.Code, rec.Body.String())
	}
	errResp := decodeErrorResponseBody(t, rec.Body.Bytes())
	if errResp.Error.Code != "invalid_request" || errResp.Error.Field != "values.MODE" {
		t.Fatalf("invalid select error = %+v", errResp.Error)
	}
}
