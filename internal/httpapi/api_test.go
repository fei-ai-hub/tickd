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
	"golang.org/x/crypto/bcrypt"

	"tickd/internal/auth"
	"tickd/internal/clock"
	"tickd/internal/config"
	"tickd/internal/model"
	"tickd/internal/runstate"
	"tickd/internal/service"
	"tickd/internal/store"
)

const testAdminKey = "01234567890123456789012345678901"
const testOperatorKey = "abcdefghijklmnopqrstuvwxyz123456"
const testAdminUsername = "admin"
const testAdminPassword = "test-admin-password"
const testOperatorUsername = "operator"
const testOperatorPassword = "test-operator-password"

func newTestRouter(t *testing.T, opts ...func(*config.Config)) (*gin.Engine, *service.Service) {
	return newTestRouterWithPasswordChange(t, false, opts...)
}

func newTestRouterWithStore(t *testing.T, opts ...func(*config.Config)) (*gin.Engine, *service.Service, *store.SQLiteStore) {
	return newTestRouterWithPasswordChangeStore(t, false, opts...)
}

// newTestRouterWithPasswordChange builds a router with pre-provisioned users.
// When mustChange is true the accounts are flagged like a fresh bootstrap
// credential, so the first request beyond the session endpoints is rejected.
func newTestRouterWithPasswordChange(t *testing.T, mustChange bool, opts ...func(*config.Config)) (*gin.Engine, *service.Service) {
	router, svc, _ := newTestRouterWithPasswordChangeStore(t, mustChange, opts...)
	return router, svc
}

