package alert

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	defaultNotifyHubTimeout      = 25 * time.Second
	notifyHubTitleMaxRunes       = 200
	notifyHubContentMaxRunes     = 100000
	notifyHubResponseMaxBytes    = 64 << 10
	notifyHubContextMaxBytes     = 1 << 20
	notifyHubRetryAfterMax       = 30 * time.Second
	notifyHubIdempotencyKeyLimit = 200
)

// NotifyHubChannel is one channel returned by notify-hub for the configured
// send key. It intentionally excludes channel configuration.
type NotifyHubChannel struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Type        string `json:"type"`
	MinSeverity string `json:"min_severity,omitempty"`
}

// NotifyHubConfig configures the notify-hub alert target. Target channels are
// selected by notify-hub from the task route bound to the send key.
type NotifyHubConfig struct {
	BaseURL string
	SendKey string
	Timeout time.Duration
}

var ErrNotifyHubUnconfigured = errors.New("notify-hub is not configured")

type Notification struct {
	Title    string         `json:"title"`
	Content  string         `json:"content"`
	Severity string         `json:"severity"`
	Metadata map[string]any `json:"metadata"`
}

// ConfigureNotifyHub atomically replaces the notify-hub target configuration.
// Passing nil disables the notify-hub target.
func (d *Dispatcher) ConfigureNotifyHub(cfg *NotifyHubConfig) {
	if d == nil {
		return
	}
	if cfg == nil {
		d.notifyHub.Store(nil)
		return
	}
	stored := *cfg
	if stored.Timeout <= 0 {
		stored.Timeout = defaultNotifyHubTimeout
	}
	d.notifyHub.Store(&stored)
}

// NotifyHubConfigured reports whether the notify-hub target is currently
// configured for direct notifications such as the daily failure digest.
func (d *Dispatcher) NotifyHubConfigured() bool {
	return d != nil && d.notifyHub.Load() != nil
}

// SendNotification sends a standalone notification directly through the
// configured notify-hub target without using the per-run alert queue.
func (d *Dispatcher) SendNotification(ctx context.Context, notification Notification, idempotencyKey string) error {
	if d == nil {
		return ErrNotifyHubUnconfigured
	}
	cfg := d.notifyHub.Load()
	if cfg == nil {
		return ErrNotifyHubUnconfigured
	}
	return sendNotifyHubNotification(ctx, *cfg, notification, idempotencyKey)
}

func buildNotifyHubNotification(payload Payload) Notification {
	title := truncateRunes("[tickd] "+payload.Task.Name+" "+payload.Event, notifyHubTitleMaxRunes)

	var content strings.Builder
	fmt.Fprintf(&content, "task_id: %s\n", payload.Task.ID)
	fmt.Fprintf(&content, "task_name: %s\n", payload.Task.Name)
	fmt.Fprintf(&content, "task_type: %s\n", payload.Task.Type)
	fmt.Fprintf(&content, "run_id: %s\n", payload.Run.ID)
	fmt.Fprintf(&content, "status: %s\n", payload.Run.Status)
	fmt.Fprintf(&content, "attempt: %d\n", payload.Run.Attempt)
	if payload.Run.ExitCode != nil {
		fmt.Fprintf(&content, "exit_code: %d\n", *payload.Run.ExitCode)
	}
	if payload.Run.HTTPStatus != nil {
		fmt.Fprintf(&content, "http_status: %d\n", *payload.Run.HTTPStatus)
	}
	fmt.Fprintf(&content, "duration_ms: %d\n", payload.Run.DurationMS)
	fmt.Fprintf(&content, "misfire: %t\n", payload.Run.Misfire)
	fmt.Fprintf(&content, "occurred_at: %s", payload.OccurredAt)
	if payload.LogTail != "" {
		content.WriteString("\nlog tail:\n")
		content.WriteString(payload.LogTail)
	}

	metadata := map[string]any{
		"source":      "tickd",
		"event":       payload.Event,
		"occurred_at": payload.OccurredAt,
		"task_id":     payload.Task.ID,
		"task_name":   payload.Task.Name,
		"task_type":   payload.Task.Type,
		"run_id":      payload.Run.ID,
		"status":      payload.Run.Status,
		"attempt":     payload.Run.Attempt,
		"duration_ms": payload.Run.DurationMS,
		"misfire":     payload.Run.Misfire,
	}
	if payload.Run.ExitCode != nil {
		metadata["exit_code"] = *payload.Run.ExitCode
	}
	if payload.Run.HTTPStatus != nil {
		metadata["http_status"] = *payload.Run.HTTPStatus
	}

	return Notification{
		Title:    title,
		Content:  truncateRunes(content.String(), notifyHubContentMaxRunes),
		Severity: notifyHubSeverity(payload.Event),
		Metadata: metadata,
	}
}

