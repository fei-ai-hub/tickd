package httpapi

import (
	"crypto/sha256"
	"crypto/subtle"
	"log/slog"
	"math"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"tickd/internal/metrics"
	"tickd/internal/session"
)

const (
	requestIDKey  = "request_id"
	authScopeKey  = "auth_scope"
	authMethodKey = "auth_method"

	authScopeAdmin    = "admin"
	authScopeOperator = "operator"

	authMethodAPIKey  = "api_key"
	authMethodSession = "session"
)

func requestIDMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		id := uuid.NewString()
		c.Set(requestIDKey, id)
		c.Header("X-Request-ID", id)
		c.Next()
	}
}

func securityHeadersMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("X-Frame-Options", "DENY")
		c.Header("Referrer-Policy", "no-referrer")
		c.Header("Content-Security-Policy",
			"default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; "+
				"connect-src 'self'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'")
		c.Next()
	}
}

func accessLogMiddleware(logger *slog.Logger) gin.HandlerFunc {
	if logger == nil {
		logger = slog.Default()
	}
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		path := c.Request.URL.Path
		if len(path) > 256 {
			path = path[:256] + "..."
		}
		logger.Info("http request",
			"method", c.Request.Method,
			"path", path,
			"status", c.Writer.Status(),
			"latency_ms", time.Since(start).Milliseconds(),
			"client_ip", c.ClientIP(),
			"auth_scope", authScopeFrom(c),
			"request_id", requestIDFrom(c),
		)
	}
}

func authMiddleware(adminKey, operatorKey string, allowOperator bool, sessions *session.Manager, failures *authFailureLimiter, logger *slog.Logger) gin.HandlerFunc {
	if logger == nil {
		logger = slog.Default()
	}
	if adminKey == "" && operatorKey == "" {
		return func(c *gin.Context) {
			respondError(c, http.StatusInternalServerError, "auth_not_configured", "authentication is not configured")
		}
	}
	var adminHash, operatorHash [sha256.Size]byte
	if adminKey != "" {
		adminHash = sha256.Sum256([]byte(adminKey))
	}
	if operatorKey != "" {
		operatorHash = sha256.Sum256([]byte(operatorKey))
	}
	return func(c *gin.Context) {
		clientIP := c.ClientIP()
		now := time.Now()
		provided := apiKeyFromRequest(c)
		credentialSupplied := provided != ""
		if provided != "" {
			providedHash := sha256.Sum256([]byte(provided))
			adminMatch := adminKey != "" && subtle.ConstantTimeCompare(providedHash[:], adminHash[:]) == 1
			operatorMatch := operatorKey != "" && subtle.ConstantTimeCompare(providedHash[:], operatorHash[:]) == 1
			switch {
			case adminMatch:
				failures.reset(clientIP)
				c.Set(authScopeKey, authScopeAdmin)
				c.Set(authMethodKey, authMethodAPIKey)
				c.Next()
				return
			case allowOperator && operatorMatch:
				// Do not reset the admin-failure counter on an operator
				// request; otherwise an operator key could reset admin-key
				// brute-force protection.
				c.Set(authScopeKey, authScopeOperator)
				c.Set(authMethodKey, authMethodAPIKey)
				c.Next()
				return
			case operatorMatch:
				logger.Warn("authorization denied", "client_ip", clientIP, "path", c.Request.URL.Path,
					"request_id", requestIDFrom(c), "reason", "operator key is not allowed on this endpoint")
				respondError(c, http.StatusForbidden, "forbidden", "API key does not have permission for this endpoint")
				return
			}
			// An explicitly supplied API key must be valid; do not silently
			// fall back to a cookie session.
		} else if sessions != nil {
			if cookie, err := c.Cookie(sessionCookieName); err == nil {
				credentialSupplied = true
				if sess, ok := sessions.Get(cookie); ok {
					if !allowOperator && sess.Role != authScopeAdmin {
						respondError(c, http.StatusForbidden, "forbidden", "session does not have permission for this endpoint")
						return
					}
					if sess.MustChangePassword {
						respondError(c, http.StatusForbidden, "password_change_required",
							"password change is required before using this endpoint")
						return
					}
					if !safeMethod(c.Request.Method) {
						token := c.GetHeader("X-CSRF-Token")
						if subtle.ConstantTimeCompare([]byte(token), []byte(sess.CSRF)) != 1 {
							respondError(c, http.StatusForbidden, "csrf_invalid", "invalid CSRF token")
							return
						}
					}
					if sess.Role == authScopeAdmin {
						failures.reset(clientIP)
					}
					c.Set(authScopeKey, sess.Role)
					c.Set(authMethodKey, authMethodSession)
					c.Next()
					return
				}
			}
		}

		if !credentialSupplied {
			// An anonymous request is not a failed credential attempt. This
			// matters for browser clients that probe GET /session before
			// showing the login form.
			respondError(c, http.StatusUnauthorized, "unauthorized", "missing credentials")
			return
		}
		if failures.blocked(clientIP, now) {
			c.Header("Retry-After", strconv.Itoa(failures.retryAfterSeconds()))
			respondError(c, http.StatusTooManyRequests, "rate_limited", "too many failed authentication attempts")
			return
		}
		failures.recordFailure(clientIP, now)
		logger.Warn("authentication failed", "client_ip", clientIP, "path", c.Request.URL.Path,
			"request_id", requestIDFrom(c))
		respondError(c, http.StatusUnauthorized, "unauthorized", "missing or invalid credentials")
	}
}

func safeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	default:
		return false
	}
}

func apiKeyFromRequest(c *gin.Context) string {
	provided := strings.TrimSpace(c.GetHeader("X-API-Key"))
	if provided == "" {
		header := strings.TrimSpace(c.GetHeader("Authorization"))
		if len(header) >= len("Bearer ") && strings.EqualFold(header[:len("Bearer ")], "Bearer ") {
			provided = strings.TrimSpace(header[len("Bearer "):])
		}
	}
	return provided
}

func bodyLimitMiddleware(maxBytes int64) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBytes)
		c.Next()
	}
}

func requestIDFrom(c *gin.Context) string {
	value, ok := c.Get(requestIDKey)
	if !ok {
		return ""
	}
	id, _ := value.(string)
	return id
}

func authScopeFrom(c *gin.Context) string {
	value, ok := c.Get(authScopeKey)
	if !ok {
		return "anonymous"
	}
	scope, _ := value.(string)
	return scope
}

func authMethodFrom(c *gin.Context) string {
	value, ok := c.Get(authMethodKey)
	if !ok {
		return ""
	}
	method, _ := value.(string)
	return method
}

func metricsMiddleware(m *metrics.Metrics) gin.HandlerFunc {
	if m == nil {
		return func(c *gin.Context) { c.Next() }
	}
	return func(c *gin.Context) {
		c.Next()
		path := c.FullPath()
		if path == "" {
			return
		}
		method := c.Request.Method
		switch method {
		case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch,
			http.MethodDelete, http.MethodHead, http.MethodOptions:
		default:
			method = "other"
		}
		m.HTTPRequests.WithLabelValues(method, path, strconv.Itoa(c.Writer.Status())).Inc()
	}
}

func recoveryMiddleware(logger *slog.Logger) gin.HandlerFunc {
	if logger == nil {
		logger = slog.Default()
	}
	return gin.CustomRecovery(func(c *gin.Context, recovered any) {
		logger.Error("panic recovered", "request_id", requestIDFrom(c), "panic", recovered,
			"stack", string(debug.Stack()))
		respondError(c, http.StatusInternalServerError, "internal", "internal server error")
	})
}

const (
	authFailureWindow      = time.Minute
	authFailureSweepPeriod = time.Minute
	rateLimitSweepInterval = time.Minute
	rateLimitIdleTTL       = 10 * time.Minute
)

