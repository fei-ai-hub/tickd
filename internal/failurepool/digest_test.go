package failurepool

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tickd/internal/alert"
	"tickd/internal/clock"
	"tickd/internal/config"
	"tickd/internal/metrics"
	"tickd/internal/model"
	"tickd/internal/snapshot"
	"tickd/internal/store"
)

const digestTestSecret = "01234567890123456789012345678901"

func newDigestTestStore(t *testing.T) *store.SQLiteStore {
	t.Helper()
	st, err := store.Open(context.Background(), t.TempDir()+"/test.db", []byte(digestTestSecret))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func seedDigestFailure(t *testing.T, st *store.SQLiteStore, name, groupID, errMsg string, now time.Time) *model.FailurePoolItem {
	t.Helper()
	ctx := context.Background()
	task := &model.Task{
		ID:                  "task-" + name,
		Name:                name,
		Type:                model.TaskTypeShell,
		Config:              json.RawMessage(`{"command":"true"}`),
		ScheduleKind:        model.ScheduleInterval,
		IntervalSeconds:     3600,
		Timezone:            "UTC",
		Enabled:             true,
		AlertEnabled:        true,
		MisfirePolicy:       model.MisfireSkip,
		ConcurrencyPolicy:   model.ConcurrencyForbid,
		TimeoutSeconds:      5,
		MaxAttempts:         1,
		RetryBackoffSeconds: 1,
		Revision:            1,
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	if groupID != "" {
		task.GroupID = &groupID
	}
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	snap, err := snapshot.Build(task)
	if err != nil {
		t.Fatal(err)
	}
	run := &model.TaskRun{
		ID: "run-" + name, TaskID: task.ID, TaskName: task.Name, TaskType: task.Type,
		Trigger: model.TriggerManual, Attempt: 1, ScheduledAt: now,
		ConfigSnapshot: snap, CreatedAt: now,
	}
	if err := st.CreateManualRun(ctx, run, 0, 1000); err != nil {
		t.Fatal(err)
	}
	claimed, err := st.ClaimNextRun(ctx, now)
	if err != nil || claimed == nil {
		t.Fatalf("claim: %+v err=%v", claimed, err)
	}
	if _, err := st.FinishRun(ctx, claimed.ID, store.RunFinish{
		Status: model.RunFailed, FinishedAt: now.Add(time.Second), Error: errMsg,
	}); err != nil {
		t.Fatal(err)
	}
	item, err := st.GetFailurePoolItemByTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func newDigestWorkerForTest(t *testing.T, st *store.SQLiteStore, alerts *alert.Dispatcher,
	now time.Time, enabled bool, m *metrics.Metrics) (*DigestWorker, *ActionSigner) {
	t.Helper()
	cfg := config.Config{
		FailureDigestEnabled:  enabled,
		PublicURL:             "https://tickd.example.com",
		FailureDigestTime:     "09:00",
		FailureDigestTimezone: "Asia/Shanghai",
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	signer, err := NewActionSigner([]byte(digestTestSecret))
	if err != nil {
		t.Fatal(err)
	}
	clk := &clock.Fake{T: now}
	worker, err := NewDigestWorker(st, cfg, clk, logger, m, alerts, signer)
	if err != nil {
		t.Fatal(err)
	}
	return worker, signer
}

func captureNotifyHub(t *testing.T, status int, response string, handler func(*http.Request)) (*httptest.Server, chan capturedDigestRequest) {
	t.Helper()
	requests := make(chan capturedDigestRequest, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		requests <- capturedDigestRequest{headers: r.Header.Clone(), body: body}
		if handler != nil {
			handler(r)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(response))
	}))
	t.Cleanup(server.Close)
	return server, requests
}

type capturedDigestRequest struct {
	headers http.Header
	body    []byte
}

func configuredAlerts(serverURL string) *alert.Dispatcher {
	d := alert.New(config.Config{}, nil, nil)
	d.ConfigureNotifyHub(&alert.NotifyHubConfig{BaseURL: serverURL, SendKey: "nh_send_test", Timeout: 2 * time.Second})
	return d
}

func TestDigestWorkerDisabledAndBeforeSchedule(t *testing.T) {
	ctx := context.Background()
	st := newDigestTestStore(t)
	now := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	server, requests := captureNotifyHub(t, http.StatusCreated, `{"status":"success"}`, nil)
	worker, _ := newDigestWorkerForTest(t, st, configuredAlerts(server.URL), now, false, nil)

	if err := worker.RunOnce(ctx, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetFailureDigestRun(ctx, "2026-12-26"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("disabled worker digest lookup error = %v, want ErrNotFound", err)
	}
	worker.Start(ctx)
	if !worker.Wait(ctx) {
		t.Fatal("disabled worker did not report stopped")
	}
	select {
	case req := <-requests:
		t.Fatalf("disabled worker sent request: %s", req.body)
	default:
	}

	worker, _ = newDigestWorkerForTest(t, st, configuredAlerts(server.URL), now, true, nil)
	if err := worker.RunOnce(ctx, now.Add(-time.Minute)); err != nil { // 08:59 Asia/Shanghai
		t.Fatal(err)
	}
	if _, err := st.GetFailureDigestRun(ctx, "2026-12-26"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("before-schedule digest lookup error = %v, want ErrNotFound", err)
	}
	select {
	case req := <-requests:
		t.Fatalf("before-schedule worker sent request: %s", req.body)
	default:
	}
}

func TestDigestWorkerSendsDailyDigestOnce(t *testing.T) {
	ctx := context.Background()
	st := newDigestTestStore(t)
	now := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC) // 09:00 Asia/Shanghai
	group := &model.TaskGroup{ID: "group-ops", Name: "运维", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateTaskGroup(ctx, group); err != nil {
		t.Fatal(err)
	}
	item := seedDigestFailure(t, st, "backup", group.ID, "connection\nrefused", now)
	server, requests := captureNotifyHub(t, http.StatusCreated, `{"status":"success"}`, nil)
	worker, signer := newDigestWorkerForTest(t, st, configuredAlerts(server.URL), now, true, nil)

	if err := worker.RunOnce(ctx, now); err != nil {
		t.Fatal(err)
	}
	rec, err := st.GetFailureDigestRun(ctx, "2026-12-26")
	if err != nil || rec.Status != model.FailureDigestSent || rec.TaskCount != 1 {
		t.Fatalf("digest run = %+v err=%v", rec, err)
	}
	var captured capturedDigestRequest
	select {
	case captured = <-requests:
	case <-time.After(2 * time.Second):
		t.Fatal("notify-hub did not receive digest request")
	}
	if got := captured.headers.Get("Idempotency-Key"); got != "tickd-failure-digest-2026-12-26" {
		t.Fatalf("idempotency key = %q", got)
	}
	if got := captured.headers.Get("X-API-Key"); got != "nh_send_test" {
		t.Fatalf("api key = %q", got)
	}
	var notification alert.Notification
	if err := json.Unmarshal(captured.body, &notification); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(notification.Title, "每日异常任务汇总") || !strings.Contains(notification.Title, "1") {
		t.Fatalf("title = %q", notification.Title)
	}
	if notification.Severity != "warning" {
		t.Fatalf("severity = %q", notification.Severity)
	}
	if notification.Metadata["event"] != "failure_digest" ||
		notification.Metadata["digest_date"] != "2026-12-26" ||
		notification.Metadata["task_count"] != float64(1) {
		t.Fatalf("metadata = %#v", notification.Metadata)
	}
	content := notification.Content
	for _, want := range []string{"backup", "运维", "connection refused", "/failure-action?token=", "/ui/?view=failures"} {
		if !strings.Contains(content, want) {
			t.Fatalf("content missing %q:\n%s", want, content)
		}
	}
	tokens := extractActionTokens(content)
	if len(tokens) != 2 {
		t.Fatalf("token count = %d, content:\n%s", len(tokens), content)
	}
	seenActions := map[model.FailurePoolAction]bool{}
	for _, token := range tokens {
		claims, err := signer.Verify(token, now)
		if err != nil {
			t.Fatalf("verify token: %v", err)
		}
		seenActions[claims.Action] = true
		if claims.PoolID != item.ID || claims.TaskID != item.TaskID || claims.RunID != *item.LatestRunID {
			t.Fatalf("claims = %+v, item = %+v", claims, item)
		}
	}
	if !seenActions[model.FailurePoolActionIgnored] || !seenActions[model.FailurePoolActionHandled] {
		t.Fatalf("actions = %#v", seenActions)
	}

	// Second run on the same day must not send another request.
	if err := worker.RunOnce(ctx, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	select {
	case req := <-requests:
		t.Fatalf("same-day digest resent: %s", req.body)
	case <-time.After(100 * time.Millisecond):
	}
}

func extractActionTokens(content string) []string {
	parts := strings.Split(content, "/failure-action?token=")
	if len(parts) <= 1 {
		return nil
	}
	tokens := make([]string, 0, len(parts)-1)
	for _, part := range parts[1:] {
		token := strings.Fields(part)[0]
		tokens = append(tokens, token)
	}
	return tokens
}

func TestDigestWorkerEmptyAndUnconfigured(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)

	t.Run("empty pool is skipped", func(t *testing.T) {
		st := newDigestTestStore(t)
		server, requests := captureNotifyHub(t, http.StatusCreated, `{"status":"success"}`, nil)
		worker, _ := newDigestWorkerForTest(t, st, configuredAlerts(server.URL), now, true, nil)
		if err := worker.RunOnce(ctx, now); err != nil {
			t.Fatal(err)
		}
		rec, err := st.GetFailureDigestRun(ctx, "2026-12-26")
		if err != nil || rec.Status != model.FailureDigestSkipped || rec.TaskCount != 0 {
			t.Fatalf("skip record = %+v err=%v", rec, err)
		}
		// Later failure on the same day still waits for the next day.
		seedDigestFailure(t, st, "late-failure", "", "boom", now)
		if err := worker.RunOnce(ctx, now.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		select {
		case req := <-requests:
			t.Fatalf("unexpected request after skipped date: %s", req.body)
		default:
		}
	})

	t.Run("unconfigured notify-hub records unconfigured", func(t *testing.T) {
		st := newDigestTestStore(t)
		seedDigestFailure(t, st, "unconfigured", "", "boom", now)
		worker, _ := newDigestWorkerForTest(t, st, alert.New(config.Config{}, nil, nil), now, true, nil)
		if err := worker.RunOnce(ctx, now); err != nil {
			t.Fatal(err)
		}
		rec, err := st.GetFailureDigestRun(ctx, "2026-12-26")
		if err != nil || rec.Status != model.FailureDigestUnconfigured {
			t.Fatalf("unconfigured record = %+v err=%v", rec, err)
		}
	})
}

func TestDigestWorkerResumeSendingAndFailure(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)

	t.Run("resumes leftover sending with same idempotency key", func(t *testing.T) {
		st := newDigestTestStore(t)
		seedDigestFailure(t, st, "resume", "", "boom", now)
		created := now.Add(-5 * time.Minute)
		if err := st.SaveFailureDigestRun(ctx, &model.FailureDigestRun{
			DigestDate: "2026-12-26", Status: model.FailureDigestSending, TaskCount: 1,
			CreatedAt: created, UpdatedAt: created,
		}); err != nil {
			t.Fatal(err)
		}
		server, requests := captureNotifyHub(t, http.StatusCreated, `{"status":"success"}`, nil)
		worker, _ := newDigestWorkerForTest(t, st, configuredAlerts(server.URL), now, true, nil)
		if err := worker.RunOnce(ctx, now); err != nil {
			t.Fatal(err)
		}
		req := <-requests
		if got := req.headers.Get("Idempotency-Key"); got != "tickd-failure-digest-2026-12-26" {
			t.Fatalf("idempotency key = %q", got)
		}
		rec, err := st.GetFailureDigestRun(ctx, "2026-12-26")
		if err != nil || rec.Status != model.FailureDigestSent || !rec.CreatedAt.Equal(created) {
			t.Fatalf("resumed record = %+v err=%v", rec, err)
		}
	})

	t.Run("delivery failure recorded and not retried same day", func(t *testing.T) {
		st := newDigestTestStore(t)
		seedDigestFailure(t, st, "failed", "", "boom", now)
		var calls atomic.Int32
		server, _ := captureNotifyHub(t, http.StatusBadRequest, `{"error":"nh_send_test secret body"}`, func(r *http.Request) {
			calls.Add(1)
		})
		worker, _ := newDigestWorkerForTest(t, st, configuredAlerts(server.URL), now, true, nil)
		if err := worker.RunOnce(ctx, now); err != nil {
			t.Fatal(err)
		}
		if calls.Load() != 1 {
			t.Fatalf("delivery calls = %d, want 1", calls.Load())
		}
		rec, err := st.GetFailureDigestRun(ctx, "2026-12-26")
		if err != nil || rec.Status != model.FailureDigestFailed || rec.Error == "" {
			t.Fatalf("failed record = %+v err=%v", rec, err)
		}
		if strings.Contains(rec.Error, "nh_send_test") || strings.Contains(rec.Error, "secret body") {
			t.Fatalf("failed record leaked sensitive content: %q", rec.Error)
		}
		if len([]rune(rec.Error)) > 1024 {
			t.Fatalf("failed error too long: %d", len([]rune(rec.Error)))
		}
		if err := worker.RunOnce(ctx, now.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if calls.Load() != 1 {
			t.Fatalf("failed digest retried same day: calls = %d", calls.Load())
		}
	})
}

func TestDigestWorkerCapsAtTwentyAndSupportsPurgedRun(t *testing.T) {
	ctx := context.Background()
	st := newDigestTestStore(t)
	now := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	var purgedItem *model.FailurePoolItem
	for i := 0; i < 21; i++ {
		name := "task-" + string(rune('a'+i))
		item := seedDigestFailure(t, st, name, "", "boom", now.Add(time.Duration(i)*time.Millisecond))
		if i == 0 {
			purgedItem = item
		}
	}
	// Purge all runs so latest_run_id becomes NULL for every open item.
	if _, err := st.PurgeRuns(ctx, now.Add(48*time.Hour), 1000, 100); err != nil {
		t.Fatal(err)
	}
	server, requests := captureNotifyHub(t, http.StatusCreated, `{"status":"success"}`, nil)
	worker, signer := newDigestWorkerForTest(t, st, configuredAlerts(server.URL), now, true, nil)
	if err := worker.RunOnce(ctx, now); err != nil {
		t.Fatal(err)
	}
	req := <-requests
	var notification alert.Notification
	if err := json.Unmarshal(req.body, &notification); err != nil {
		t.Fatal(err)
	}
	if strings.Count(notification.Content, "/failure-action?token=") != 40 {
		t.Fatalf("action link count = %d, want 40", strings.Count(notification.Content, "/failure-action?token="))
	}
	if !strings.Contains(notification.Content, "还有 1 个") || !strings.Contains(notification.Content, "/ui/?view=failures") {
		t.Fatalf("content missing overflow footer:\n%s", notification.Content)
	}
	tokens := extractActionTokens(notification.Content)
	if len(tokens) != 40 {
		t.Fatalf("tokens = %d", len(tokens))
	}
	// All runs were purged, so tokens must carry empty run_id and verify.
	claims, err := signer.Verify(tokens[0], now)
	if err != nil {
		t.Fatal(err)
	}
	if claims.RunID != "" || claims.PoolID == "" {
		t.Fatalf("purged claims = %+v", claims)
	}
	purgedNow, err := st.GetFailurePoolItem(ctx, purgedItem.ID)
	if err != nil || purgedNow.LatestRunID != nil {
		t.Fatalf("purged item = %+v err=%v", purgedNow, err)
	}
}

func TestMetricsExposeFailurePoolMetrics(t *testing.T) {
	st := newDigestTestStore(t)
	now := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	seedDigestFailure(t, st, "metric-task", "", "boom", now)
	m := metrics.New(st, nil)
	m.ObserveFailurePoolAction("ignored", "web_ui")
	m.ObserveFailureDigestResult("sent")

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	m.Handler().ServeHTTP(rec, req)
	body := rec.Body.String()
	for _, want := range []string{
		"tickd_failure_pool_open 1",
		`tickd_failure_pool_actions_total{action="ignored",source="web_ui"} 1`,
		`tickd_failure_digest_total{result="sent"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics missing %q:\n%s", want, body)
		}
	}
}
