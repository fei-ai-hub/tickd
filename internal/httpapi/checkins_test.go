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
