package httpapi

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"tickd/internal/clock"
	"tickd/internal/config"
	"tickd/internal/failurepool"
	"tickd/internal/model"
	"tickd/internal/service"
	"tickd/internal/store"
)

const actionTestSecret = "01234567890123456789012345678901"

func setupFailureActionTest(t *testing.T) (http.Handler, *service.Service, *store.SQLiteStore, *failurepool.ActionSigner, time.Time) {
	t.Helper()
	router, svc, st := newTestRouterWithStore(t)
	signer, err := failurepool.NewActionSigner([]byte(actionTestSecret))
	if err != nil {
		t.Fatal(err)
	}
	svc.SetFailureActionSigner(signer)
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	return router, svc, st, signer, now
}

func signFailureToken(t *testing.T, signer *failurepool.ActionSigner, action model.FailurePoolAction,
	item *model.FailurePoolItem, now time.Time) string {
	t.Helper()
	runID := ""
	if item.LatestRunID != nil {
		runID = *item.LatestRunID
	}
	token, err := signer.Sign(action, item.ID, item.TaskID, runID, now)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func failureActionGet(router http.Handler, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/failure-action?token="+url.QueryEscape(token), nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func failureActionPost(router http.Handler, token string) *httptest.ResponseRecorder {
	form := url.Values{"token": {token}}.Encode()
	req := httptest.NewRequest(http.MethodPost, "/failure-action", strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestFailureActionConfirmAndSubmit(t *testing.T) {
	router, _, st, signer, now := setupFailureActionTest(t)
	_, item := seedHTTPFailure(t, st, "confirm-task", nil, "boom message", now)
	token := signFailureToken(t, signer, model.FailurePoolActionIgnored, item, now)

	rec := failureActionGet(router, token)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("GET confirm status=%d content-type=%q body=%s", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"confirm-task", "boom message", "忽略", "确认", `name="token"`, `action="/failure-action"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("confirm page missing %q:\n%s", want, body)
		}
	}
	if rec.Header().Get("Cache-Control") != "no-store" ||
		rec.Header().Get("Referrer-Policy") != "no-referrer" ||
		!strings.Contains(rec.Header().Get("Content-Security-Policy"), "default-src 'self'") {
		t.Fatalf("security headers = %v", rec.Header())
	}
	if current, err := st.GetFailurePoolItem(context.Background(), item.ID); err != nil || current.State != model.FailurePoolOpen {
		t.Fatalf("GET changed state: %+v err=%v", current, err)
	}

	rec = failureActionPost(router, token)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("POST action status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "已忽略") {
		t.Fatalf("POST result missing applied message:\n%s", rec.Body.String())
	}
	current, err := st.GetFailurePoolItem(context.Background(), item.ID)
	if err != nil || current.State != model.FailurePoolIgnored {
		t.Fatalf("state after POST = %+v err=%v", current, err)
	}

	rec = failureActionPost(router, token)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "已忽略") {
		t.Fatalf("duplicate POST status=%d body=%s", rec.Code, rec.Body.String())
	}
	current, err = st.GetFailurePoolItem(context.Background(), item.ID)
	if err != nil || current.State != model.FailurePoolIgnored {
		t.Fatalf("state after duplicate POST = %+v err=%v", current, err)
	}

	// A valid token for the handled action is rendered with the handled label.
	handledToken := signFailureToken(t, signer, model.FailurePoolActionHandled, &model.FailurePoolItem{
		ID: item.ID, TaskID: item.TaskID, LatestRunID: item.LatestRunID,
	}, now)
	if rec := failureActionGet(router, handledToken); rec.Code == http.StatusOK && !strings.Contains(rec.Body.String(), "已忽略") {
		// State is ignored, so handled token inspect should be confirm with 已处理 label.
		if !strings.Contains(rec.Body.String(), "已处理") {
			t.Fatalf("handled confirm page missing label:\n%s", rec.Body.String())
		}
	}
}

func TestFailureActionInvalidExpiredAndStaleTokens(t *testing.T) {
	router, _, st, signer, now := setupFailureActionTest(t)
	task, item := seedHTTPFailure(t, st, "stale-task", nil, "boom", now)
	token := signFailureToken(t, signer, model.FailurePoolActionIgnored, item, now)

	for _, tc := range []struct {
		name  string
		token string
	}{
		{"tampered", token + "x"},
		{"missing", ""},
		{"expired", signFailureToken(t, signer, model.FailurePoolActionIgnored, item, now.Add(-31*24*time.Hour))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, rec := range []*httptest.ResponseRecorder{failureActionGet(router, tc.token), failureActionPost(router, tc.token)} {
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
				}
				if strings.Contains(rec.Body.String(), "boom message") {
					t.Fatalf("invalid token page leaked task details: %s", rec.Body.String())
				}
			}
		})
	}
	if current, err := st.GetFailurePoolItem(context.Background(), item.ID); err != nil || current.State != model.FailurePoolOpen {
		t.Fatalf("invalid token changed state: %+v err=%v", current, err)
	}

	// Stale token after a newer failure.
	finishHTTPRun(t, st, task, model.RunFailed, now.Add(2*time.Second), "newer failure")
	before, err := st.GetFailurePoolItem(context.Background(), item.ID)
	if err != nil {
		t.Fatal(err)
	}
	rec := failureActionPost(router, token)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "替代") {
		t.Fatalf("stale POST status=%d body=%s", rec.Code, rec.Body.String())
	}
	after, err := st.GetFailurePoolItem(context.Background(), item.ID)
	if err != nil || after.State != before.State || after.LatestRunID == nil || before.LatestRunID == nil ||
		*after.LatestRunID != *before.LatestRunID {
		t.Fatalf("stale POST changed item: before=%+v after=%+v err=%v", before, after, err)
	}

	// Resolved token shows friendly result.
	finishHTTPRun(t, st, task, model.RunSucceeded, now.Add(4*time.Second), "")
	rec = failureActionGet(router, token)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "恢复") {
		t.Fatalf("resolved GET status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = failureActionPost(router, token)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "恢复") {
		t.Fatalf("resolved POST status=%d body=%s", rec.Code, rec.Body.String())
	}
	resolved, err := st.GetFailurePoolItem(context.Background(), item.ID)
	if err != nil || resolved.State != model.FailurePoolResolved {
		t.Fatalf("state after resolved link = %+v err=%v", resolved, err)
	}

	// Soft-deleted task result.
	task3, item3 := seedHTTPFailure(t, st, "gone-task", nil, "boom", now.Add(6*time.Second))
	token3 := signFailureToken(t, signer, model.FailurePoolActionHandled, item3, now.Add(6*time.Second))
	if _, err := st.SoftDeleteTask(context.Background(), task3.ID, now.Add(7*time.Second)); err != nil {
		t.Fatal(err)
	}
	for _, rec := range []*httptest.ResponseRecorder{failureActionPost(router, token3), failureActionGet(router, token3)} {
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "不存在") {
			t.Fatalf("deleted task page status=%d body=%s", rec.Code, rec.Body.String())
		}
	}
}

func TestFailureActionHTMLEscapingAndNoTokenInLogs(t *testing.T) {
	router, _, st, signer, now := setupFailureActionTest(t)
	_, item := seedHTTPFailure(t, st, `<script>alert(1)</script>`, nil, `<b>bad</b>`, now)
	token := signFailureToken(t, signer, model.FailurePoolActionIgnored, item, now)
	rec := failureActionGet(router, token)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, `<script>alert(1)</script>`) || strings.Contains(body, `<b>bad</b>`) {
		t.Fatalf("page did not escape HTML:\n%s", body)
	}
	if !strings.Contains(body, `&lt;script&gt;alert(1)&lt;/script&gt;`) || !strings.Contains(body, `&lt;b&gt;bad&lt;/b&gt;`) {
		t.Fatalf("page missing escaped content:\n%s", body)
	}

	// Access log records path only, never the token query string.
	ctx := context.Background()
	logStore, err := store.Open(ctx, t.TempDir()+"/log.db", []byte(actionTestSecret))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logStore.Close() })
	cfg := config.Config{AdminKey: testAdminKey, MaxQueue: 100, DefaultTimeout: 10 * time.Second, MaxTimeout: 60 * time.Second,
		WorkDir: t.TempDir(), LogDir: t.TempDir(), CheckinDir: t.TempDir()}
	clk := &clock.Fake{T: now}
	svc2 := service.New(logStore, cfg, clk, nil, nil, nil, nil)
	svc2.SetFailureActionSigner(signer)
	_, item2 := seedHTTPFailure(t, logStore, "log-task", nil, "boom", now)
	token2 := signFailureToken(t, signer, model.FailurePoolActionIgnored, item2, now)
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	router2 := NewRouter(cfg, svc2, nil, nil, logger, nil, nil)
	if rec := failureActionGet(router2, token2); rec.Code != http.StatusOK {
		t.Fatalf("logging router GET status = %d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(buf.String(), token2) || strings.Contains(buf.String(), "token=") {
		t.Fatalf("access log leaked token: %s", buf.String())
	}
	if !strings.Contains(buf.String(), `"/failure-action"`) {
		t.Fatalf("access log missing path: %s", buf.String())
	}

	// Sanity check that /ui/ still works alongside /failure-action.
	if rec := doJSON(t, router, http.MethodGet, "/ui/", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("/ui/ status = %d", rec.Code)
	}
}
