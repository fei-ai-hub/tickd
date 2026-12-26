package httpapi

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"

	"tickd/internal/auth"
	"tickd/internal/config"
	"tickd/internal/metrics"
	"tickd/internal/service"
	"tickd/internal/session"
	"tickd/web"
)

const maxBodyBytes = 1 << 20 // 1 MiB

// NewRouter builds the HTTP API. shuttingDown is optional and lets requests
// accepted during graceful shutdown receive a 503 instead of a dropped
// connection.
func NewRouter(cfg config.Config, svc *service.Service, credentials *auth.Manager,
	m *metrics.Metrics, logger *slog.Logger, ready func(context.Context) error,
	shuttingDown func() bool) *gin.Engine {
	if logger == nil {
		logger = slog.Default()
	}
	authFailures := newAuthFailureLimiter(cfg.AuthFailureLimit)
	h := &Handlers{
		service: svc, logger: logger, ready: ready, sessions: session.NewManager(nil),
		credentials: credentials,
		// X-Forwarded-Proto is only meaningful when the deployment explicitly
		// declares trusted reverse proxies; otherwise a direct client could
		// force the Secure cookie flag on plain HTTP.
		trustProxy:     false,
		trustedProxies: nil,
		authFailures:   authFailures,
	}
	if m != nil {
		h.metrics = m.Handler()
	}
	if h.ready == nil {
		h.ready = svc.Ready
	}

	router := gin.New()
	router.HandleMethodNotAllowed = true
	if err := router.SetTrustedProxies(cfg.TrustedProxies); err != nil {
		logger.Warn("invalid trusted proxy configuration; proxy headers are ignored", "error", err)
		_ = router.SetTrustedProxies(nil)
	} else if len(cfg.TrustedProxies) > 0 {
		h.trustProxy = true
		h.trustedProxies = append([]string(nil), cfg.TrustedProxies...)
	}
	router.Use(
		securityHeadersMiddleware(),
		requestIDMiddleware(),
		accessLogMiddleware(logger),
		metricsMiddleware(m),
		recoveryMiddleware(logger),
	)

	adminOnly := authMiddleware(cfg.AdminKey, cfg.OperatorKey, false, h.sessions, authFailures, logger)
	adminOrOperator := authMiddleware(cfg.AdminKey, cfg.OperatorKey, true, h.sessions, authFailures, logger)
	rateLimit := rateLimitMiddleware(cfg.RateLimitRPS, cfg.RateLimitBurst)

	if shuttingDown != nil {
		router.Use(func(c *gin.Context) {
			path := c.Request.URL.Path
			if shuttingDown() && path != "/healthz" && path != "/readyz" {
				respondError(c, http.StatusServiceUnavailable, "shutting_down", "server is shutting down")
				return
			}
			c.Next()
		})
	}

	router.GET("/healthz", rateLimit, h.healthz)
	router.GET("/readyz", rateLimit, h.readyz)
	router.GET("/metrics", rateLimit, adminOrOperator, h.metricsHandler)

	api := router.Group("/api/v1")
	api.Use(bodyLimitMiddleware(maxBodyBytes))

	// Session endpoints manage their own cookie/CSRF checks. They are outside
	// the API-key/session middleware so a stale session cookie does not count
	// as a failed credential and lock the client IP out of the login form.
	api.GET("/session", rateLimit, h.sessionInfo)
	api.POST("/session", rateLimit, h.login)
	api.POST("/session/password", rateLimit, h.changePassword)
	api.DELETE("/session", rateLimit, h.logout)

	adminAPI := api.Group("", rateLimit, adminOnly)
	adminAPI.POST("/tasks", h.createTask)
	adminAPI.PATCH("/tasks/:id", h.updateTask)
	adminAPI.DELETE("/tasks/:id", h.deleteTask)
	adminAPI.POST("/tasks/:id/pause", h.pauseTask)
	adminAPI.POST("/tasks/:id/resume", h.resumeTask)
	adminAPI.GET("/checkins", h.listCheckins)
	adminAPI.PUT("/checkins/:plugin", h.saveCheckin)
	adminAPI.POST("/checkins/:plugin/run", h.runCheckin)
	adminAPI.GET("/settings/alerts", h.getAlertSettings)
	adminAPI.PUT("/settings/alerts", h.saveAlertSettings)
	adminAPI.GET("/settings/alerts/notify-hub/channels", h.listNotifyHubChannels)
	adminAPI.POST("/task-groups", h.createTaskGroup)
	adminAPI.PATCH("/task-groups/:id", h.updateTaskGroup)
	adminAPI.DELETE("/task-groups/:id", h.deleteTaskGroup)

	operatorAPI := api.Group("", rateLimit, adminOrOperator)
	operatorAPI.GET("/tasks", h.listTasks)
	operatorAPI.GET("/tasks/grouped", h.listGroupedTasks)
	operatorAPI.GET("/tasks/:id", h.getTask)
	operatorAPI.POST("/tasks/:id/run", h.triggerTask)
	operatorAPI.GET("/task-groups", h.listTaskGroups)
	operatorAPI.GET("/runs", h.listRuns)
	operatorAPI.GET("/runs/summary", h.runSummary)
	operatorAPI.GET("/runs/:id", h.getRun)
	operatorAPI.GET("/runs/:id/log", h.runLog)
	operatorAPI.POST("/runs/:id/cancel", h.cancelRun)
	operatorAPI.GET("/failure-pool", h.listFailurePool)
	operatorAPI.POST("/failure-pool/:id/ignore", h.ignoreFailurePoolItem)
	operatorAPI.POST("/failure-pool/:id/handle", h.handleFailurePoolItem)
	operatorAPI.POST("/failure-pool/:id/restore", h.restoreFailurePoolItem)

	router.GET("/failure-action", rateLimit, h.failureActionPage)
	router.POST("/failure-action", rateLimit, h.failureActionSubmit)

	uiFS := http.FS(web.FS)
	router.GET("/", func(c *gin.Context) { c.Redirect(http.StatusFound, "/ui/") })
	router.GET("/ui", func(c *gin.Context) { c.Redirect(http.StatusMovedPermanently, "/ui/") })
	router.StaticFS("/ui", uiFS)

	router.NoRoute(func(c *gin.Context) {
		respondError(c, http.StatusNotFound, "not_found", "route not found")
	})
	router.NoMethod(func(c *gin.Context) {
		respondError(c, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
	})
	return router
}
