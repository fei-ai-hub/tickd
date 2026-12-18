package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"tickd/internal/service"
)

type checkinFieldOptionDTO struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

type checkinFieldDTO struct {
	Key         string                  `json:"key"`
	Label       string                  `json:"label"`
	Type        string                  `json:"type"`
	Placeholder string                  `json:"placeholder,omitempty"`
	Help        string                  `json:"help,omitempty"`
	Required    bool                    `json:"required"`
	Secret      bool                    `json:"secret"`
	File        bool                    `json:"file,omitempty"`
	Default     string                  `json:"default,omitempty"`
	Options     []checkinFieldOptionDTO `json:"options,omitempty"`
}

type checkinScheduleDTO struct {
	Kind            string `json:"kind"`
	Cron            string `json:"cron,omitempty"`
	IntervalSeconds int    `json:"interval_seconds,omitempty"`
	Timezone        string `json:"timezone,omitempty"`
}

type checkinLastRunDTO struct {
	ID           string  `json:"id"`
	Status       string  `json:"status"`
	Trigger      string  `json:"trigger"`
	CreatedAt    string  `json:"created_at"`
	FinishedAt   *string `json:"finished_at,omitempty"`
	DurationMS   int64   `json:"duration_ms"`
	Error        string  `json:"error,omitempty"`
	Reason       string  `json:"reason,omitempty"`
	LogAvailable bool    `json:"log_available"`
}

type checkinDTO struct {
	ID          string             `json:"id"`
	Name        string             `json:"name"`
	Description string             `json:"description"`
	Fields      []checkinFieldDTO  `json:"fields"`
	Configured  bool               `json:"configured"`
	TaskID      string             `json:"task_id,omitempty"`
	Enabled     bool               `json:"enabled"`
	Paused      bool               `json:"paused"`
	NextRunAt   *string            `json:"next_run_at"`
	Schedule    checkinScheduleDTO `json:"schedule"`
	Values      map[string]string  `json:"values"`
	LastRun     *checkinLastRunDTO `json:"last_run,omitempty"`
}

type checkinListResponse struct {
	Items    []checkinDTO `json:"items"`
	Warnings []string     `json:"warnings,omitempty"`
}

type checkinSaveRequest struct {
	Values map[string]string `json:"values"`
}

func (h *Handlers) listCheckins(c *gin.Context) {
	views, warnings, err := h.service.CheckinCatalog(c.Request.Context())
	if err != nil {
		h.fail(c, err)
		return
	}
	items := make([]checkinDTO, 0, len(views))
	for i := range views {
		items = append(items, checkinToDTO(views[i]))
	}
	c.JSON(http.StatusOK, checkinListResponse{Items: items, Warnings: warnings})
}

func (h *Handlers) saveCheckin(c *gin.Context) {
	var req checkinSaveRequest
	if err := bindJSON(c, &req); err != nil {
		h.fail(c, err)
		return
	}
	view, err := h.service.SaveCheckin(c.Request.Context(), c.Param("plugin"), service.CheckinSaveInput{
		Values: req.Values,
	})
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, checkinToDTO(*view))
}

func (h *Handlers) runCheckin(c *gin.Context) {
	run, err := h.service.RunCheckin(c.Request.Context(), c.Param("plugin"))
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusAccepted, runIDResponse{
		RunID:  run.ID,
		Status: string(run.Status),
	})
}

func checkinToDTO(view service.CheckinView) checkinDTO {
	dto := checkinDTO{
		ID:          view.PluginID,
		Name:        view.Name,
		Description: view.Description,
		Fields:      make([]checkinFieldDTO, 0, len(view.Fields)),
		Configured:  view.Configured,
		TaskID:      view.TaskID,
		Enabled:     view.Enabled,
		Paused:      view.Paused,
		NextRunAt:   formatTimePtr(view.NextRunAt),
		Schedule: checkinScheduleDTO{
			Kind:            view.Schedule.Kind,
			Cron:            view.Schedule.Cron,
			IntervalSeconds: view.Schedule.IntervalSeconds,
			Timezone:        view.Schedule.Timezone,
		},
		Values: view.Values,
	}
	for _, field := range view.Fields {
		options := make([]checkinFieldOptionDTO, 0, len(field.Options))
		for _, option := range field.Options {
			options = append(options, checkinFieldOptionDTO{Value: option.Value, Label: option.Label})
		}
		dto.Fields = append(dto.Fields, checkinFieldDTO{
			Key:         field.Key,
			Label:       field.Label,
			Type:        field.Type,
			Placeholder: field.Placeholder,
			Help:        field.Help,
			Required:    field.Required,
			Secret:      field.Secret,
			File:        field.File,
			Default:     field.Default,
			Options:     options,
		})
	}
	if view.LastRun != nil {
		dto.LastRun = &checkinLastRunDTO{
			ID:           view.LastRun.ID,
			Status:       view.LastRun.Status,
			Trigger:      view.LastRun.Trigger,
			CreatedAt:    formatTime(view.LastRun.CreatedAt),
			FinishedAt:   formatTimePtr(view.LastRun.FinishedAt),
			DurationMS:   view.LastRun.DurationMS,
			Error:        view.LastRun.Error,
			Reason:       view.LastRun.Reason,
			LogAvailable: view.LastRun.LogAvailable,
		}
	}
	return dto
}