func notifyHubSeverity(event string) string {
	switch event {
	case "run_failed":
		return "critical"
	case "run_succeeded":
		return "info"
	case "run_interrupted":
		return "warning"
	default:
		return "warning"
	}
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max])
}

// ListNotifyHubChannels fetches the send-key context from notify-hub and
// returns the enabled channels in the bound task route. Inactive routes are
// mapped to the same sanitized route error codes used by send authorization.
func ListNotifyHubChannels(ctx context.Context, baseURL, sendKey string, timeout time.Duration) ([]NotifyHubChannel, error) {
	if timeout <= 0 {
		timeout = defaultNotifyHubTimeout
	}
	endpoint := strings.TrimRight(baseURL, "/") + "/api/v1/send/context"
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, errors.New("build notify-hub context request failed")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "tickd/0.1")
	req.Header.Set("X-API-Key", sendKey)

	client := &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		var netErr net.Error
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
			return nil, errors.New("notify-hub context request timed out")
		}
		return nil, errors.New("notify-hub context request failed")
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, notifyHubContextMaxBytes+1))
	if err != nil {
		return nil, errors.New("read notify-hub context response failed")
	}
	if len(body) > notifyHubContextMaxBytes {
		return nil, errors.New("notify-hub context response too large")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, notifyHubHTTPError(resp.StatusCode, body)
	}
	var payload struct {
		RouteID      string              `json:"route_id"`
		RouteName    string              `json:"route_name"`
		RouteEnabled *bool               `json:"route_enabled"`
		Channels     *[]NotifyHubChannel `json:"channels"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || payload.RouteEnabled == nil || payload.Channels == nil {
		return nil, errors.New("notify-hub returned invalid response body")
	}
	if !*payload.RouteEnabled {
		code := "route_disabled"
		switch {
		case strings.TrimSpace(payload.RouteID) == "":
			code = "route_not_configured"
		case strings.TrimSpace(payload.RouteName) == "":
			code = "route_unavailable"
		}
		return nil, fmt.Errorf("notify-hub returned %s (route_enabled=false)", code)
	}
	channels := make([]NotifyHubChannel, 0, len(*payload.Channels))
	for _, channel := range *payload.Channels {
		channel.ID = strings.TrimSpace(channel.ID)
		channel.Name = strings.TrimSpace(channel.Name)
		channel.Type = strings.TrimSpace(channel.Type)
		channel.MinSeverity = strings.TrimSpace(channel.MinSeverity)
		if channel.ID == "" && channel.Name == "" {
			continue
		}
		channels = append(channels, channel)
	}
	return channels, nil
}

var notifyHubSanitizedErrorCodes = map[string]struct{}{
	"route_not_configured": {},
	"route_unavailable":    {},
	"route_disabled":       {},
}

// notifyHubHTTPError preserves only whitelisted routing error codes from a
// notify-hub error response and never echoes arbitrary response content.
func notifyHubHTTPError(status int, body []byte) error {
	var payload struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err == nil {
		code := strings.TrimSpace(payload.Error.Code)
		if _, ok := notifyHubSanitizedErrorCodes[code]; ok {
			return fmt.Errorf("notify-hub returned %s (HTTP %d)", code, status)
		}
	}
	return fmt.Errorf("notify-hub returned HTTP %d", status)
}

func (d *Dispatcher) deliverNotifyHub(ctx context.Context, payload Payload, cfg NotifyHubConfig) error {
	notification := buildNotifyHubNotification(payload)
	idempotencyKey := truncateRunes("tickd-"+payload.Event+"-"+payload.Run.ID, notifyHubIdempotencyKeyLimit)
	return sendNotifyHubNotification(ctx, cfg, notification, idempotencyKey)
}

func sendNotifyHubNotification(ctx context.Context, cfg NotifyHubConfig, notification Notification, idempotencyKey string) error {
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultNotifyHubTimeout
	}
	body, err := json.Marshal(notification)
	if err != nil {
		return fmt.Errorf("marshal notify-hub notification: %w", err)
	}
	endpoint := strings.TrimRight(cfg.BaseURL, "/") + "/api/v1/notifications"
	client := &http.Client{
		Timeout: cfg.Timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		retryable, retryAfter, err := sendNotifyHubRequest(ctx, client, endpoint, cfg, body, idempotencyKey)
		if err == nil {
			return nil
		}
		lastErr = err
		if err := ctx.Err(); err != nil {
			return err
		}
		if !retryable || attempt == maxAttempts {
			return lastErr
		}
		delay := time.Duration(1<<uint(attempt-1)) * time.Second
		if retryAfter > delay {
			delay = retryAfter
		}
		if delay > notifyHubRetryAfterMax {
			delay = notifyHubRetryAfterMax
		}
		if !waitBeforeRetry(ctx, delay) {
			if err := ctx.Err(); err != nil {
				return err
			}
			return lastErr
		}
	}
	return lastErr
}

func sendNotifyHubRequest(ctx context.Context, client *http.Client, endpoint string, cfg NotifyHubConfig,
	body []byte, idempotencyKey string) (retryable bool, retryAfter time.Duration, err error) {
	reqCtx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return false, 0, fmt.Errorf("build notify-hub request failed")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "tickd/0.1")
	req.Header.Set("X-API-Key", cfg.SendKey)
	req.Header.Set("Idempotency-Key", idempotencyKey)

	resp, err := client.Do(req)
	if err != nil {
		var uerr *url.Error
		if errors.As(err, &uerr) && uerr.Err != nil {
			return true, 0, fmt.Errorf("send notify-hub notification: %w", uerr.Err)
		}
		return true, 0, fmt.Errorf("send notify-hub notification failed")
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, notifyHubResponseMaxBytes))
	if err != nil {
		return true, 0, fmt.Errorf("read notify-hub response failed: %w", err)
	}

	if resp.StatusCode == http.StatusCreated {
		var result struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(respBody, &result); err != nil {
			return false, 0, fmt.Errorf("notify-hub returned invalid response body")
		}
		switch result.Status {
		case "success", "skipped":
			return false, 0, nil
		case "partial", "failed", "processing":
			return false, 0, fmt.Errorf("notify-hub returned %s status", result.Status)
		default:
			return false, 0, fmt.Errorf("notify-hub returned invalid status")
		}
	}

	retryable = resp.StatusCode == http.StatusRequestTimeout ||
		resp.StatusCode == http.StatusTooManyRequests ||
		(resp.StatusCode >= 500 && resp.StatusCode <= 599)
	if retryable {
		return true, parseRetryAfter(resp.Header.Get("Retry-After")), notifyHubHTTPError(resp.StatusCode, respBody)
	}
	return false, 0, notifyHubHTTPError(resp.StatusCode, respBody)
}

func parseRetryAfter(value string) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	seconds, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		if errors.Is(err, strconv.ErrRange) && !strings.HasPrefix(value, "-") {
			return notifyHubRetryAfterMax
		}
		return 0
	}
	if seconds <= 0 {
		return 0
	}
	if seconds > int64(notifyHubRetryAfterMax/time.Second) {
		seconds = int64(notifyHubRetryAfterMax / time.Second)
	}
	return time.Duration(seconds) * time.Second
}
