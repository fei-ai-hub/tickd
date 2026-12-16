package alert

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"tickd/internal/config"
	"tickd/internal/logfile"
	"tickd/internal/metrics"
)

const (
	queueSize    = 100
	maxAttempts  = 3
	logTailBytes = 4 << 10

	targetWebhook   = "webhook"
	targetNotifyHub = "notify_hub"
)

// Payload is the JSON document sent to the alert webhook.
type Payload struct {
	Event      string   `json:"event"`
	OccurredAt string   `json:"occurred_at"`
	Task       TaskInfo `json:"task"`
	Run        RunInfo  `json:"run"`
	LogTail    string   `json:"log_tail,omitempty"`
}

// TaskInfo is the alert task summary.
type TaskInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

// RunInfo is the alert run summary.
type RunInfo struct {
	ID         string `json:"id"`
	Status     string `json:"status"`
	Attempt    int    `json:"attempt"`
	ExitCode   *int   `json:"exit_code,omitempty"`
	HTTPStatus *int   `json:"http_status,omitempty"`
	DurationMS int64  `json:"duration_ms"`
	Misfire    bool   `json:"misfire"`
}

// Dispatcher sends alerts to configured targets asynchronously with bounded retries.
type Dispatcher struct {
	cfg       config.Config
	logger    *slog.Logger
	metrics   *metrics.Metrics
	client    *http.Client
	queue     chan Payload
	notifyHub atomic.Pointer[NotifyHubConfig]
}

// New creates an alert dispatcher. A nil Dispatcher is valid and drops alerts.
func New(cfg config.Config, logger *slog.Logger, m *metrics.Metrics) *Dispatcher {
	if logger == nil {
		logger = slog.Default()
	}
	if cfg.AlertTimeout <= 0 {
		cfg.AlertTimeout = 10 * time.Second
	}
	d := &Dispatcher{
		cfg:     cfg,
		logger:  logger,
		metrics: m,
		client: &http.Client{
			Timeout: cfg.AlertTimeout,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		queue: make(chan Payload, queueSize),
	}
	return d
}

// Start launches the delivery worker until ctx is canceled.
func (d *Dispatcher) Start(ctx context.Context) {
	if d == nil {
		return
	}
	go d.loop(ctx)
}

// Enabled reports whether at least one alert target is configured.
func (d *Dispatcher) Enabled() bool {
	return d != nil && (d.cfg.AlertWebhookURL != "" || d.notifyHub.Load() != nil)
}

// Enqueue adds an alert without blocking. It returns false when alerts are
// disabled or the queue is full.
func (d *Dispatcher) Enqueue(payload Payload) bool {
	if !d.Enabled() {
		return false
	}
	select {
	case d.queue <- payload:
		return true
	default:
		// Keep the newest alerts: drop the oldest queued item and retry once.
		select {
		case <-d.queue:
		default:
		}
		select {
		case d.queue <- payload:
			d.logger.Warn("alert queue full, dropped oldest alert", "event", payload.Event, "run_id", payload.Run.ID)
			d.recordDropped()
			return true
		default:
			d.logger.Warn("alert queue full, dropping payload", "event", payload.Event, "run_id", payload.Run.ID)
			d.recordDropped()
			return false
		}
	}
}

func (d *Dispatcher) recordDropped() {
	if d.cfg.AlertWebhookURL != "" {
		d.recordDelivery(targetWebhook, "dropped")
	}
	if d.notifyHub.Load() != nil {
		d.recordDelivery(targetNotifyHub, "dropped")
	}
}

func (d *Dispatcher) recordDelivery(target, result string) {
	if d.metrics != nil {
		d.metrics.AlertDeliveries.WithLabelValues(target, result).Inc()
	}
}

// NewPayload builds a payload and loads the run log tail.
func NewPayload(event string, taskID, taskName, taskType string, runID, status string, attempt int,
	exitCode, httpStatus *int, durationMS int64, misfire bool, logDir, logPath string) Payload {
	payload := Payload{
		Event:      event,
		OccurredAt: time.Now().UTC().Format(time.RFC3339),
		Task:       TaskInfo{ID: taskID, Name: taskName, Type: taskType},
		Run: RunInfo{
			ID:         runID,
			Status:     status,
			Attempt:    attempt,
			ExitCode:   exitCode,
			HTTPStatus: httpStatus,
			DurationMS: durationMS,
			Misfire:    misfire,
		},
	}
	if logPath != "" {
		if full, err := logfile.Resolve(logDir, logPath); err == nil {
			if tail, err := logfile.TailBytes(full, logTailBytes); err == nil {
				payload.LogTail = string(tail)
			}
		}
	}
	return payload
}

func (d *Dispatcher) loop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case payload := <-d.queue:
			d.deliver(ctx, payload)
		}
	}
}

