package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"tickd/internal/model"
	"tickd/internal/service"
	"tickd/internal/snapshot"
	"tickd/internal/store"
)

func seedHTTPFailure(t *testing.T, st *store.SQLiteStore, name string, groupID *string, errMsg string, now time.Time) (*model.Task, *model.FailurePoolItem) {
	t.Helper()
	ctx := context.Background()
	task := &model.Task{
		ID: uuid.NewString(), Name: name, Type: model.TaskTypeShell,
		Config: json.RawMessage(`{"command":"true"}`), ScheduleKind: model.ScheduleInterval,
		IntervalSeconds: 3600, Timezone: "UTC", Enabled: true, AlertEnabled: true,
		MisfirePolicy: model.MisfireSkip, ConcurrencyPolicy: model.ConcurrencyForbid,
		TimeoutSeconds: 5, MaxAttempts: 1, RetryBackoffSeconds: 1, Revision: 1,
		GroupID: groupID, CreatedAt: now, UpdatedAt: now,
	}
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	finishHTTPRun(t, st, task, model.RunFailed, now, errMsg)
	item, err := st.GetFailurePoolItemByTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	return task, item
}

func finishHTTPRun(t *testing.T, st *store.SQLiteStore, task *model.Task, status model.RunStatus, now time.Time, errMsg string) {
	t.Helper()
	ctx := context.Background()
	snap, err := snapshot.Build(task)
	if err != nil {
		t.Fatal(err)
	}
	run := &model.TaskRun{
		ID: uuid.NewString(), TaskID: task.ID, TaskName: task.Name, TaskType: task.Type,
		Trigger: model.TriggerManual, Attempt: 1, ScheduledAt: now,
		ConfigSnapshot: snap, CreatedAt: now,
	}
	if err := st.CreateManualRun(ctx, run, 0, 1000); err != nil {
		t.Fatal(err)
	}
	claimed, err := st.ClaimNextRun(ctx, now)
	if err != nil || claimed == nil {
		t.Fatalf("claim run: %+v err=%v", claimed, err)
	}
	if _, err := st.FinishRun(ctx, claimed.ID, store.RunFinish{
		Status: status, FinishedAt: now.Add(time.Second), Error: errMsg,
	}); err != nil {
		t.Fatal(err)
	}
}

func decodeFailurePoolList(t *testing.T, data []byte) failurePoolListResponse {
	t.Helper()
	var list failurePoolListResponse
	if err := json.Unmarshal(data, &list); err != nil {
		t.Fatalf("decode failure pool list: %v body=%s", err, data)
	}
	return list
}

