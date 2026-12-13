package httpapi

import (
	"crypto/subtle"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/crypto/bcrypt"

	"tickd/internal/config"
	"tickd/internal/session"
)

const sessionCookieName = "tickd_session"

type sessionResponse struct {
	Role      string `json:"role"`
	CSRFToken string `json:"csrf_token"`
	ExpiresAt string `json:"expires_at"`
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (h *Handlers) login(c *gin.Context) {
	if h.sessions == nil {
		respondError(c, http.StatusInternalServerError, "session_unavailable", "session manager is unavailable")
		return
	}
	if len(h.adminPasswordHash) == 0 && len(h.operatorPasswordHash) == 0 {
		respondError(c, http.StatusServiceUnavailable, "auth_not_configured", "password login is not configured")
		return
	}

	var req loginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, http.StatusBadRequest, "invalid_request", "username and password are required")
		return
	}
	username := strings.TrimSpace(req.Username)
	if username == "" || req.Password == "" {
		respondError(c, http.StatusBadRequest, "invalid_request", "username and password are required")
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

	role, ok := h.authenticatePassword(username, req.Password)
	if !ok {
		h.authFailures.recordFailure(clientIP, now)
		h.logger.Warn("authentication failed",
			"client_ip", clientIP,
			"path", c.Request.URL.Path,
			"request_id", requestIDFrom(c))
		respondError(c, http.StatusUnauthorized, "unauthorized", "invalid username or password")
		return
	}
	// Do not let a successful operator login reset the admin failure counter;
	// otherwise an operator credential could be used to clear admin
	// brute-force protection for the same IP.
	if role == authScopeAdmin {
		h.authFailures.reset(clientIP)
	}

	sess, err := h.sessions.Create(role)
	if err != nil {
		h.logger.Error("create session", "error", err)
		respondError(c, http.StatusInternalServerError, "internal", "could not create session")
		return
	}
	h.setSessionCookie(c, sess)
	c.JSON(http.StatusOK, sessionResponse{
		Role:      sess.Role,
		CSRFToken: sess.CSRF,
		ExpiresAt: sess.ExpiresAt.Format(time.RFC3339),
	})
}

// authenticatePassword verifies a username/password pair against the
// configured credentials. Unknown usernames still run a bcrypt comparison so
// the response time does not reveal whether the username exists.
func (h *Handlers) authenticatePassword(username, password string) (string, bool) {
	var role string
	var hash []byte
	switch {
	case len(h.adminPasswordHash) > 0 &&
		subtle.ConstantTimeCompare([]byte(username), []byte(h.adminUsername)) == 1:
		role, hash = authScopeAdmin, h.adminPasswordHash
	case len(h.operatorPasswordHash) > 0 &&
		subtle.ConstantTimeCompare([]byte(username), []byte(h.operatorUsername)) == 1:
		role, hash = authScopeOperator, h.operatorPasswordHash
	default:
		if len(h.adminPasswordHash) > 0 {
			hash = h.adminPasswordHash
		} else {
			hash = h.operatorPasswordHash
		}
	}
	if len(hash) == 0 {
		return "", false
	}
	if err := bcrypt.CompareHashAndPassword(hash, []byte(password)); err != nil || role == "" {
		return "", false
	}
	return role, true
}

func (h *Handlers) sessionInfo(c *gin.Context) {
	sess, ok := h.currentSession(c)
	if !ok {
		h.clearSessionCookie(c)
		respondError(c, http.StatusUnauthorized, "unauthorized", "no active session")
		return
	}
	c.JSON(http.StatusOK, sessionResponse{
		Role:      sess.Role,
		CSRFToken: sess.CSRF,
		ExpiresAt: sess.ExpiresAt.Format(time.RFC3339),
	})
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
	if !h.trustProxy {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(c.GetHeader("X-Forwarded-Proto")), "https")
}
