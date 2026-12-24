package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"tickd/internal/model"
)

func TestTaskAlertEnabledAPI(t *testing.T) {
	router, _ := newTestRouter(t)

	rec := doJSON(t, router, http.MethodPost, "/api/v1/tasks", testAdminKey, taskBody("alert-default"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create default status = %d body=%s", rec.Code, rec.Body.String())
	}
	var created taskDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if !created.AlertEnabled {
		t.Fatalf("default task alert_enabled = false, want true")
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/tasks/"+created.ID, testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get task status = %d body=%s", rec.Code, rec.Body.String())
	}
	var detail taskDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if !detail.AlertEnabled {
		t.Fatalf("detail task alert_enabled = false, want true")
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/tasks", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list tasks status = %d body=%s", rec.Code, rec.Body.String())
	}
	var list taskListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 || !list.Items[0].AlertEnabled {
		t.Fatalf("list tasks = %+v, want alert_enabled true", list.Items)
	}

	rec = doJSON(t, router, http.MethodPatch, "/api/v1/tasks/"+created.ID, testAdminKey, map[string]any{
		"alert_enabled": false,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("patch alert_enabled status = %d body=%s", rec.Code, rec.Body.String())
	}
	var patched taskDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &patched); err != nil {
		t.Fatal(err)
	}
	if patched.AlertEnabled {
		t.Fatalf("patched alert_enabled = true, want false")
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/tasks/"+created.ID, testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get patched task status = %d body=%s", rec.Code, rec.Body.String())
	}
	var persisted taskDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &persisted); err != nil {
		t.Fatal(err)
	}
	if persisted.AlertEnabled {
		t.Fatalf("persisted alert_enabled = true, want false")
	}

	offBody := taskBody("alert-off")
	offBody["alert_enabled"] = false
	rec = doJSON(t, router, http.MethodPost, "/api/v1/tasks", testAdminKey, offBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create disabled status = %d body=%s", rec.Code, rec.Body.String())
	}
	var disabled taskDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &disabled); err != nil {
		t.Fatal(err)
	}
	if disabled.AlertEnabled {
		t.Fatalf("explicit alert_enabled false = true, want false")
	}
}

