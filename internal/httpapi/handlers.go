package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"tickd/internal/auth"
	"tickd/internal/model"
	"tickd/internal/service"
	"tickd/internal/session"
	"tickd/internal/store"
)

const (
	defaultPageSize = 20
	maxPageSize     = 100
	maxPage         = 1_000_000
	defaultLogLines = 200
	maxLogLines     = 5000
)

// Handlers contains the HTTP handler dependencies.
type Handlers struct {
	service        *service.Service
	logger         *slog.Logger
	ready          func(context.Context) error
	metrics        http.Handler
	sessions       *session.Manager
	credentials    *auth.Manager
	trustProxy     bool
	trustedProxies []string
	authFailures   *authFailureLimiter
}

func (h *Handlers) createTask(c *gin.Context) {
	var req createTaskRequest
	if err := bindJSON(c, &req); err != nil {
		h.fail(c, err)
		return
	}
	input, err := createInput(req)
	if err != nil {
		h.fail(c, err)
		return
	}
	task, err := h.service.CreateTask(c.Request.Context(), input)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusCreated, taskToDTO(task))
}

func (h *Handlers) listTasks(c *gin.Context) {
	filter, err := parseTaskFilter(c)
	if err != nil {
		h.fail(c, err)
		return
	}
	page, err := h.service.ListTasks(c.Request.Context(), filter)
	if err != nil {
		h.fail(c, err)
		return
	}
	items := make([]taskDTO, 0, len(page.Items))
	for i := range page.Items {
		items = append(items, taskSummaryToDTO(&page.Items[i]))
	}
	c.JSON(http.StatusOK, taskListResponse{Items: items, Page: page.Page, PageSize: page.PageSize, Total: page.Total})
}

func (h *Handlers) getTask(c *gin.Context) {
	task, err := h.service.GetTask(c.Request.Context(), c.Param("id"))
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, taskToDTOForRole(task, authScopeFrom(c)))
}

func (h *Handlers) updateTask(c *gin.Context) {
	var req patchTaskRequest
	if err := bindJSON(c, &req); err != nil {
		h.fail(c, err)
		return
	}
	input, err := updateInput(req)
	if err != nil {
		h.fail(c, err)
		return
	}
	task, err := h.service.UpdateTask(c.Request.Context(), c.Param("id"), input)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, taskToDTO(task))
}

func (h *Handlers) deleteTask(c *gin.Context) {
	if err := h.service.DeleteTask(c.Request.Context(), c.Param("id")); err != nil {
		h.fail(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (h *Handlers) pauseTask(c *gin.Context) {
	task, err := h.service.PauseTask(c.Request.Context(), c.Param("id"))
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, taskToDTO(task))
}

func (h *Handlers) resumeTask(c *gin.Context) {
	task, err := h.service.ResumeTask(c.Request.Context(), c.Param("id"))
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, taskToDTO(task))
}

func (h *Handlers) triggerTask(c *gin.Context) {
	run, err := h.service.TriggerTask(c.Request.Context(), c.Param("id"))
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusAccepted, runIDResponse{RunID: run.ID, Status: string(run.Status)})
}

func (h *Handlers) listRuns(c *gin.Context) {
	filter, err := h.parseRunFilter(c)
	if err != nil {
		h.fail(c, err)
		return
	}
	page, err := h.service.ListRuns(c.Request.Context(), filter)
	if err != nil {
		h.fail(c, err)
		return
	}
	items := make([]runDTO, 0, len(page.Items))
	for i := range page.Items {
		items = append(items, runToDTO(&page.Items[i]))
	}
	c.JSON(http.StatusOK, runListResponse{Items: items, Page: page.Page, PageSize: page.PageSize, Total: page.Total})
}

func (h *Handlers) runSummary(c *gin.Context) {
	filter, err := h.parseRunSummaryFilter(c)
	if err != nil {
		h.fail(c, err)
		return
	}
	summary, err := h.service.RunSummary(c.Request.Context(), filter)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, runSummaryDTO{
		Total:         summary.Total,
		Running:       summary.Running,
		Succeeded:     summary.Succeeded,
		Failed:        summary.Failed,
		AlertAbnormal: summary.AlertAbnormal,
		AvgDurationMS: summary.AvgDurationMS,
	})
}

