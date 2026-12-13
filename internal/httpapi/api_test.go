package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"tickd/internal/clock"
	"tickd/internal/config"
	"tickd/internal/runstate"
	"tickd/internal/service"
	"tickd/internal/store"
)

const testAdminKey = "01234567890123456789012345678901"
const testOperatorKey = "abcdefghijklmnopqrstuvwxyz123456"

func newTestRouter(t *testing.T) (*gin.Engine, *service.Service) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	st, err := store.Open(context.Background(), t.TempDir()+"/test.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	clk := &clock.Fake{T: now}
	cfg := config.Config{
		AdminKey:         testAdminKey,
		OperatorKey:      testOperatorKey,
		AuthFailureLimit: 10,
		MaxQueue:         100,
		DefaultTimeout:   10 * time.Second,
		MaxTimeout:       60 * time.Second,
		WorkDir:          t.TempDir(),
		LogDir:           t.TempDir(),
	}
	svc := service.New(st, cfg, clk, nil, nil, runstate.New(), nil)
	router := NewRouter(cfg, svc, nil, nil, nil, nil)
	return router, svc
}

func doJSON(t *testing.T, router http.Handler, method, path, key string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("X-API-Key", key)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func taskBody(name string) map[string]any {
	return map[string]any{
		"name": name,
		"type": "shell",
		"schedule": map[string]any{
			"kind": "interval", "interval_seconds": 60, "timezone": "UTC",
		},
		"config":          map[string]any{"command": "true"},
		"timeout_seconds": 5,
	}
}

func TestAuthAndTaskLifecycle(t *testing.T) {
	router, _ := newTestRouter(t)

	if rec := doJSON(t, router, http.MethodGet, "/api/v1/tasks", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d", rec.Code)
	}
	if rec := doJSON(t, router, http.MethodPost, "/api/v1/tasks", testOperatorKey, taskBody("op-create")); rec.Code != http.StatusForbidden {
		t.Fatalf("operator create status = %d", rec.Code)
	}

	rec := doJSON(t, router, http.MethodPost, "/api/v1/tasks", testAdminKey, taskBody("api-task"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d body=%s", rec.Code, rec.Body.String())
	}
	var created taskDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.ID == "" || created.NextRunAt == nil {
		t.Fatalf("created = %+v", created)
	}

	rec = doJSON(t, router, http.MethodPost, "/api/v1/tasks/"+created.ID+"/run", testOperatorKey, nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("trigger status = %d body=%s", rec.Code, rec.Body.String())
	}
	var trigger runIDResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &trigger); err != nil || trigger.RunID == "" {
		t.Fatalf("trigger = %+v err=%v", trigger, err)
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/runs?task_id="+created.ID, testOperatorKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("runs status = %d body=%s", rec.Code, rec.Body.String())
	}
	var runs runListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &runs); err != nil || runs.Total != 1 {
		t.Fatalf("runs = %+v err=%v", runs, err)
	}

	rec = doJSON(t, router, http.MethodPost, "/api/v1/tasks/"+created.ID+"/pause", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("pause status = %d", rec.Code)
	}
	rec = doJSON(t, router, http.MethodPost, "/api/v1/tasks/"+created.ID+"/resume", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("resume status = %d", rec.Code)
	}
	rec = doJSON(t, router, http.MethodDelete, "/api/v1/tasks/"+created.ID, testAdminKey, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete status = %d", rec.Code)
	}
	rec = doJSON(t, router, http.MethodGet, "/api/v1/tasks/"+created.ID, testAdminKey, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("get deleted status = %d", rec.Code)
	}
}

