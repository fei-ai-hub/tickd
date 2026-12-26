package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"tickd/internal/model"
)

func TestRunFilterAndSummaryEndpoints(t *testing.T) {
	router, _, st := newTestRouterWithStore(t)

	rec := doJSON(t, router, http.MethodPost, "/api/v1/tasks", testAdminKey, taskBody("run-filter-task"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create task status = %d body=%s", rec.Code, rec.Body.String())
	}
	var task taskDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &task); err != nil {
		t.Fatal(err)
	}

	trigger := func() string {
		t.Helper()
		rec := doJSON(t, router, http.MethodPost, "/api/v1/tasks/"+task.ID+"/run", testOperatorKey, nil)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("trigger status = %d body=%s", rec.Code, rec.Body.String())
		}
		var out runIDResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.RunID
	}
	queuedID := trigger()
	canceledID := trigger()
	rec = doJSON(t, router, http.MethodPost, "/api/v1/runs/"+canceledID+"/cancel", testOperatorKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel status = %d body=%s", rec.Code, rec.Body.String())
	}
	if err := st.SetRunAlertStatus(context.Background(), canceledID, model.AlertStatusFailed); err != nil {
		t.Fatal(err)
	}

	// Multi-value status and alert status filters.
	rec = doJSON(t, router, http.MethodGet, "/api/v1/runs?status=queued,running", testOperatorKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("multi-status list status = %d body=%s", rec.Code, rec.Body.String())
	}
	var list runListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Total != 1 || list.Items[0].ID != queuedID {
		t.Fatalf("multi-status list = %+v, want queued run %s", list, queuedID)
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/runs?alert_status=failed,partial,dropped", testOperatorKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("alert-status list status = %d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Total != 1 || list.Items[0].ID != canceledID {
		t.Fatalf("alert-status list = %+v, want canceled run %s", list, canceledID)
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/runs?trigger=manual&page_size=1", testOperatorKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("trigger filter status = %d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Total != 2 || len(list.Items) != 1 || list.PageSize != 1 {
		t.Fatalf("trigger/page filter = %+v", list)
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/runs?retry_of_run_id="+queuedID, testOperatorKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("retry filter status = %d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Total != 0 {
		t.Fatalf("retry_of_run_id filter total = %d, want 0", list.Total)
	}

	// Summary is scoped by task/trigger/time but not by status/alert filters.
	rec = doJSON(t, router, http.MethodGet, "/api/v1/runs/summary", testOperatorKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("summary status = %d body=%s", rec.Code, rec.Body.String())
	}
	var summary runSummaryDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &summary); err != nil {
		t.Fatal(err)
	}
	want := runSummaryDTO{Total: 2, Running: 1, AlertAbnormal: 1}
	if summary != want {
		t.Fatalf("summary = %+v, want %+v", summary, want)
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/runs/summary?trigger=schedule", testOperatorKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("scheduled summary status = %d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &summary); err != nil {
		t.Fatal(err)
	}
	if summary != (runSummaryDTO{}) {
		t.Fatalf("scheduled summary = %+v, want zero", summary)
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/runs/summary?from=not-a-time", testOperatorKey, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid summary from status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, router, http.MethodGet, "/api/v1/runs/summary", "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated summary status = %d", rec.Code)
	}
}
