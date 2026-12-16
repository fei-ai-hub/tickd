package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"tickd/internal/service"
)

type notifyHubSettingsDTO struct {
	Enabled        bool     `json:"enabled"`
	URL            string   `json:"url"`
	Channels       []string `json:"channels"`
	TimeoutSeconds int      `json:"timeout_seconds"`
	SendKey        string   `json:"send_key"`
	UpdatedAt      string   `json:"updated_at,omitempty"`
}

type alertSettingsDTO struct {
	NotifyHub notifyHubSettingsDTO `json:"notify_hub"`
}

type notifyHubSettingsRequest struct {
	Enabled        bool     `json:"enabled"`
	URL            string   `json:"url"`
	Channels       []string `json:"channels"`
	TimeoutSeconds int      `json:"timeout_seconds"`
	SendKey        string   `json:"send_key"`
}

type saveAlertSettingsRequest struct {
	NotifyHub notifyHubSettingsRequest `json:"notify_hub"`
}

func (h *Handlers) getAlertSettings(c *gin.Context) {
	view, err := h.service.AlertSettings(c.Request.Context())
	if err != nil {
		h.fail(c, err)
		return
	}
	c.JSON(http.StatusOK, alertSettingsToDTO(view))
}

func (h *Handlers) saveAlertSettings(c *gin.Context) {
	var req saveAlertSettingsRequest
	if err := bindJSON(c, &req); err != nil {
		h.fail(c, err)
		return
	}
	view, err := h.service.SaveAlertSettings(c.Request.Context(), service.SaveAlertSettingsInput{
		NotifyHubEnabled:        req.NotifyHub.Enabled,
		NotifyHubURL:            req.NotifyHub.URL,
		NotifyHubChannels:       req.NotifyHub.Channels,
		NotifyHubTimeoutSeconds: req.NotifyHub.TimeoutSeconds,
		NotifyHubSendKey:        req.NotifyHub.SendKey,
	})
	if err != nil {
		h.fail(c, err)
		return
	}
	h.logger.Info("alert settings updated",
		"auth_scope", authScopeFrom(c),
		"notify_hub_enabled", view.NotifyHubEnabled,
		"notify_hub_channel_count", len(view.NotifyHubChannels),
		"notify_hub_has_send_key", view.NotifyHubHasSendKey,
		"request_id", requestIDFrom(c),
	)
	c.JSON(http.StatusOK, alertSettingsToDTO(view))
}

func alertSettingsToDTO(view *service.AlertSettingsView) alertSettingsDTO {
	channels := make([]string, len(view.NotifyHubChannels))
	copy(channels, view.NotifyHubChannels)
	sendKey := ""
	if view.NotifyHubHasSendKey {
		sendKey = "***"
	}
	updatedAt := ""
	if !view.UpdatedAt.IsZero() {
		updatedAt = formatTime(view.UpdatedAt)
	}
	return alertSettingsDTO{
		NotifyHub: notifyHubSettingsDTO{
			Enabled:        view.NotifyHubEnabled,
			URL:            view.NotifyHubURL,
			Channels:       channels,
			TimeoutSeconds: view.NotifyHubTimeoutSeconds,
			SendKey:        sendKey,
			UpdatedAt:      updatedAt,
		},
	}
}