func TestTaskAlertOnSuccessAPI(t *testing.T) {
	router, _ := newTestRouter(t)
	rawTask := func(rec *httptest.ResponseRecorder) map[string]any {
		t.Helper()
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body
	}

	rec := doJSON(t, router, http.MethodPost, "/api/v1/tasks", testAdminKey, taskBody("success-default"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create default status = %d body=%s", rec.Code, rec.Body.String())
	}
	createdRaw := rawTask(rec)
	if val, ok := createdRaw["alert_on_success"]; !ok || val != false {
		t.Fatalf("default alert_on_success = %#v present=%v, want false", val, ok)
	}
	createdID, _ := createdRaw["id"].(string)
	if createdID == "" {
		t.Fatalf("created task missing id: %v", createdRaw)
	}

	onBody := taskBody("success-on")
	onBody["alert_on_success"] = true
	rec = doJSON(t, router, http.MethodPost, "/api/v1/tasks", testAdminKey, onBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create success alert status = %d body=%s", rec.Code, rec.Body.String())
	}
	onRaw := rawTask(rec)
	if got := onRaw["alert_on_success"]; got != true {
		t.Fatalf("created alert_on_success = %#v, want true", got)
	}
	onID, _ := onRaw["id"].(string)

	rec = doJSON(t, router, http.MethodGet, "/api/v1/tasks", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d body=%s", rec.Code, rec.Body.String())
	}
	var list struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, item := range list.Items {
		id, _ := item["id"].(string)
		v, _ := item["alert_on_success"].(bool)
		seen[id] = v
	}
	if v, ok := seen[createdID]; !ok || v {
		t.Fatalf("list default alert_on_success = %v present=%v, want false", v, ok)
	}
	if v, ok := seen[onID]; !ok || !v {
		t.Fatalf("list enabled alert_on_success = %v present=%v, want true", v, ok)
	}

	rec = doJSON(t, router, http.MethodPatch, "/api/v1/tasks/"+createdID, testAdminKey, map[string]any{
		"alert_on_success": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("patch alert_on_success status = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := rawTask(rec)["alert_on_success"]; got != true {
		t.Fatalf("patched alert_on_success = %#v, want true", got)
	}
	rec = doJSON(t, router, http.MethodGet, "/api/v1/tasks/"+createdID, testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get patched task status = %d body=%s", rec.Code, rec.Body.String())
	}
	if got := rawTask(rec)["alert_on_success"]; got != true {
		t.Fatalf("persisted alert_on_success = %#v, want true", got)
	}

	rec = doJSON(t, router, http.MethodPatch, "/api/v1/tasks/"+onID, testAdminKey, map[string]any{
		"alert_on_success_typo": true,
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("patch unknown success field status = %d body=%s, want 400", rec.Code, rec.Body.String())
	}
}

func TestRunAlertStatusAndDeliveriesAPI(t *testing.T) {
	ctx := context.Background()
	router, _, st := newTestRouterWithStore(t)

	rec := doJSON(t, router, http.MethodPost, "/api/v1/tasks", testAdminKey, taskBody("alert-run"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d body=%s", rec.Code, rec.Body.String())
	}
	var task taskDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &task); err != nil {
		t.Fatal(err)
	}

	rec = doJSON(t, router, http.MethodPost, "/api/v1/tasks/"+task.ID+"/run", testOperatorKey, nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("trigger status = %d body=%s", rec.Code, rec.Body.String())
	}
	var trigger runIDResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &trigger); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	if err := st.RecordRunAlertOutcome(ctx, trigger.RunID, "", []model.RunAlertDelivery{
		{RunID: trigger.RunID, Target: "webhook", Status: model.AlertDeliverySuccess, UpdatedAt: now},
		{RunID: trigger.RunID, Target: "notify_hub", Status: model.AlertDeliveryFailed, Error: "boom", UpdatedAt: now},
	}); err != nil {
		t.Fatal(err)
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/runs/"+trigger.RunID, testOperatorKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get run status = %d body=%s", rec.Code, rec.Body.String())
	}
	var run runDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &run); err != nil {
		t.Fatal(err)
	}
	if run.AlertStatus != string(model.AlertStatusPartial) {
		t.Fatalf("run alert_status = %q, want %q", run.AlertStatus, model.AlertStatusPartial)
	}
	if len(run.AlertDeliveries) != 2 {
		t.Fatalf("run alert_deliveries len = %d, want 2: %+v", len(run.AlertDeliveries), run.AlertDeliveries)
	}
	if run.AlertDeliveries[0].Target != "webhook" || run.AlertDeliveries[0].Status != string(model.AlertDeliverySuccess) ||
		run.AlertDeliveries[0].Error != "" || run.AlertDeliveries[0].UpdatedAt != formatTime(now) {
		t.Fatalf("first delivery = %+v", run.AlertDeliveries[0])
	}
	if run.AlertDeliveries[1].Target != "notify_hub" || run.AlertDeliveries[1].Status != string(model.AlertDeliveryFailed) ||
		run.AlertDeliveries[1].Error != "boom" || run.AlertDeliveries[1].UpdatedAt != formatTime(now) {
		t.Fatalf("second delivery = %+v", run.AlertDeliveries[1])
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/runs?task_id="+task.ID, testOperatorKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list runs status = %d body=%s", rec.Code, rec.Body.String())
	}
	rawList := rec.Body.Bytes()
	var list runListResponse
	if err := json.Unmarshal(rawList, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 || list.Items[0].AlertStatus != string(model.AlertStatusPartial) {
		t.Fatalf("list runs = %+v, want alert_status partial", list.Items)
	}
	var rawMap map[string]any
	if err := json.Unmarshal(rawList, &rawMap); err != nil {
		t.Fatal(err)
	}
	items, ok := rawMap["items"].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("raw list items = %#v", rawMap["items"])
	}
	item, ok := items[0].(map[string]any)
	if !ok {
		t.Fatalf("raw list item = %#v", items[0])
	}
	if _, exists := item["alert_deliveries"]; exists {
		t.Fatalf("list run item must not include alert_deliveries: %s", rawList)
	}

	rec = doJSON(t, router, http.MethodPost, "/api/v1/tasks/"+task.ID+"/run", testOperatorKey, nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("trigger second status = %d body=%s", rec.Code, rec.Body.String())
	}
	var trigger2 runIDResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &trigger2); err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, router, http.MethodGet, "/api/v1/runs/"+trigger2.RunID, testOperatorKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get fresh run status = %d body=%s", rec.Code, rec.Body.String())
	}
	var fresh runDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &fresh); err != nil {
		t.Fatal(err)
	}
	if fresh.AlertStatus != "" || len(fresh.AlertDeliveries) != 0 {
		t.Fatalf("fresh run alert_status=%q deliveries=%+v, want empty", fresh.AlertStatus, fresh.AlertDeliveries)
	}
	var freshMap map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &freshMap); err != nil {
		t.Fatal(err)
	}
	if _, exists := freshMap["alert_deliveries"]; exists {
		t.Fatalf("fresh run must omit alert_deliveries: %s", rec.Body.String())
	}
}

func TestRunAlertAPIUnknownFieldsStillRejected(t *testing.T) {
	router, _ := newTestRouter(t)

	rec := doJSON(t, router, http.MethodPost, "/api/v1/tasks", testAdminKey, taskBody("alert-unknown"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d body=%s", rec.Code, rec.Body.String())
	}
	var task taskDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &task); err != nil {
		t.Fatal(err)
	}

	rec = doJSON(t, router, http.MethodPatch, "/api/v1/tasks/"+task.ID, testAdminKey, map[string]any{
		"alert_enabled_typo": false,
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("patch unknown field status = %d body=%s, want 400", rec.Code, rec.Body.String())
	}
}
