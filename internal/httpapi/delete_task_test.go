package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"tickd/internal/model"
	"tickd/internal/store"
)

func createTaskAndRun(t *testing.T, router http.Handler, name string) (string, string) {
	t.Helper()
	rec := doJSON(t, router, http.MethodPost, "/api/v1/tasks", testAdminKey, taskBody(name))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create task status = %d body=%s", rec.Code, rec.Body.String())
	}
	var task taskDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &task); err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, router, http.MethodPost, "/api/v1/tasks/"+task.ID+"/run", testAdminKey, nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("trigger task status = %d body=%s", rec.Code, rec.Body.String())
	}
	var trigger runIDResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &trigger); err != nil {
		t.Fatal(err)
	}
	return task.ID, trigger.RunID
}

func TestDeleteTaskRemovesRunRecords(t *testing.T) {
	router, _, st := newTestRouterWithStore(t)
	taskID, runID := createTaskAndRun(t, router, "delete-runs")

	if rec := doJSON(t, router, http.MethodDelete, "/api/v1/tasks/"+taskID, testAdminKey, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete task status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, router, http.MethodGet, "/api/v1/tasks/"+taskID, testAdminKey, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("get deleted task status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, router, http.MethodGet, "/api/v1/runs/"+runID, testAdminKey, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("get deleted run status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec := doJSON(t, router, http.MethodGet, "/api/v1/runs?task_id="+taskID, testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list runs status = %d body=%s", rec.Code, rec.Body.String())
	}
	var runs runListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &runs); err != nil {
		t.Fatal(err)
	}
	if runs.Total != 0 || len(runs.Items) != 0 {
		t.Fatalf("runs after delete = total %d items %+v", runs.Total, runs.Items)
	}
	if rec := doJSON(t, router, http.MethodDelete, "/api/v1/tasks/"+taskID, testAdminKey, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("repeat delete status = %d body=%s", rec.Code, rec.Body.String())
	}
	_ = st
}

func TestDeleteTaskRejectsRunningRunOverHTTP(t *testing.T) {
	router, _, st := newTestRouterWithStore(t)
	taskID, runID := createTaskAndRun(t, router, "delete-running")

	claimed, err := st.ClaimNextRun(context.Background(), time.Now().UTC().Add(time.Hour))
	if err != nil || claimed == nil || claimed.ID != runID || claimed.Status != model.RunRunning {
		t.Fatalf("claim run: %+v err=%v", claimed, err)
	}
	rec := doJSON(t, router, http.MethodDelete, "/api/v1/tasks/"+taskID, testAdminKey, nil)
	if rec.Code != http.StatusConflict {
		t.Fatalf("delete running task status = %d body=%s", rec.Code, rec.Body.String())
	}
	var errResp errorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
		t.Fatal(err)
	}
	if errResp.Error.Code != "conflict" {
		t.Fatalf("error code = %q, want conflict", errResp.Error.Code)
	}
	if rec := doJSON(t, router, http.MethodGet, "/api/v1/tasks/"+taskID, testAdminKey, nil); rec.Code != http.StatusOK {
		t.Fatalf("task after rejected delete status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, router, http.MethodGet, "/api/v1/runs/"+runID, testAdminKey, nil); rec.Code != http.StatusOK {
		t.Fatalf("run after rejected delete status = %d body=%s", rec.Code, rec.Body.String())
	}

	if _, err := st.FinishRun(context.Background(), runID, store.RunFinish{
		Status:     model.RunSucceeded,
		FinishedAt: time.Now().UTC(),
		DurationMS: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if rec := doJSON(t, router, http.MethodDelete, "/api/v1/tasks/"+taskID, testAdminKey, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("delete finished task status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, router, http.MethodGet, "/api/v1/runs/"+runID, testAdminKey, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("get deleted run status = %d body=%s", rec.Code, rec.Body.String())
	}
}