func newTestRouterWithPasswordChangeStore(t *testing.T, mustChange bool, opts ...func(*config.Config)) (*gin.Engine, *service.Service, *store.SQLiteStore) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	st, err := store.Open(context.Background(), t.TempDir()+"/test.db", []byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	clk := &clock.Fake{T: now}
	adminPasswordHash, err := bcrypt.GenerateFromPassword([]byte(testAdminPassword), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	operatorPasswordHash, err := bcrypt.GenerateFromPassword([]byte(testOperatorPassword), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		AdminKey:             testAdminKey,
		OperatorKey:          testOperatorKey,
		AdminUsername:        testAdminUsername,
		AdminPasswordHash:    adminPasswordHash,
		OperatorUsername:     testOperatorUsername,
		OperatorPasswordHash: operatorPasswordHash,
		AuthFailureLimit:     10,
		MaxQueue:             100,
		DefaultTimeout:       10 * time.Second,
		MaxTimeout:           60 * time.Second,
		WorkDir:              t.TempDir(),
		LogDir:               t.TempDir(),
		CheckinDir:           t.TempDir(),
	}
	for _, opt := range opts {
		opt(&cfg)
	}
	for _, user := range []model.User{
		{
			Role: auth.RoleAdmin, Username: cfg.AdminUsername,
			PasswordHash: cfg.AdminPasswordHash, MustChangePassword: mustChange,
			BootstrapHash: "test-bootstrap", PasswordUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
		},
		{
			Role: auth.RoleOperator, Username: cfg.OperatorUsername,
			PasswordHash: cfg.OperatorPasswordHash, MustChangePassword: mustChange,
			BootstrapHash: "test-bootstrap", PasswordUpdatedAt: now, CreatedAt: now, UpdatedAt: now,
		},
	} {
		if len(user.PasswordHash) == 0 {
			continue
		}
		if err := st.SaveUser(context.Background(), &user); err != nil {
			t.Fatal(err)
		}
	}
	credentials := auth.NewManager(st, clk)
	svc := service.New(st, cfg, clk, nil, nil, runstate.New(), nil)
	router := NewRouter(cfg, svc, credentials, nil, nil, nil, nil)
	return router, svc, st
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

func TestTaskListOmitsConfigAndOperatorConfigIsRedacted(t *testing.T) {
	router, _ := newTestRouter(t)

	shellBody := taskBody("cfg-shell")
	shellBody["config"] = map[string]any{
		"command": "echo hi",
		"env":     map[string]any{"API_TOKEN": "shell-secret"},
	}
	rec := doJSON(t, router, http.MethodPost, "/api/v1/tasks", testAdminKey, shellBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create shell status = %d body=%s", rec.Code, rec.Body.String())
	}
	var shellTask taskDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &shellTask); err != nil {
		t.Fatal(err)
	}

	httpBody := map[string]any{
		"name": "cfg-http",
		"type": "http",
		"schedule": map[string]any{
			"kind": "interval", "interval_seconds": 60, "timezone": "UTC",
		},
		"config": map[string]any{
			"method": "POST",
			"url":    "https://example.com/path?api_key=url-secret#fragment",
			"body":   "payload=body-secret",
			"headers": map[string]any{
				"Authorization": "Bearer http-secret",
				"X-Trace":       "visible",
			},
		},
		"timeout_seconds": 5,
	}
	rec = doJSON(t, router, http.MethodPost, "/api/v1/tasks", testAdminKey, httpBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create http status = %d body=%s", rec.Code, rec.Body.String())
	}
	var httpTask taskDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &httpTask); err != nil {
		t.Fatal(err)
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/tasks?page_size=10", testAdminKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d", rec.Code)
	}
	var list struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 2 {
		t.Fatalf("list items = %d, want 2", len(list.Items))
	}
	for _, item := range list.Items {
		if _, ok := item["config"]; ok {
			t.Fatalf("list item %v must not include config", item["id"])
		}
		if item["name"] == "" {
			t.Fatal("list item is missing name")
		}
	}

	adminDetail := func(id string) map[string]any {
		rec := doJSON(t, router, http.MethodGet, "/api/v1/tasks/"+id, testAdminKey, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("admin detail status = %d", rec.Code)
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body
	}
	operatorDetail := func(id string) map[string]any {
		rec := doJSON(t, router, http.MethodGet, "/api/v1/tasks/"+id, testOperatorKey, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("operator detail status = %d", rec.Code)
		}
		var body map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body
	}
	configOf := func(body map[string]any) map[string]any {
		config, ok := body["config"].(map[string]any)
		if !ok {
			t.Fatalf("missing config in %v", body)
		}
		return config
	}

	adminShell := configOf(adminDetail(shellTask.ID))
	if got := adminShell["env"].(map[string]any)["API_TOKEN"]; got != "shell-secret" {
		t.Fatalf("admin shell env = %v", got)
	}
	operatorShell := configOf(operatorDetail(shellTask.ID))
	if got := operatorShell["env"].(map[string]any)["API_TOKEN"]; got != "***" {
		t.Fatalf("operator shell env = %v, want masked", got)
	}
	if got := operatorShell["command"]; got != "***" {
		t.Fatalf("operator shell command = %v, want masked", got)
	}

	adminHTTP := configOf(adminDetail(httpTask.ID))
	adminHeaders := adminHTTP["headers"].(map[string]any)
	if adminHeaders["Authorization"] != "Bearer http-secret" || adminHeaders["X-Trace"] != "visible" {
		t.Fatalf("admin http headers = %v", adminHeaders)
	}
	operatorHTTP := configOf(operatorDetail(httpTask.ID))
	operatorHeaders := operatorHTTP["headers"].(map[string]any)
	if operatorHeaders["Authorization"] != "***" {
		t.Fatalf("operator Authorization = %v, want masked", operatorHeaders["Authorization"])
	}
	if operatorHeaders["X-Trace"] != "visible" {
		t.Fatalf("operator X-Trace = %v, want visible", operatorHeaders["X-Trace"])
	}
	if got := operatorHTTP["url"]; got != "https://example.com/path" {
		t.Fatalf("operator url = %v, want query and fragment removed", got)
	}
	if got := operatorHTTP["body"]; got != "***" {
		t.Fatalf("operator body = %v, want masked", got)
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

	rec = doJSON(t, router, http.MethodGet, "/api/v1/tasks?page=1000001", testAdminKey, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("oversized page status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestSessionLoginCSRFAndRole(t *testing.T) {
	router, _ := newTestRouter(t)

	rec := doLogin(t, router, testAdminUsername, testAdminPassword)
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

	operatorRec := doLogin(t, router, testOperatorUsername, testOperatorPassword)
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

	if rec := doSession(t, router, http.MethodDelete, "/api/v1/session", nil, cookie, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("logout without CSRF status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doSession(t, router, http.MethodDelete, "/api/v1/session", nil, cookie, login.CSRFToken); rec.Code != http.StatusNoContent {
		t.Fatalf("logout status = %d", rec.Code)
	}
	if rec := doSession(t, router, http.MethodGet, "/api/v1/session", nil, cookie, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("session after logout status = %d", rec.Code)
	}
}

func TestPasswordLoginRequiresJSONContentType(t *testing.T) {
	router, _ := newTestRouter(t)
	body := `{"username":"` + testAdminUsername + `","password":"` + testAdminPassword + `"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/session", strings.NewReader(body))
	req.Header.Set("Content-Type", "text/plain")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("status = %d, want %d body=%s", rec.Code, http.StatusUnsupportedMediaType, rec.Body.String())
	}
	if cookies := rec.Result().Cookies(); len(cookies) != 0 {
		t.Fatalf("login CSRF attempt must not issue a session cookie: %+v", cookies)
	}
}

func TestPasswordLoginRejectsTrailingJSON(t *testing.T) {
	router, _ := newTestRouter(t)
	body := `{"username":"` + testAdminUsername + `","password":"` + testAdminPassword + `"} {}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/session", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d body=%s", rec.Code, http.StatusBadRequest, rec.Body.String())
	}
	if cookies := rec.Result().Cookies(); len(cookies) != 0 {
		t.Fatalf("trailing JSON must not issue a session cookie: %+v", cookies)
	}
}

func TestSessionCookieSecureBehindProxy(t *testing.T) {
	router, _ := newTestRouter(t, func(cfg *config.Config) {
		cfg.TrustedProxies = []string{"127.0.0.1"}
	})
	req := newLoginRequest(t, testAdminUsername, testAdminPassword)
	req.RemoteAddr = "127.0.0.1:12345"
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

func TestSessionCookieIgnoresForwardedProtoFromUntrustedPeer(t *testing.T) {
	router, _ := newTestRouter(t, func(cfg *config.Config) {
		cfg.TrustedProxies = []string{"127.0.0.1"}
	})
	req := newLoginRequest(t, testAdminUsername, testAdminPassword)
	req.RemoteAddr = "192.0.2.10:12345"
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("login status = %d body=%s", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Secure {
		t.Fatalf("untrusted peer must not control Secure: %+v", cookies)
	}
}

func TestSessionCookieIgnoresForwardedProtoWithoutTrustedProxy(t *testing.T) {
	router, _ := newTestRouter(t)
	req := newLoginRequest(t, testAdminUsername, testAdminPassword)
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("login status = %d body=%s", rec.Code, rec.Body.String())
	}
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Secure {
		t.Fatalf("untrusted X-Forwarded-Proto must not set Secure: %+v", cookies)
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

func newLoginRequest(t *testing.T, username, password string) *http.Request {
	t.Helper()
	body, err := json.Marshal(map[string]string{"username": username, "password": password})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/session", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func doLogin(t *testing.T, router http.Handler, username, password string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, newLoginRequest(t, username, password))
	return rec
}

func TestPasswordLoginRejectsBadCredentialsAndRateLimits(t *testing.T) {
	router, _ := newTestRouter(t)

	for _, tc := range []struct {
		name     string
		username string
		password string
	}{
		{name: "wrong password", username: testAdminUsername, password: "wrong-password"},
		{name: "unknown user", username: "nobody", password: testAdminPassword},
		{name: "overlong password", username: testAdminUsername, password: strings.Repeat("a", 73)},
	} {
		rec := doLogin(t, router, tc.username, tc.password)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s status = %d body=%s", tc.name, rec.Code, rec.Body.String())
		}
	}

	// The limiter is shared with API-key authentication. Keep failing until
	// the per-IP bucket is exhausted, then expect 429.
	for i := 0; i < 10; i++ {
		rec := doLogin(t, router, testAdminUsername, "wrong-password")
		if rec.Code == http.StatusTooManyRequests {
			return
		}
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("failure %d status = %d body=%s", i, rec.Code, rec.Body.String())
		}
	}
	t.Fatal("expected login failures to be rate limited")
}

func TestPasswordLoginNotConfigured(t *testing.T) {
	router, _ := newTestRouter(t, func(cfg *config.Config) {
		cfg.AdminPasswordHash = nil
		cfg.OperatorPasswordHash = nil
	})
	rec := doLogin(t, router, testAdminUsername, testAdminPassword)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestForcedPasswordChangeOnFirstLogin(t *testing.T) {
	router, _ := newTestRouterWithPasswordChange(t, true)

	rec := doLogin(t, router, testAdminUsername, testAdminPassword)
	if rec.Code != http.StatusOK {
		t.Fatalf("login status = %d body=%s", rec.Code, rec.Body.String())
	}
	var login sessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &login); err != nil {
		t.Fatal(err)
	}
	if !login.MustChangePassword {
		t.Fatalf("fresh credential must require a password change: %+v", login)
	}
	if login.Username != testAdminUsername {
		t.Fatalf("username = %q", login.Username)
	}
	cookie := rec.Result().Cookies()[0]

	rec = doSession(t, router, http.MethodGet, "/api/v1/tasks", nil, cookie, "")
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "password_change_required") {
		t.Fatalf("task access before password change = %d body=%s", rec.Code, rec.Body.String())
	}

	change := func(body any, csrf string) *httptest.ResponseRecorder {
		return doSession(t, router, http.MethodPost, "/api/v1/session/password", body, cookie, csrf)
	}
	if rec := change(map[string]string{
		"current_password": testAdminPassword, "new_password": "another-strong-password",
	}, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("password change without CSRF = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := change(map[string]string{
		"current_password": "wrong-password", "new_password": "another-strong-password",
	}, login.CSRFToken); rec.Code != http.StatusBadRequest {
		t.Fatalf("wrong current password = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := change(map[string]string{
		"current_password": testAdminPassword, "new_password": "short",
	}, login.CSRFToken); rec.Code != http.StatusBadRequest {
		t.Fatalf("short new password = %d body=%s", rec.Code, rec.Body.String())
	}

	newPassword := "new-admin-password-123"
	rec = change(map[string]string{
		"current_password": testAdminPassword, "new_password": newPassword,
	}, login.CSRFToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("password change = %d body=%s", rec.Code, rec.Body.String())
	}
	var changed sessionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &changed); err != nil {
		t.Fatal(err)
	}
	if changed.MustChangePassword || changed.CSRFToken == "" || changed.Username != testAdminUsername {
		t.Fatalf("changed session = %+v", changed)
	}
	newCookie := rec.Result().Cookies()[0]
	if newCookie.Value == cookie.Value {
		t.Fatal("password change must issue a new session")
	}

	if rec := doSession(t, router, http.MethodGet, "/api/v1/session", nil, cookie, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("old session after password change = %d", rec.Code)
	}
	if rec := doSession(t, router, http.MethodGet, "/api/v1/tasks", nil, newCookie, ""); rec.Code != http.StatusOK {
		t.Fatalf("task access after password change = %d body=%s", rec.Code, rec.Body.String())
	}

	if rec := doLogin(t, router, testAdminUsername, testAdminPassword); rec.Code != http.StatusUnauthorized {
		t.Fatalf("old password login = %d body=%s", rec.Code, rec.Body.String())
	}
	rec = doLogin(t, router, testAdminUsername, newPassword)
	if rec.Code != http.StatusOK {
		t.Fatalf("new password login = %d body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &login); err != nil {
		t.Fatal(err)
	}
	if login.MustChangePassword {
		t.Fatal("password change must not be required again")
	}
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

func TestUpdateTriggerRunLogAndCancelEndpoints(t *testing.T) {
	router, _ := newTestRouter(t)

	rec := doJSON(t, router, http.MethodPost, "/api/v1/tasks", testAdminKey, taskBody("endpoint-task"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d body=%s", rec.Code, rec.Body.String())
	}
	var task taskDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &task); err != nil {
		t.Fatal(err)
	}

	rec = doJSON(t, router, http.MethodPatch, "/api/v1/tasks/"+task.ID, testAdminKey,
		map[string]any{"description": "updated"})
	if rec.Code != http.StatusOK {
		t.Fatalf("patch status = %d body=%s", rec.Code, rec.Body.String())
	}
	var updated taskDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &updated); err != nil {
		t.Fatal(err)
	}
	if updated.Description != "updated" {
		t.Fatalf("description = %q", updated.Description)
	}
	if len(updated.Config) == 0 {
		t.Fatal("admin update response must include config")
	}

	rec = doJSON(t, router, http.MethodPost, "/api/v1/tasks/"+task.ID+"/run", testOperatorKey, nil)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("trigger status = %d body=%s", rec.Code, rec.Body.String())
	}
	var triggered runIDResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &triggered); err != nil {
		t.Fatal(err)
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/runs/"+triggered.RunID, testOperatorKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get run status = %d body=%s", rec.Code, rec.Body.String())
	}
	var run runDTO
	if err := json.Unmarshal(rec.Body.Bytes(), &run); err != nil {
		t.Fatal(err)
	}
	if run.Status != "queued" {
		t.Fatalf("run status = %q", run.Status)
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/runs/"+triggered.RunID+"/log", testOperatorKey, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing log status = %d body=%s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, router, http.MethodPost, "/api/v1/runs/"+triggered.RunID+"/cancel", testOperatorKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel queued status = %d body=%s", rec.Code, rec.Body.String())
	}
	if body := rec.Body.String(); !strings.Contains(body, `"status":"canceled"`) {
		t.Fatalf("cancel body = %s", body)
	}

	rec = doJSON(t, router, http.MethodGet, "/api/v1/runs/"+triggered.RunID, testOperatorKey, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get canceled run status = %d", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &run); err != nil {
		t.Fatal(err)
	}
	if run.Status != "canceled" {
		t.Fatalf("run status after cancel = %q", run.Status)
	}
}