func TestValidationErrors(t *testing.T) {
	router, _ := newTestRouter(t)

	bad := taskBody("bad-cron")
	bad["schedule"] = map[string]any{"kind": "cron", "cron": "nope", "timezone": "UTC"}
	rec := doJSON(t, router, http.MethodPost, "/api/v1/tasks", testAdminKey, bad)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad cron status = %d body=%s", rec.Code, rec.Body.String())
	}

	unknown := taskBody("unknown")
	unknown["typo"] = true
	rec = doJSON(t, router, http.MethodPost, "/api/v1/tasks", testAdminKey, unknown)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestSessionLoginCSRFAndRole(t *testing.T) {
	router, _ := newTestRouter(t)

	rec := doJSON(t, router, http.MethodPost, "/api/v1/session", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("login status = %d body=%s", rec.Code, rec.Body.String())
	}
	var login sessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &login); err != nil {
		t.Fatal(err)
	}
	if login.Role != "admin" || login.CSRFToken == "" {
		t.Fatalf("login = %+v", login)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != sessionCookieName || !cookies[0].HttpOnly ||
		cookies[0].SameSite != http.SameSiteStrictMode || cookies[0].Path != "/" {
		t.Fatalf("cookies = %+v", cookies)
	}
	cookie := cookies[0]

	if rec := doSession(t, router, http.MethodGet, "/api/v1/session", nil, cookie, ""); rec.Code != http.StatusOK {
		t.Fatalf("session info status = %d", rec.Code)
	}
	if rec := doSession(t, router, http.MethodPost, "/api/v1/tasks", taskBody("csrf-missing"), cookie, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("csrf missing status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doSession(t, router, http.MethodPost, "/api/v1/tasks", taskBody("session-task"), cookie, login.CSRFToken); rec.Code != http.StatusCreated {
		t.Fatalf("session create status = %d body=%s", rec.Code, rec.Body.String())
	}

	operatorRec := doJSON(t, router, http.MethodPost, "/api/v1/session", testOperatorKey, nil)
	if operatorRec.Code != http.StatusOK {
		t.Fatalf("operator login status = %d", operatorRec.Code)
	}
	var operatorLogin sessionResponse
	if err := json.Unmarshal(operatorRec.Body.Bytes(), &operatorLogin); err != nil {
		t.Fatal(err)
	}
	operatorCookie := operatorRec.Result().Cookies()[0]
	if rec := doSession(t, router, http.MethodPost, "/api/v1/tasks", taskBody("operator-create"), operatorCookie, operatorLogin.CSRFToken); rec.Code != http.StatusForbidden {
		t.Fatalf("operator create status = %d body=%s", rec.Code, rec.Body.String())
	}

	if rec := doSession(t, router, http.MethodDelete, "/api/v1/session", nil, cookie, login.CSRFToken); rec.Code != http.StatusNoContent {
		t.Fatalf("logout status = %d", rec.Code)
	}
	if rec := doSession(t, router, http.MethodGet, "/api/v1/session", nil, cookie, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("session after logout status = %d", rec.Code)
	}
}

func TestSessionCookieSecureBehindProxy(t *testing.T) {
	router, _ := newTestRouter(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/session", nil)
	req.Header.Set("X-API-Key", testAdminKey)
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("login status = %d body=%s", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].Secure {
		t.Fatalf("cookie should be Secure behind HTTPS proxy: %+v", cookies)
	}
}

func TestAnonymousRequestsDoNotExhaustAuthFailureLimit(t *testing.T) {
	router, _ := newTestRouter(t)
	for i := 0; i < 25; i++ {
		rec := doJSON(t, router, http.MethodGet, "/api/v1/session", "", nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous probe %d status = %d body=%s", i, rec.Code, rec.Body.String())
		}
	}
	for i := 0; i < 10; i++ {
		rec := doJSON(t, router, http.MethodGet, "/api/v1/tasks", "invalid-key", nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("invalid key %d status = %d body=%s", i, rec.Code, rec.Body.String())
		}
	}
	rec := doJSON(t, router, http.MethodGet, "/api/v1/tasks", "invalid-key", nil)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected rate limit after repeated invalid keys, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestUIStaticAndRootRedirect(t *testing.T) {
	router, _ := newTestRouter(t)
	rec := doJSON(t, router, http.MethodGet, "/ui/", "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("ui status = %d type=%s", rec.Code, rec.Header().Get("Content-Type"))
	}
	if !strings.Contains(rec.Body.String(), "tickd") {
		t.Fatal("UI index does not contain brand")
	}
	rec = doJSON(t, router, http.MethodGet, "/", "", nil)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/ui/" {
		t.Fatalf("root redirect = %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec.Header().Get("Content-Security-Policy") == "" {
		t.Fatal("missing content security policy")
	}
}

func doSession(t *testing.T, router http.Handler, method, path string, body any, cookie *http.Cookie, csrf string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func TestHealthAndReady(t *testing.T) {
	router, _ := newTestRouter(t)
	for _, path := range []string{"/healthz", "/readyz"} {
		rec := doJSON(t, router, http.MethodGet, path, "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d body=%s", path, rec.Code, rec.Body.String())
		}
	}
	if rec := doJSON(t, router, http.MethodGet, "/metrics", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated metrics status = %d", rec.Code)
	}
	rec := doJSON(t, router, http.MethodGet, "/api/v1/does-not-exist", testAdminKey, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown route status = %d", rec.Code)
	}
}