func (d *Dispatcher) deliver(ctx context.Context, payload Payload) {
	var wg sync.WaitGroup
	launch := func(target string, fn func(context.Context) error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if rec := recover(); rec != nil {
					d.logger.Error("alert delivery panic recovered", "target", target, "event", payload.Event, "run_id", payload.Run.ID, "panic", rec)
					d.recordDelivery(target, "failed")
				}
			}()
			if err := fn(ctx); err != nil {
				d.logger.Error("alert delivery failed", "target", target, "event", payload.Event, "run_id", payload.Run.ID, "error", err)
				d.recordDelivery(target, "failed")
				return
			}
			d.logger.Info("alert delivered", "target", target, "event", payload.Event, "run_id", payload.Run.ID)
			d.recordDelivery(target, "success")
		}()
	}

	if d.cfg.AlertWebhookURL != "" {
		launch(targetWebhook, func(ctx context.Context) error {
			return d.deliverWebhook(ctx, payload)
		})
	}
	if cfg := d.notifyHub.Load(); cfg != nil {
		cfgCopy := *cfg
		launch(targetNotifyHub, func(ctx context.Context) error {
			return d.deliverNotifyHub(ctx, payload, cfgCopy)
		})
	}
	wg.Wait()
}

func (d *Dispatcher) deliverWebhook(ctx context.Context, payload Payload) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal alert payload: %w", err)
	}
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := d.post(ctx, body); err != nil {
			lastErr = err
			if attempt == maxAttempts {
				break
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			delay := time.Duration(1<<uint(attempt-1)) * time.Second
			if !waitBeforeRetry(ctx, delay) {
				if err := ctx.Err(); err != nil {
					return err
				}
				return lastErr
			}
			continue
		}
		return nil
	}
	if lastErr == nil {
		lastErr = errors.New("alert webhook delivery failed")
	}
	return lastErr
}

// waitBeforeRetry waits for delay or until ctx is canceled. It returns false
// when the context is canceled before the delay elapses.
var waitBeforeRetry = func(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (d *Dispatcher) post(ctx context.Context, body []byte) error {
	reqCtx, cancel := context.WithTimeout(ctx, d.cfg.AlertTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, d.cfg.AlertWebhookURL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build alert request failed")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "tickd/0.1")
	if d.cfg.AlertWebhookSecret != "" {
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		mac := hmac.New(sha256.New, []byte(d.cfg.AlertWebhookSecret))
		mac.Write([]byte(ts))
		mac.Write([]byte("."))
		mac.Write(body)
		req.Header.Set("X-Tickd-Timestamp", ts)
		req.Header.Set("X-Tickd-Signature", hex.EncodeToString(mac.Sum(nil)))
	}
	resp, err := d.client.Do(req)
	if err != nil {
		var uerr *url.Error
		if errors.As(err, &uerr) && uerr.Err != nil {
			return fmt.Errorf("send alert: %w", uerr.Err)
		}
		return fmt.Errorf("send alert failed")
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("alert webhook returned status %d", resp.StatusCode)
	}
	return nil
}