func (h *Handlers) getRun(c *gin.Context) {
	ctx := c.Request.Context()
	run, err := h.service.GetRun(ctx, c.Param("id"))
	if err != nil {
		h.fail(c, err)
		return
	}
	deliveries, err := h.service.ListRunAlertDeliveries(ctx, c.Param("id"))
	if err != nil {
		h.fail(c, err)
		return
	}
	dto := runToDTO(run)
	for _, delivery := range deliveries {
		dto.AlertDeliveries = append(dto.AlertDeliveries, runAlertDeliveryToDTO(delivery))
	}
	c.JSON(http.StatusOK, dto)
}

func (h *Handlers) runLog(c *gin.Context) {
	lines := defaultLogLines
	if raw := strings.TrimSpace(c.Query("tail_lines")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > maxLogLines {
			respondError(c, http.StatusBadRequest, "invalid_request", "tail_lines must be between 1 and "+strconv.Itoa(maxLogLines))
			return
		}
		lines = value
	}
	data, err := h.service.TailRunLog(c.Request.Context(), c.Param("id"), lines)
	if err != nil {
		h.fail(c, err)
		return
	}
	c.Data(http.StatusOK, "text/plain; charset=utf-8", data)
}

func (h *Handlers) cancelRun(c *gin.Context) {
	status, err := h.service.CancelRun(c.Request.Context(), c.Param("id"))
	if err != nil {
		h.fail(c, err)
		return
	}
	code := http.StatusAccepted
	if status == model.RunCanceled {
		code = http.StatusOK
	}
	c.JSON(code, runIDResponse{RunID: c.Param("id"), Status: string(status)})
}

func (h *Handlers) healthz(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

func (h *Handlers) readyz(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
	defer cancel()
	if h.ready != nil {
		if err := h.ready(ctx); err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"status": "unavailable"})
			return
		}
	}
	c.JSON(http.StatusOK, gin.H{"status": "ready"})
}

func (h *Handlers) metricsHandler(c *gin.Context) {
	if h.metrics == nil {
		respondError(c, http.StatusNotFound, "not_found", "metrics are not enabled")
		return
	}
	h.metrics.ServeHTTP(c.Writer, c.Request)
}

func parseTaskFilter(c *gin.Context) (store.TaskFilter, error) {
	filter := store.TaskFilter{
		Type:     strings.TrimSpace(c.Query("type")),
		GroupID:  strings.TrimSpace(c.Query("group_id")),
		Query:    strings.TrimSpace(c.Query("q")),
		Page:     1,
		PageSize: defaultPageSize,
	}
	if raw := strings.TrimSpace(c.Query("enabled")); raw != "" {
		value, err := strconv.ParseBool(raw)
		if err != nil {
			return filter, badRequest("enabled must be true or false")
		}
		filter.Enabled = &value
	}
	page, size, err := parsePage(c)
	if err != nil {
		return filter, err
	}
	filter.Page, filter.PageSize = page, size
	return filter, nil
}

func (h *Handlers) parseRunFilter(c *gin.Context) (store.RunFilter, error) {
	filter, err := parseRunScopeFilter(c)
	if err != nil {
		return filter, err
	}
	filter.Statuses = parseCSVQuery(c.Query("status"))
	filter.AlertStatuses = parseCSVQuery(c.Query("alert_status"))
	filter.RetryOfRunID = strings.TrimSpace(c.Query("retry_of_run_id"))
	page, size, err := parsePage(c)
	if err != nil {
		return filter, err
	}
	filter.Page, filter.PageSize = page, size
	return filter, nil
}

func (h *Handlers) parseRunSummaryFilter(c *gin.Context) (store.RunFilter, error) {
	return parseRunScopeFilter(c)
}

func parseRunScopeFilter(c *gin.Context) (store.RunFilter, error) {
	filter := store.RunFilter{
		TaskID:  strings.TrimSpace(c.Query("task_id")),
		Trigger: strings.TrimSpace(c.Query("trigger")),
	}
	if raw := strings.TrimSpace(c.Query("from")); raw != "" {
		value, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return filter, badRequest("from must be RFC3339")
		}
		filter.From = &value
	}
	if raw := strings.TrimSpace(c.Query("to")); raw != "" {
		value, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return filter, badRequest("to must be RFC3339")
		}
		filter.To = &value
	}
	return filter, nil
}

func parseCSVQuery(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	values := make([]string, 0, len(parts))
	for _, part := range parts {
		if value := strings.TrimSpace(part); value != "" {
			values = append(values, value)
		}
	}
	return values
}

