package alert

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	notifyHubRetryAfterMax       = 30 * time.Second
	notifyHubIdempotencyKeyLimit = 200
)

// NotifyHubConfig configures the notify-hub alert target.
type NotifyHubConfig struct {
	BaseURL  string
	SendKey  string
	Channels []string
	Timeout  time.Duration
}

type notifyHubNotification struct {
	Title    string         `json:"title"`
	Content  string         `json:"content"`
	Severity string         `json:"severity"`
	Metadata map[string]any `json:"metadata"`
	Channels []string       `json:"channels"`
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
	stored.Channels = make([]string, len(cfg.Channels))
	copy(stored.Channels, cfg.Channels)
	if stored.Timeout <= 0 {
		stored.Timeout = defaultNotifyHubTimeout
	}
	d.notifyHub.Store(&stored)
}

func buildNotifyHubNotification(payload Payload, channels []string) notifyHubNotification {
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

	channelsCopy := make([]string, len(channels))
	copy(channelsCopy, channels)

	return notifyHubNotification{
		Title:    title,
		Content:  truncateRunes(content.String(), notifyHubContentMaxRunes),
		Severity: notifyHubSeverity(payload.Event),
		Metadata: metadata,
		Channels: channelsCopy,
	}
}

func notifyHubSeverity(event string) string {
	switch event {
	case "run_failed":
		return "critical"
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

func (d *Dispatcher) deliverNotifyHub(ctx context.Context, payload Payload, cfg NotifyHubConfig) error {
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultNotifyHubTimeout
	}
	notification := buildNotifyHubNotification(payload, cfg.Channels)
	body, err := json.Marshal(notification)
	if err != nil {
		return fmt.Errorf("marshal notify-hub notification: %w", err)
	}

	endpoint := strings.TrimRight(cfg.BaseURL, "/") + "/api/v1/notifications"
	idempotencyKey := truncateRunes("tickd-"+payload.Event+"-"+payload.Run.ID, notifyHubIdempotencyKeyLimit)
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
		case "success":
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
		return true, parseRetryAfter(resp.Header.Get("Retry-After")), fmt.Errorf("notify-hub returned HTTP %d", resp.StatusCode)
	}
	return false, 0, fmt.Errorf("notify-hub returned HTTP %d", resp.StatusCode)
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
