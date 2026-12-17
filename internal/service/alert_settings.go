package service

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"tickd/internal/alert"
	"tickd/internal/config"
	"tickd/internal/model"
)

const (
	defaultNotifyHubTimeoutSeconds        = 25
	minNotifyHubTimeoutSeconds            = 5
	maxNotifyHubTimeoutSeconds            = 300
	maxNotifyHubChannelListTimeoutSeconds = 25
	maxNotifyHubChannelBytes              = 200
	maxNotifyHubChannels                  = 100
)

// AlertSettingsView is the redacted alert configuration returned by the API.
type AlertSettingsView struct {
	NotifyHubEnabled        bool
	NotifyHubURL            string
	NotifyHubChannels       []string
	NotifyHubTimeoutSeconds int
	NotifyHubHasSendKey     bool
	UpdatedAt               time.Time
}

// SaveAlertSettingsInput is the alert configuration supplied by an admin.
// NotifyHubSendKey may be empty or "***" to keep the stored key.
type SaveAlertSettingsInput struct {
	NotifyHubEnabled        bool
	NotifyHubURL            string
	NotifyHubChannels       []string
	NotifyHubTimeoutSeconds int
	NotifyHubSendKey        string
}

// UpstreamError reports a sanitized failure from an external service such as
// notify-hub. Its message never contains credentials or response bodies.
type UpstreamError struct {
	Message string
}

func (e *UpstreamError) Error() string { return e.Message }

// ListNotifyHubChannels loads the channels available to the stored notify-hub
// send key without exposing the key or changing stored settings.
func (s *Service) ListNotifyHubChannels(ctx context.Context) ([]alert.NotifyHubChannel, error) {
	settings, err := s.store.GetAlertSettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("load alert settings: %w", err)
	}
	normalizedURL, err := normalizeNotifyHubURL(settings.NotifyHubURL, s.cfg.AlertAllowInsecureHTTP)
	if err != nil {
		return nil, err
	}
	sendKey := strings.TrimSpace(settings.NotifyHubSendKey)
	if normalizedURL == "" || sendKey == "" {
		return nil, invalid("notify_hub", "save notify_hub url and send key before loading channels")
	}
	timeout := notifyHubChannelListTimeout(settings.NotifyHubTimeoutSeconds)
	channels, err := alert.ListNotifyHubChannels(ctx, normalizedURL, sendKey, timeout)
	if err != nil {
		return nil, &UpstreamError{Message: err.Error()}
	}
	if channels == nil {
		channels = []alert.NotifyHubChannel{}
	}
	return channels, nil
}

// notifyHubChannelListTimeout caps the synchronous channel-listing request
// below the HTTP server write timeout so the admin UI receives a sanitized
// upstream error instead of a dropped connection.
func notifyHubChannelListTimeout(seconds int) time.Duration {
	if seconds <= 0 {
		seconds = defaultNotifyHubTimeoutSeconds
	}
	if seconds > maxNotifyHubChannelListTimeoutSeconds {
		seconds = maxNotifyHubChannelListTimeoutSeconds
	}
	return time.Duration(seconds) * time.Second
}

// AlertSettings returns the stored alert configuration without the send key.
func (s *Service) AlertSettings(ctx context.Context) (*AlertSettingsView, error) {
	settings, err := s.store.GetAlertSettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("load alert settings: %w", err)
	}
	return alertSettingsView(settings), nil
}

// SaveAlertSettings validates and persists the alert configuration, preserving
// or replacing the encrypted send key, and updates the live dispatcher.
func (s *Service) SaveAlertSettings(ctx context.Context, input SaveAlertSettingsInput) (*AlertSettingsView, error) {
	existing, err := s.store.GetAlertSettings(ctx)
	if err != nil {
		return nil, fmt.Errorf("load alert settings: %w", err)
	}
	sendKey := strings.TrimSpace(input.NotifyHubSendKey)
	if sendKey == "" || sendKey == "***" {
		sendKey = existing.NotifyHubSendKey
	}
	normalizedURL, channels, timeout, err := validateNotifyHubSettings(
		input.NotifyHubEnabled, input.NotifyHubURL, input.NotifyHubChannels,
		sendKey, input.NotifyHubTimeoutSeconds, s.cfg.AlertAllowInsecureHTTP,
	)
	if err != nil {
		return nil, err
	}
	settings := &model.AlertSettings{
		NotifyHubEnabled:        input.NotifyHubEnabled,
		NotifyHubURL:            normalizedURL,
		NotifyHubChannels:       channels,
		NotifyHubSendKey:        sendKey,
		NotifyHubTimeoutSeconds: timeout,
		UpdatedAt:               s.clock.Now().UTC(),
	}
	if err := s.store.SaveAlertSettings(ctx, settings); err != nil {
		return nil, err
	}
	if s.alerts != nil {
		if settings.NotifyHubEnabled {
			s.alerts.ConfigureNotifyHub(&alert.NotifyHubConfig{
				BaseURL:  normalizedURL,
				SendKey:  sendKey,
				Channels: channels,
				Timeout:  time.Duration(timeout) * time.Second,
			})
		} else {
			s.alerts.ConfigureNotifyHub(nil)
		}
	}
	s.logger.Info("alert settings saved",
		"notify_hub_enabled", settings.NotifyHubEnabled,
		"notify_hub_channels", len(settings.NotifyHubChannels),
		"notify_hub_has_send_key", settings.NotifyHubSendKey != "",
	)
	return alertSettingsView(settings), nil
}

