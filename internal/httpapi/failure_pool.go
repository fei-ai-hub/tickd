package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"tickd/internal/model"
	"tickd/internal/service"
)

type failurePoolItemDTO struct {
	ID             string  `json:"id"`
	TaskID         string  `json:"task_id"`
	TaskName       string  `json:"task_name"`
	TaskType       string  `json:"task_type"`
	GroupID        *string `json:"group_id"`
	GroupName      string  `json:"group_name"`
	LatestRunID    *string `json:"latest_run_id"`
	Status         string  `json:"status"`
	ErrorSummary   string  `json:"error_summary"`
	FailureCount   int     `json:"failure_count"`
	FirstFailedAt  string  `json:"first_failed_at"`
	LastFailedAt   string  `json:"last_failed_at"`
	State          string  `json:"state"`
	StateChangedAt string  `json:"state_changed_at"`
	CreatedAt      string  `json:"created_at"`
	UpdatedAt      string  `json:"updated_at"`
}

type failurePoolListResponse struct {
	Items    []failurePoolItemDTO `json:"items"`
	Page     int                  `json:"page"`
	PageSize int                  `json:"page_size"`
	Total    int                  `json:"total"`
}

func failurePoolItemToDTO(item *model.FailurePoolItem) failurePoolItemDTO {
	return failurePoolItemDTO{
		ID:             item.ID,
		TaskID:         item.TaskID,
		TaskName:       item.TaskName,
		TaskType:       string(item.TaskType),
		GroupID:        item.GroupID,
		GroupName:      item.GroupName,
		LatestRunID:    item.LatestRunID,
		Status:         string(item.Status),
		ErrorSummary:   item.ErrorSummary,
		FailureCount:   item.FailureCount,
		FirstFailedAt:  formatTime(item.FirstFailedAt),
		LastFailedAt:   formatTime(item.LastFailedAt),
		State:          string(item.State),
		StateChangedAt: formatTime(item.StateChangedAt),
		CreatedAt:      formatTime(item.CreatedAt),
		UpdatedAt:      formatTime(item.UpdatedAt),
	}
}

func (h *Handlers) listFailurePool(c *gin.Context) {
	pageNumber, pageSize, err := parsePage(c)
	if err != nil {
		h.fail(c, err)
		return
	}
	page, err := h.service.ListFailurePool(c.Request.Context(), service.FailurePoolFilterInput{
		States:  parseCSVQuery(c.Query("state")),
		TaskID:  strings.TrimSpace(c.Query("task_id")),
		GroupID: strings.TrimSpace(c.Query("group_id")),
		Query:   strings.TrimSpace(c.Query("q")),
		Page:    pageNumber, PageSize: pageSize,
	})
	if err != nil {
		h.fail(c, err)
		return
	}
	items := make([]failurePoolItemDTO, 0, len(page.Items))
	for i := range page.Items {
		items = append(items, failurePoolItemToDTO(&page.Items[i]))
	}
	c.JSON(http.StatusOK, failurePoolListResponse{
		Items: items, Page: page.Page, PageSize: page.PageSize, Total: page.Total,
	})
}

func (h *Handlers) ignoreFailurePoolItem(c *gin.Context) {
	h.applyFailurePoolAction(c, model.FailurePoolActionIgnored)
}

func (h *Handlers) handleFailurePoolItem(c *gin.Context) {
	h.applyFailurePoolAction(c, model.FailurePoolActionHandled)
}

func (h *Handlers) restoreFailurePoolItem(c *gin.Context) {
	h.applyFailurePoolAction(c, model.FailurePoolActionRestored)
}

func (h *Handlers) applyFailurePoolAction(c *gin.Context, action model.FailurePoolAction) {
	if err := ensureOptionalEmptyJSONBody(c); err != nil {
		h.fail(c, err)
		return
	}
	source := "api"
	if authMethodFrom(c) == authMethodSession {
		source = "web_ui"
	}
	item, err := h.service.ApplyFailurePoolAction(c.Request.Context(), c.Param("id"), action,
		service.FailurePoolActionMeta{
			Source: source, Actor: authScopeFrom(c), ClientIP: c.ClientIP(),
			UserAgent: c.Request.UserAgent(), RequestID: requestIDFrom(c),
		})
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, failurePoolItemToDTO(item))
}

func ensureOptionalEmptyJSONBody(c *gin.Context) error {
	if c.Request.Body == nil {
		return nil
	}
	data, err := io.ReadAll(c.Request.Body)
	if err != nil {
		return err
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil
	}
	if bytes.Equal(trimmed, []byte("null")) {
		return invalidJSONBody()
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	var body map[string]json.RawMessage
	if err := decoder.Decode(&body); err != nil || body == nil {
		return invalidJSONBody()
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return invalidJSONBody()
	}
	if len(body) != 0 {
		return invalidJSONBody()
	}
	return nil
}