type authFailureLimiter struct {
	mu      sync.Mutex
	entries map[string]*authFailureEntry
	limit   int
	window  time.Duration
	sweptAt time.Time
}

type authFailureEntry struct {
	count       int
	windowStart time.Time
}

func newAuthFailureLimiter(limit int) *authFailureLimiter {
	if limit <= 0 {
		return nil
	}
	return &authFailureLimiter{entries: make(map[string]*authFailureEntry), limit: limit, window: authFailureWindow}
}

func (l *authFailureLimiter) blocked(key string, now time.Time) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sweep(now)
	entry, ok := l.entries[key]
	if !ok {
		return false
	}
	if now.Sub(entry.windowStart) >= l.window {
		delete(l.entries, key)
		return false
	}
	return entry.count >= l.limit
}

func (l *authFailureLimiter) recordFailure(key string, now time.Time) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sweep(now)
	entry, ok := l.entries[key]
	if !ok || now.Sub(entry.windowStart) >= l.window {
		if !ok && len(l.entries) >= 10000 {
			for oldKey := range l.entries {
				delete(l.entries, oldKey)
				break
			}
		}
		l.entries[key] = &authFailureEntry{count: 1, windowStart: now}
		return
	}
	entry.count++
}

func (l *authFailureLimiter) reset(key string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, key)
}

func (l *authFailureLimiter) retryAfterSeconds() int {
	if l == nil {
		return 0
	}
	return int(l.window / time.Second)
}

func (l *authFailureLimiter) sweep(now time.Time) {
	if !l.sweptAt.IsZero() && now.Sub(l.sweptAt) < authFailureSweepPeriod {
		return
	}
	for key, entry := range l.entries {
		if now.Sub(entry.windowStart) >= l.window {
			delete(l.entries, key)
		}
	}
	l.sweptAt = now
}

type rateLimiter struct {
	mu      sync.Mutex
	buckets map[string]*rateBucket
	rps     float64
	burst   float64
	sweptAt time.Time
}

type rateBucket struct {
	tokens float64
	last   time.Time
}

func newRateLimiter(rps float64, burst int) *rateLimiter {
	return &rateLimiter{buckets: make(map[string]*rateBucket), rps: rps, burst: float64(burst)}
}

func (l *rateLimiter) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sweptAt.IsZero() || now.Sub(l.sweptAt) >= rateLimitSweepInterval {
		for bucketKey, bucket := range l.buckets {
			if now.Sub(bucket.last) >= rateLimitIdleTTL {
				delete(l.buckets, bucketKey)
			}
		}
		l.sweptAt = now
	}
	bucket, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= 10000 {
			for oldKey := range l.buckets {
				delete(l.buckets, oldKey)
				break
			}
		}
		bucket = &rateBucket{tokens: l.burst, last: now}
		l.buckets[key] = bucket
	} else {
		elapsed := now.Sub(bucket.last).Seconds()
		if elapsed > 0 {
			bucket.tokens = math.Min(l.burst, bucket.tokens+elapsed*l.rps)
			bucket.last = now
		}
	}
	if bucket.tokens < 1 {
		return false
	}
	bucket.tokens--
	return true
}

func (l *rateLimiter) retryAfterSeconds() int {
	seconds := int(math.Ceil(1 / l.rps))
	if seconds < 1 {
		return 1
	}
	return seconds
}

func rateLimitMiddleware(rps float64, burst int) gin.HandlerFunc {
	if rps <= 0 || burst <= 0 {
		return func(c *gin.Context) { c.Next() }
	}
	limiter := newRateLimiter(rps, burst)
	return func(c *gin.Context) {
		if !limiter.allow(c.ClientIP(), time.Now()) {
			c.Header("Retry-After", strconv.Itoa(limiter.retryAfterSeconds()))
			respondError(c, http.StatusTooManyRequests, "rate_limited", "too many requests")
			return
		}
		c.Next()
	}
}