// ConfigureAlerts loads the stored alert settings, validates them with the
// same rules used for updates, and applies them to the dispatcher.
func (s *Service) ConfigureAlerts(ctx context.Context) error {
	settings, err := s.store.GetAlertSettings(ctx)
	if err != nil {
		return fmt.Errorf("load alert settings: %w", err)
	}
	normalizedURL, channels, timeout, err := validateNotifyHubSettings(
		settings.NotifyHubEnabled, settings.NotifyHubURL, settings.NotifyHubChannels,
		settings.NotifyHubSendKey, settings.NotifyHubTimeoutSeconds, s.cfg.AlertAllowInsecureHTTP,
	)
	if err != nil {
		return fmt.Errorf("validate alert settings: %w", err)
	}
	if s.alerts == nil {
		return nil
	}
	if settings.NotifyHubEnabled {
		s.alerts.ConfigureNotifyHub(&alert.NotifyHubConfig{
			BaseURL:  normalizedURL,
			SendKey:  settings.NotifyHubSendKey,
			Channels: channels,
			Timeout:  time.Duration(timeout) * time.Second,
		})
	} else {
		s.alerts.ConfigureNotifyHub(nil)
	}
	return nil
}

func alertSettingsView(settings *model.AlertSettings) *AlertSettingsView {
	channels := make([]string, len(settings.NotifyHubChannels))
	copy(channels, settings.NotifyHubChannels)
	return &AlertSettingsView{
		NotifyHubEnabled:        settings.NotifyHubEnabled,
		NotifyHubURL:            settings.NotifyHubURL,
		NotifyHubChannels:       channels,
		NotifyHubTimeoutSeconds: settings.NotifyHubTimeoutSeconds,
		NotifyHubHasSendKey:     settings.NotifyHubSendKey != "",
		UpdatedAt:               settings.UpdatedAt,
	}
}

func validateNotifyHubSettings(enabled bool, rawURL string, channels []string, sendKey string,
	timeoutSeconds int, allowInsecure bool) (string, []string, int, error) {
	normalizedURL, err := normalizeNotifyHubURL(rawURL, allowInsecure)
	if err != nil {
		return "", nil, 0, err
	}
	cleanChannels, err := cleanNotifyHubChannels(channels)
	if err != nil {
		return "", nil, 0, err
	}
	timeout := timeoutSeconds
	if timeout == 0 {
		timeout = defaultNotifyHubTimeoutSeconds
	}
	if timeout < minNotifyHubTimeoutSeconds || timeout > maxNotifyHubTimeoutSeconds {
		return "", nil, 0, invalid("notify_hub.timeout_seconds",
			fmt.Sprintf("notify_hub.timeout_seconds must be between %d and %d",
				minNotifyHubTimeoutSeconds, maxNotifyHubTimeoutSeconds))
	}
	if enabled {
		if normalizedURL == "" {
			return "", nil, 0, invalid("notify_hub.url",
				"notify_hub.url is required when notify_hub is enabled")
		}
		if len(cleanChannels) == 0 {
			return "", nil, 0, invalid("notify_hub.channels",
				"notify_hub.channels must contain at least one channel when notify_hub is enabled")
		}
		if sendKey == "" {
			return "", nil, 0, invalid("notify_hub.send_key",
				"notify_hub.send_key is required when notify_hub is enabled")
		}
	}
	return normalizedURL, cleanChannels, timeout, nil
}

func normalizeNotifyHubURL(rawURL string, allowInsecure bool) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(rawURL), "/")
	if trimmed == "" {
		return "", nil
	}
	u, err := url.Parse(trimmed)
	if err != nil || !u.IsAbs() || (u.Scheme != "http" && u.Scheme != "https") ||
		u.Host == "" || u.Hostname() == "" {
		return "", invalid("notify_hub.url", "notify_hub.url must be an absolute http or https URL")
	}
	if u.User != nil {
		return "", invalid("notify_hub.url", "notify_hub.url must not contain userinfo")
	}
	if strings.Contains(trimmed, "?") {
		return "", invalid("notify_hub.url", "notify_hub.url must not contain a query string")
	}
	if strings.Contains(trimmed, "#") {
		return "", invalid("notify_hub.url", "notify_hub.url must not contain a fragment")
	}
	if u.Scheme == "http" && !allowInsecure && !config.IsLoopbackHost(u.Hostname()) {
		return "", invalid("notify_hub.url",
			"notify_hub.url must use https unless TICKD_ALERT_ALLOW_INSECURE_HTTP=true (loopback is allowed)")
	}
	return trimmed, nil
}

func cleanNotifyHubChannels(channels []string) ([]string, error) {
	clean := make([]string, 0, len(channels))
	seen := make(map[string]struct{}, len(channels))
	for _, raw := range channels {
		channel := strings.TrimSpace(raw)
		if channel == "" {
			return nil, invalid("notify_hub.channels",
				"notify_hub.channels must not contain empty entries")
		}
		key := strings.ToLower(channel)
		if _, ok := seen[key]; ok {
			continue
		}
		if len([]byte(channel)) > maxNotifyHubChannelBytes {
			return nil, invalid("notify_hub.channels",
				fmt.Sprintf("notify_hub.channels entries must not exceed %d bytes", maxNotifyHubChannelBytes))
		}
		seen[key] = struct{}{}
		clean = append(clean, channel)
	}
	if len(clean) > maxNotifyHubChannels {
		return nil, invalid("notify_hub.channels",
			fmt.Sprintf("notify_hub.channels must not exceed %d entries", maxNotifyHubChannels))
	}
	return clean, nil
}
