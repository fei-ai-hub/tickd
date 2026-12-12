package httpapi

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"

	"tickd/internal/config"
	"tickd/internal/metrics"
	"tickd/internal/scheduler"
	"tickd/internal/service"
)

const maxBodyBytes = 1 << 20 // 1 MiB

// NewRouter builds the HTTP API.
func NewRouter(cfg config.Config, svc *service.Service, sched *scheduler.Scheduler,
	m *metrics.Metrics, logger *slog.Logger, ready func(context.Context) error) *gin.Engine {
	if logger == nil {
		logger = slog.Default()
	}
	h := &Handlers{service: svc, logger: logger, ready: ready}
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
	}
	router.Use(
		securityHeadersMiddleware(),
		requestIDMiddleware(),
		accessLogMiddleware(logger),
		recoveryMiddleware(logger),
		metricsMiddleware(m),
	)

	router.GET("/healthz", h.healthz)
	router.GET("/readyz", h.readyz)
	router.GET("/metrics", h.metricsHandler)

	api := router.Group("/api/v1")
	api.Use(bodyLimitMiddleware(maxBodyBytes))

	authFailures := newAuthFailureLimiter(cfg.AuthFailureLimit)
	adminOnly := authMiddleware(cfg.AdminKey, cfg.OperatorKey, false, authFailures, logger)
	adminOrOperator := authMiddleware(cfg.AdminKey, cfg.OperatorKey, true, authFailures, logger)
	rateLimit := rateLimitMiddleware(cfg.RateLimitRPS, cfg.RateLimitBurst)

	adminAPI := api.Group("", adminOnly, rateLimit)
	adminAPI.POST("/tasks", h.createTask)
	adminAPI.PATCH("/tasks/:id", h.updateTask)
	adminAPI.DELETE("/tasks/:id", h.deleteTask)
	adminAPI.POST("/tasks/:id/pause", h.pauseTask)
	adminAPI.POST("/tasks/:id/resume", h.resumeTask)

	operatorAPI := api.Group("", adminOrOperator, rateLimit)
	operatorAPI.GET("/tasks", h.listTasks)
	operatorAPI.GET("/tasks/:id", h.getTask)
	operatorAPI.POST("/tasks/:id/run", h.triggerTask)
	operatorAPI.GET("/runs", h.listRuns)
	operatorAPI.GET("/runs/:id", h.getRun)
	operatorAPI.GET("/runs/:id/log", h.runLog)
	operatorAPI.POST("/runs/:id/cancel", h.cancelRun)

	router.NoRoute(func(c *gin.Context) {
		respondError(c, http.StatusNotFound, "not_found", "route not found")
	})
	router.NoMethod(func(c *gin.Context) {
		respondError(c, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
	})
	return router
}
