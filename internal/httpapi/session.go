package httpapi

import (
	"crypto/subtle"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"tickd/internal/auth"
	"tickd/internal/config"
	"tickd/internal/session"
)

const sessionCookieName = "tickd_session"

type sessionResponse struct {
	Role               string `json:"role"`
	Username           string `json:"username"`
	CSRFToken          string `json:"csrf_token"`
	ExpiresAt          string `json:"expires_at"`
	MustChangePassword bool   `json:"must_change_password"`
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type changePasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

func (h *Handlers) login(c *gin.Context) {
	if h.sessions == nil || h.credentials == nil {
		respondError(c, http.StatusInternalServerError, "session_unavailable", "session manager is unavailable")
		return
	}
	hasUsers, err := h.credentials.HasUsers(c.Request.Context())
	if err != nil {
		h.logger.Error("check password login", "error", err)
		respondError(c, http.StatusInternalServerError, "internal", "could not verify credentials")
		return
	}
	if !hasUsers {
		respondError(c, http.StatusServiceUnavailable, "auth_not_configured", "password login is not configured")
		return
	}

	if !isJSONContentType(c.GetHeader("Content-Type")) {
		respondError(c, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json")
		return
	}
	var req loginRequest
	if err := bindJSON(c, &req); err != nil {
		h.fail(c, err)
		return
	}
	username := strings.TrimSpace(req.Username)
	if username == "" || req.Password == "" {
		respondError(c, http.StatusBadRequest, "invalid_request", "username and password are required")
		return
	}
	if len(username) > 64 {
		respondError(c, http.StatusBadRequest, "invalid_request", "username is too long")
		return
	}

	clientIP := c.ClientIP()
	now := time.Now()
	if h.authFailures.blocked(clientIP, now) {
		c.Header("Retry-After", strconv.Itoa(h.authFailures.retryAfterSeconds()))
		respondError(c, http.StatusTooManyRequests, "rate_limited", "too many failed authentication attempts")
		return
	}
	// Reject over-long passwords before bcrypt: a huge attacker-controlled key
	// would otherwise be expanded by Blowfish and waste CPU.
	if len(req.Password) > config.MaxPasswordLength {
		h.authFailures.recordFailure(clientIP, now)
		respondError(c, http.StatusUnauthorized, "unauthorized", "invalid username or password")
		return
	}

	user, err := h.credentials.Authenticate(c.Request.Context(), username, req.Password)
	if err != nil {
		if errors.Is(err, auth.ErrInvalidCredentials) {
			h.authFailures.recordFailure(clientIP, now)
			h.logger.Warn("authentication failed",
				"client_ip", clientIP,
				"path", c.Request.URL.Path,
				"request_id", requestIDFrom(c))
			respondError(c, http.StatusUnauthorized, "unauthorized", "invalid username or password")
			return
		}
		h.logger.Error("authenticate password", "error", err)
		respondError(c, http.StatusInternalServerError, "internal", "could not verify credentials")
		return
	}
	// Do not let a successful operator login reset the admin failure counter;
	// otherwise an operator credential could be used to clear admin
	// brute-force protection for the same IP.
	if user.Role == auth.RoleAdmin {
		h.authFailures.reset(clientIP)
	}

	sess, err := h.sessions.Create(user.Role, user.Username, user.MustChangePassword)
	if err != nil {
		h.logger.Error("create session", "error", err)
		respondError(c, http.StatusInternalServerError, "internal", "could not create session")
		return
	}
	h.setSessionCookie(c, sess)
	c.JSON(http.StatusOK, sessionToResponse(sess))
}

func (h *Handlers) sessionInfo(c *gin.Context) {
	sess, ok := h.currentSession(c)
	if !ok {
		h.clearSessionCookie(c)
		respondError(c, http.StatusUnauthorized, "unauthorized", "no active session")
		return
	}
	c.JSON(http.StatusOK, sessionToResponse(sess))
}

// changePassword lets an authenticated browser user replace their password. A
// session flagged as requiring a password change can only call this endpoint
// (plus session info/logout) until the change succeeds.
func (h *Handlers) changePassword(c *gin.Context) {
	if h.sessions == nil || h.credentials == nil {
		respondError(c, http.StatusInternalServerError, "session_unavailable", "session manager is unavailable")
		return
	}
	sess, ok := h.currentSession(c)
	if !ok {
		h.clearSessionCookie(c)
		respondError(c, http.StatusUnauthorized, "unauthorized", "no active session")
		return
	}
	token := c.GetHeader("X-CSRF-Token")
	if subtle.ConstantTimeCompare([]byte(token), []byte(sess.CSRF)) != 1 {
		respondError(c, http.StatusForbidden, "csrf_invalid", "invalid CSRF token")
		return
	}

	if !isJSONContentType(c.GetHeader("Content-Type")) {
		respondError(c, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json")
		return
	}
	var req changePasswordRequest
	if err := bindJSON(c, &req); err != nil {
		h.fail(c, err)
		return
	}

	clientIP := c.ClientIP()
	now := time.Now()
	if h.authFailures.blocked(clientIP, now) {
		c.Header("Retry-After", strconv.Itoa(h.authFailures.retryAfterSeconds()))
		respondError(c, http.StatusTooManyRequests, "rate_limited", "too many failed authentication attempts")
		return
	}
	if len(req.CurrentPassword) > config.MaxPasswordLength {
		h.authFailures.recordFailure(clientIP, now)
		respondError(c, http.StatusBadRequest, "invalid_password", "current password is incorrect")
		return
	}

	user, err := h.credentials.ChangePassword(c.Request.Context(), sess.Role, req.CurrentPassword, req.NewPassword)
	if err != nil {
		var validation *auth.ValidationError
		if errors.As(err, &validation) {
			respondError(c, http.StatusBadRequest, validation.Code, validation.Message)
			return
		}
		if errors.Is(err, auth.ErrInvalidCredentials) {
			h.authFailures.recordFailure(clientIP, now)
			h.logger.Warn("password change failed",
				"client_ip", clientIP,
				"role", sess.Role,
				"path", c.Request.URL.Path,
				"request_id", requestIDFrom(c))
			respondError(c, http.StatusBadRequest, "invalid_password", "current password is incorrect")
			return
		}
		h.logger.Error("change password", "error", err)
		respondError(c, http.StatusInternalServerError, "internal", "could not change password")
		return
	}

	if user.Role == auth.RoleAdmin {
		h.authFailures.reset(clientIP)
	}
	// Invalidate every browser session for this role, including any other
	// session authenticated with the old password, then issue a fresh session.
	h.sessions.DeleteByRole(user.Role)
	newSession, err := h.sessions.Create(user.Role, user.Username, false)
	if err != nil {
		h.logger.Error("create session after password change", "error", err)
		h.clearSessionCookie(c)
		respondError(c, http.StatusInternalServerError, "internal", "password changed; please log in again")
		return
	}
	h.setSessionCookie(c, newSession)
	h.logger.Info("password changed",
		"role", user.Role,
		"username", user.Username,
		"request_id", requestIDFrom(c))
	c.JSON(http.StatusOK, sessionToResponse(newSession))
}

func (h *Handlers) logout(c *gin.Context) {
	if cookie, err := c.Cookie(sessionCookieName); err == nil && h.sessions != nil {
		if sess, ok := h.sessions.Get(cookie); ok {
			token := c.GetHeader("X-CSRF-Token")
			if subtle.ConstantTimeCompare([]byte(token), []byte(sess.CSRF)) != 1 {
				respondError(c, http.StatusForbidden, "csrf_invalid", "invalid CSRF token")
				return
			}
			h.sessions.Delete(cookie)
		}
	}
	h.clearSessionCookie(c)
	c.Status(http.StatusNoContent)
}

func sessionToResponse(sess *session.Session) sessionResponse {
	return sessionResponse{
		Role:               sess.Role,
		Username:           sess.Username,
		CSRFToken:          sess.CSRF,
		ExpiresAt:          sess.ExpiresAt.Format(time.RFC3339),
		MustChangePassword: sess.MustChangePassword,
	}
}

func (h *Handlers) currentSession(c *gin.Context) (*session.Session, bool) {
	if h.sessions == nil {
		return nil, false
	}
	cookie, err := c.Cookie(sessionCookieName)
	if err != nil {
		return nil, false
	}
	return h.sessions.Get(cookie)
}

func (h *Handlers) setSessionCookie(c *gin.Context, sess *session.Session) {
	maxAge := int(time.Until(sess.ExpiresAt).Seconds())
	if maxAge < 1 {
		maxAge = 1
	}
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     sessionCookieName,
		Value:    sess.ID,
		Path:     "/",
		HttpOnly: true,
		Secure:   h.requestIsHTTPS(c),
		SameSite: http.SameSiteStrictMode,
		Expires:  sess.ExpiresAt,
		MaxAge:   maxAge,
	})
}

func (h *Handlers) clearSessionCookie(c *gin.Context) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   h.requestIsHTTPS(c),
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
		Expires:  time.Unix(1, 0),
	})
}

func (h *Handlers) requestIsHTTPS(c *gin.Context) bool {
	if c.Request.TLS != nil {
		return true
	}
	if !h.trustProxy || !isTrustedProxy(c.RemoteIP(), h.trustedProxies) {
		return false
	}
	value := c.GetHeader("X-Forwarded-Proto")
	if comma := strings.IndexByte(value, ','); comma >= 0 {
		value = value[:comma]
	}
	return strings.EqualFold(strings.TrimSpace(value), "https")
}

// isTrustedProxy reports whether the immediate peer is one of the configured
// reverse proxies. Proxy headers must only be honored for these peers.
func isTrustedProxy(remote string, proxies []string) bool {
	ip := net.ParseIP(strings.TrimSpace(remote))
	if ip == nil {
		return false
	}
	for _, entry := range proxies {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if strings.Contains(entry, "/") {
			_, network, err := net.ParseCIDR(entry)
			if err == nil && network.Contains(ip) {
				return true
			}
			continue
		}
		if proxyIP := net.ParseIP(entry); proxyIP != nil && proxyIP.Equal(ip) {
			return true
		}
	}
	return false
}
