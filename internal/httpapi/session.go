package httpapi

import (
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"tickd/internal/session"
)

const sessionCookieName = "tickd_session"

type sessionResponse struct {
	Role      string `json:"role"`
	CSRFToken string `json:"csrf_token"`
	ExpiresAt string `json:"expires_at"`
}

func (h *Handlers) login(c *gin.Context) {
	if h.sessions == nil {
		respondError(c, http.StatusInternalServerError, "session_unavailable", "session manager is unavailable")
		return
	}
	role := authScopeFrom(c)
	if role != authScopeAdmin && role != authScopeOperator {
		respondError(c, http.StatusUnauthorized, "unauthorized", "missing or invalid credentials")
		return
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
		h.sessions.Delete(cookie)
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