func TestFailurePoolAPIQueriesAndPermissions(t *testing.T) {
	router, svc, st := newTestRouterWithStore(t)
	now := time.Date(2026, 12, 26, 4, 0, 0, 0, time.UTC)
	group := &model.TaskGroup{ID: uuid.NewString(), Name: "ops", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateTaskGroup(context.Background(), group); err != nil {
		t.Fatal(err)
	}
	_, itemA := seedHTTPFailure(t, st, "alpha-backup", &group.ID, "connection refused", now)
	_, itemB := seedHTTPFailure(t, st, "beta-check", nil, "timeout occurred", now.Add(time.Second))
	taskC, _ := seedHTTPFailure(t, st, "deleted-task", nil, "gone", now.Add(2*time.Second))
	if _, err := svc.ApplyFailurePoolAction(context.Background(), itemB.ID, model.FailurePoolActionHandled, service.FailurePoolActionMeta{Source: "web_ui", Actor: "admin"}); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteTask(context.Background(), taskC.ID); err != nil {
		t.Fatal(err)
	}

	if rec := doJSON(t, router, http.MethodGet, "/api/v1/failure-pool", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth GET status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec := doJSON(t, router, http.MethodGet, "/api/v1/failure-pool", testOperatorKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("operator GET status = %d body=%s", rec.Code, rec.Body.String())
	}
	list := decodeFailurePoolList(t, rec.Body.Bytes())
	if list.Total != 1 || len(list.Items) != 1 || list.Items[0].ID != itemA.ID {
		t.Fatalf("default list = %+v", list)
	}
	got := list.Items[0]
	if got.TaskID == "" || got.TaskName != "alpha-backup" || got.TaskType != "shell" ||
		got.GroupID == nil || *got.GroupID != group.ID || got.GroupName != "ops" ||
		got.LatestRunID == nil || got.Status != "failed" || got.ErrorSummary != "connection refused" ||
		got.FailureCount != 1 || got.State != "open" || got.FirstFailedAt == "" ||
		got.LastFailedAt == "" || got.StateChangedAt == "" || got.CreatedAt == "" || got.UpdatedAt == "" {
		t.Fatalf("item DTO = %+v", got)
	}
	if _, err := time.Parse(time.RFC3339, got.LastFailedAt); err != nil {
		t.Fatalf("last_failed_at = %q err=%v", got.LastFailedAt, err)
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/failure-pool?state=handled", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("handled filter status = %d body=%s", rec.Code, rec.Body.String())
	}
	if list = decodeFailurePoolList(t, rec.Body.Bytes()); list.Total != 1 || list.Items[0].ID != itemB.ID {
		t.Fatalf("handled filter = %+v", list)
	}
	rec = doJSON(t, router, http.MethodGet, "/api/v1/failure-pool?state=open,handled", testAdminKey, nil)
	if list = decodeFailurePoolList(t, rec.Body.Bytes()); rec.Code != http.StatusOK || list.Total != 2 {
		t.Fatalf("multi state filter = %+v code=%d", list, rec.Code)
	}
	rec = doJSON(t, router, http.MethodGet, "/api/v1/failure-pool?task_id="+itemA.TaskID, testAdminKey, nil)
	if list = decodeFailurePoolList(t, rec.Body.Bytes()); rec.Code != http.StatusOK || list.Total != 1 || list.Items[0].ID != itemA.ID {
		t.Fatalf("task filter = %+v code=%d", list, rec.Code)
	}
	rec = doJSON(t, router, http.MethodGet, "/api/v1/failure-pool?group_id="+group.ID, testAdminKey, nil)
	if list = decodeFailurePoolList(t, rec.Body.Bytes()); rec.Code != http.StatusOK || list.Total != 1 || list.Items[0].ID != itemA.ID {
		t.Fatalf("group filter = %+v code=%d", list, rec.Code)
	}
	rec = doJSON(t, router, http.MethodGet, "/api/v1/failure-pool?state=open,handled&group_id=none", testAdminKey, nil)
	if list = decodeFailurePoolList(t, rec.Body.Bytes()); rec.Code != http.StatusOK || list.Total != 1 || list.Items[0].ID != itemB.ID {
		t.Fatalf("none group filter = %+v code=%d", list, rec.Code)
	}
	rec = doJSON(t, router, http.MethodGet, "/api/v1/failure-pool?state=open,handled&q=REFUSED", testAdminKey, nil)
	if list = decodeFailurePoolList(t, rec.Body.Bytes()); rec.Code != http.StatusOK || list.Total != 1 || list.Items[0].ID != itemA.ID {
		t.Fatalf("q filter = %+v code=%d", list, rec.Code)
	}
	rec = doJSON(t, router, http.MethodGet, "/api/v1/failure-pool?state=open,handled&page=2&page_size=1", testAdminKey, nil)
	if list = decodeFailurePoolList(t, rec.Body.Bytes()); rec.Code != http.StatusOK || list.Total != 2 || len(list.Items) != 1 || list.Page != 2 || list.PageSize != 1 {
		t.Fatalf("pagination = %+v code=%d", list, rec.Code)
	}

	for _, path := range []string{
		"/api/v1/failure-pool?state=bogus",
		"/api/v1/failure-pool?q=" + stringsRepeat("a", 129),
		"/api/v1/failure-pool?page_size=101",
	} {
		rec = doJSON(t, router, http.MethodGet, path, testAdminKey, nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s status = %d body=%s", path, rec.Code, rec.Body.String())
		}
	}

	// Empty list is serialized as [] rather than null.
	rec = doJSON(t, router, http.MethodGet, "/api/v1/failure-pool?state=resolved", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("resolved empty status = %d", rec.Code)
	}
	var rawEmpty struct {
		Items json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rawEmpty); err != nil || string(rawEmpty.Items) != "[]" {
		t.Fatalf("empty items raw = %s err=%v", rawEmpty.Items, err)
	}
}

func stringsRepeat(s string, count int) string {
	var b bytes.Buffer
	for i := 0; i < count; i++ {
		b.WriteString(s)
	}
	return b.String()
}

func TestFailurePoolAPIActionsPermissionsAndCSRF(t *testing.T) {
	router, _, st := newTestRouterWithStore(t)
	now := time.Date(2026, 12, 26, 4, 0, 0, 0, time.UTC)
	task, item := seedHTTPFailure(t, st, "action-task", nil, "boom", now)

	// Admin API key transitions.
	rec := doJSON(t, router, http.MethodPost, "/api/v1/failure-pool/"+item.ID+"/ignore", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin ignore status = %d body=%s", rec.Code, rec.Body.String())
	}
	var dto failurePoolItemDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &dto); err != nil || dto.State != "ignored" {
		t.Fatalf("ignore DTO = %+v err=%v", dto, err)
	}
	rec = doJSON(t, router, http.MethodPost, "/api/v1/failure-pool/"+item.ID+"/ignore", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("idempotent ignore status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, router, http.MethodPost, "/api/v1/failure-pool/"+item.ID+"/restore", testOperatorKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("operator restore status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, router, http.MethodPost, "/api/v1/failure-pool/"+item.ID+"/handle", testOperatorKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("operator handle status = %d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &dto); err != nil || dto.State != "handled" {
		t.Fatalf("handle DTO = %+v err=%v", dto, err)
	}
	rec = doJSON(t, router, http.MethodPost, "/api/v1/failure-pool/"+item.ID+"/restore", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("restore status = %d body=%s", rec.Code, rec.Body.String())
	}

	// Strict optional body: empty object accepted, unknown fields/null rejected.
	rec = doJSON(t, router, http.MethodPost, "/api/v1/failure-pool/"+item.ID+"/ignore", testAdminKey, map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("empty object action status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, router, http.MethodPost, "/api/v1/failure-pool/"+item.ID+"/restore", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("restore before invalid body status = %d", rec.Code)
	}
	rec = doJSON(t, router, http.MethodPost, "/api/v1/failure-pool/"+item.ID+"/ignore", testAdminKey, map[string]any{"unknown": true})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown body action status = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, router, http.MethodPost, "/api/v1/failure-pool/"+item.ID+"/handle", testAdminKey, "null")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("null body action status = %d body=%s", rec.Code, rec.Body.String())
	}
	if current, err := st.GetFailurePoolItem(context.Background(), item.ID); err != nil || current.State != model.FailurePoolOpen {
		t.Fatalf("invalid actions changed state: %+v err=%v", current, err)
	}

	// Unknown id and resolved conflict.
	if rec := doJSON(t, router, http.MethodPost, "/api/v1/failure-pool/missing/ignore", testAdminKey, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("missing action status = %d body=%s", rec.Code, rec.Body.String())
	}
	finishHTTPRun(t, st, task, model.RunSucceeded, now.Add(5*time.Second), "")
	if rec := doJSON(t, router, http.MethodPost, "/api/v1/failure-pool/"+item.ID+"/ignore", testAdminKey, nil); rec.Code != http.StatusConflict {
		t.Fatalf("resolved action status = %d body=%s", rec.Code, rec.Body.String())
	}
	// Wrong HTTP method / invalid action route.
	if rec := doJSON(t, router, http.MethodPost, "/api/v1/failure-pool/"+item.ID+"/bogus", testAdminKey, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("bogus action status = %d body=%s", rec.Code, rec.Body.String())
	}

	// Session CSRF enforcement.
	_, item2 := seedHTTPFailure(t, st, "csrf-task", nil, "csrf", now.Add(10*time.Second))
	loginRec := doLogin(t, router, testAdminUsername, testAdminPassword)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login status = %d body=%s", loginRec.Code, loginRec.Body.String())
	}
	var login sessionResponse
	if err := json.Unmarshal(loginRec.Body.Bytes(), &login); err != nil {
		t.Fatal(err)
	}
	cookie := loginRec.Result().Cookies()[0]
	if rec := doSession(t, router, http.MethodPost, "/api/v1/failure-pool/"+item2.ID+"/ignore", nil, cookie, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("session missing csrf status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doSession(t, router, http.MethodPost, "/api/v1/failure-pool/"+item2.ID+"/ignore", nil, cookie, login.CSRFToken); rec.Code != http.StatusOK {
		t.Fatalf("session action status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doSession(t, router, http.MethodGet, "/api/v1/failure-pool", nil, cookie, ""); rec.Code != http.StatusOK {
		t.Fatalf("session GET status = %d body=%s", rec.Code, rec.Body.String())
	}
}