func parsePage(c *gin.Context) (int, int, error) {
	page := 1
	size := defaultPageSize
	if raw := strings.TrimSpace(c.Query("page")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 {
			return 0, 0, badRequest("page must be a positive integer")
		}
		if value > maxPage {
			return 0, 0, badRequest("page must not exceed " + strconv.Itoa(maxPage))
		}
		page = value
	}
	if raw := strings.TrimSpace(c.Query("page_size")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > maxPageSize {
			return 0, 0, badRequest("page_size must be between 1 and 100")
		}
		size = value
	}
	return page, size, nil
}

func badRequest(message string) error {
	return &service.ValidationError{Field: "query", Message: message, Code: "invalid_request"}
}

func createInput(req createTaskRequest) (service.CreateTaskInput, error) {
	schedule, err := scheduleInput(req.Schedule)
	if err != nil {
		return service.CreateTaskInput{}, err
	}
	concurrency, err := optionalConcurrency(req.ConcurrencyPolicy)
	if err != nil {
		return service.CreateTaskInput{}, err
	}
	misfire, err := optionalMisfire(req.MisfirePolicy)
	if err != nil {
		return service.CreateTaskInput{}, err
	}
	return service.CreateTaskInput{
		Name:                req.Name,
		Description:         req.Description,
		GroupID:             req.GroupID.Value,
		Type:                model.TaskType(req.Type),
		Schedule:            schedule,
		Config:              req.Config,
		TimeoutSeconds:      req.TimeoutSeconds,
		MaxAttempts:         req.MaxAttempts,
		RetryBackoffSeconds: req.RetryBackoffSeconds,
		JitterSeconds:       req.JitterSeconds,
		ConcurrencyPolicy:   concurrency,
		MisfirePolicy:       misfire,
		Idempotent:          req.Idempotent,
		AlertEnabled:        req.AlertEnabled,
		AlertOnSuccess:      req.AlertOnSuccess,
	}, nil
}

func updateInput(req patchTaskRequest) (service.UpdateTaskInput, error) {
	input := service.UpdateTaskInput{
		Name:                req.Name,
		Description:         req.Description,
		Config:              req.Config,
		TimeoutSeconds:      req.TimeoutSeconds,
		MaxAttempts:         req.MaxAttempts,
		RetryBackoffSeconds: req.RetryBackoffSeconds,
		JitterSeconds:       req.JitterSeconds,
		Idempotent:          req.Idempotent,
		Enabled:             req.Enabled,
		AlertEnabled:        req.AlertEnabled,
		AlertOnSuccess:      req.AlertOnSuccess,
	}
	if req.GroupID.Set {
		input.GroupIDSet = true
		input.GroupID = req.GroupID.Value
	}
	if req.Type != nil {
		value := model.TaskType(*req.Type)
		input.Type = &value
	}
	if req.ConcurrencyPolicy != nil {
		value := model.ConcurrencyPolicy(*req.ConcurrencyPolicy)
		input.ConcurrencyPolicy = &value
	}
	if req.MisfirePolicy != nil {
		value := model.MisfirePolicy(*req.MisfirePolicy)
		input.MisfirePolicy = &value
	}
	if req.Schedule != nil {
		value, err := scheduleInput(*req.Schedule)
		if err != nil {
			return input, err
		}
		input.Schedule = &value
	}
	return input, nil
}

func scheduleInput(req scheduleRequest) (service.ScheduleInput, error) {
	if req.Kind == "" {
		return service.ScheduleInput{}, &service.ValidationError{
			Field: "schedule.kind", Message: "schedule.kind is required", Code: "invalid_schedule",
		}
	}
	input := service.ScheduleInput{
		Kind:     model.ScheduleKind(req.Kind),
		Cron:     req.Cron,
		Timezone: req.Timezone,
	}
	if req.IntervalSeconds != nil {
		input.IntervalSeconds = *req.IntervalSeconds
	}
	if req.RunAt != "" {
		value, err := time.Parse(time.RFC3339, req.RunAt)
		if err != nil {
			return input, &service.ValidationError{
				Field: "schedule.run_at", Message: "run_at must be RFC3339", Code: "invalid_schedule",
			}
		}
		input.RunAt = &value
	}
	return input, nil
}

func optionalConcurrency(value *string) (*model.ConcurrencyPolicy, error) {
	if value == nil {
		return nil, nil
	}
	policy := model.ConcurrencyPolicy(*value)
	return &policy, nil
}

func optionalMisfire(value *string) (*model.MisfirePolicy, error) {
	if value == nil {
		return nil, nil
	}
	policy := model.MisfirePolicy(*value)
	return &policy, nil
}
