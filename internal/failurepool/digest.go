package failurepool

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"tickd/internal/alert"
	"tickd/internal/clock"
	"tickd/internal/config"
	"tickd/internal/metrics"
	"tickd/internal/model"
	"tickd/internal/store"
)

const (
	digestMaxListedTasks  = 20
	digestTitleMaxRunes   = 200
	digestContentMaxRunes = 100000
	digestErrorMaxRunes   = 1024
)

// DigestWorker evaluates the failure pool once per local date and sends one
// notify-hub digest when there are open failures.
type DigestWorker struct {
	store     *store.SQLiteStore
	cfg       config.Config
	clock     clock.Clock
	logger    *slog.Logger
	metrics   *metrics.Metrics
	alerts    *alert.Dispatcher
	signer    *ActionSigner
	enabled   bool
	location  *time.Location
	hour      int
	minute    int
	publicURL string
	done      chan struct{}
	startOnce sync.Once
}

func NewDigestWorker(st *store.SQLiteStore, cfg config.Config, clk clock.Clock,
	logger *slog.Logger, m *metrics.Metrics, alerts *alert.Dispatcher, signer *ActionSigner) (*DigestWorker, error) {
	if clk == nil {
		clk = clock.System{}
	}
	if logger == nil {
		logger = slog.Default()
	}
	timeValue := strings.TrimSpace(cfg.FailureDigestTime)
	if timeValue == "" {
		timeValue = "09:00"
	}
	hour, minute, err := parseDigestClock(timeValue)
	if err != nil {
		return nil, fmt.Errorf("invalid failure digest time: %w", err)
	}
	tz := strings.TrimSpace(cfg.FailureDigestTimezone)
	if tz == "" {
		tz = "Asia/Shanghai"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, fmt.Errorf("invalid failure digest timezone: %w", err)
	}
	publicURL := strings.TrimRight(strings.TrimSpace(cfg.PublicURL), "/")
	if cfg.FailureDigestEnabled {
		if publicURL == "" {
			return nil, errors.New("TICKD_PUBLIC_URL is required when failure digest is enabled")
		}
		if signer == nil {
			return nil, errors.New("failure action signer is required when failure digest is enabled")
		}
	}
	return &DigestWorker{
		store: st, cfg: cfg, clock: clk, logger: logger, metrics: m, alerts: alerts,
		signer: signer, enabled: cfg.FailureDigestEnabled, location: loc,
		hour: hour, minute: minute, publicURL: publicURL, done: make(chan struct{}),
	}, nil
}

func parseDigestClock(value string) (int, int, error) {
	if len(value) != 5 || value[2] != ':' {
		return 0, 0, errors.New("time must use HH:MM")
	}
	for _, index := range []int{0, 1, 3, 4} {
		if value[index] < '0' || value[index] > '9' {
			return 0, 0, errors.New("time must use HH:MM")
		}
	}
	hour := int(value[0]-'0')*10 + int(value[1]-'0')
	minute := int(value[3]-'0')*10 + int(value[4]-'0')
	if hour > 23 || minute > 59 {
		return 0, 0, errors.New("time must be a valid 24-hour clock value")
	}
	return hour, minute, nil
}

// Start launches the digest loop once. Disabled workers close done
// immediately so Wait treats them as stopped.
func (w *DigestWorker) Start(ctx context.Context) {
	if w == nil {
		return
	}
	w.startOnce.Do(func() {
		if !w.enabled {
			close(w.done)
			return
		}
		go func() {
			defer close(w.done)
			w.safeRunOnce(ctx, w.clock.Now().UTC())
			ticker := time.NewTicker(30 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					w.safeRunOnce(ctx, w.clock.Now().UTC())
				}
			}
		}()
	})
}

// Wait blocks until the worker exits or ctx expires.
func (w *DigestWorker) Wait(ctx context.Context) bool {
	if w == nil {
		return true
	}
	select {
	case <-w.done:
		return true
	default:
	}
	select {
	case <-w.done:
		return true
	case <-ctx.Done():
		return false
	}
}

func (w *DigestWorker) safeRunOnce(ctx context.Context, now time.Time) {
	defer func() {
		if rec := recover(); rec != nil {
			w.logger.Error("failure digest panic recovered", "panic", rec)
		}
	}()
	if err := w.RunOnce(ctx, now); err != nil && !errors.Is(err, context.Canceled) {
		w.logger.Error("failure digest failed", "error", err)
	}
}

// RunOnce evaluates the digest for the local date of now.
func (w *DigestWorker) RunOnce(ctx context.Context, now time.Time) error {
	if w == nil || !w.enabled {
		return nil
	}
	localNow := now.In(w.location)
	scheduled := time.Date(localNow.Year(), localNow.Month(), localNow.Day(), w.hour, w.minute, 0, 0, w.location)
	if localNow.Before(scheduled) {
		return nil
	}
	date := localNow.Format("2006-01-02")
	record, err := w.store.GetFailureDigestRun(ctx, date)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if err == nil {
		switch record.Status {
		case model.FailureDigestSent, model.FailureDigestFailed,
			model.FailureDigestSkipped, model.FailureDigestUnconfigured:
			return nil
		case model.FailureDigestSending:
			// Leftover from a crash: retry once with the same date idempotency key.
		}
	}

	if !w.alerts.NotifyHubConfigured() {
		return w.finishDigest(ctx, date, model.FailureDigestUnconfigured, 0, now, "failure digest unconfigured")
	}
	items, err := w.store.ListOpenFailurePool(ctx)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return w.finishDigest(ctx, date, model.FailureDigestSkipped, 0, now, "failure digest skipped")
	}
	notification, err := w.buildNotification(date, items, now)
	if err != nil {
		return err
	}
	if err := w.store.SaveFailureDigestRun(ctx, &model.FailureDigestRun{
		DigestDate: date, Status: model.FailureDigestSending, TaskCount: len(items),
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		return err
	}
	err = w.alerts.SendNotification(ctx, notification, "tickd-failure-digest-"+date)
	if err != nil {
		if ctx.Err() != nil {
			// Leave the sending record for startup recovery when shutting down.
			return ctx.Err()
		}
		if errors.Is(err, alert.ErrNotifyHubUnconfigured) {
			return w.finishDigest(ctx, date, model.FailureDigestUnconfigured, 0, now, "failure digest unconfigured")
		}
		failed := &model.FailureDigestRun{
			DigestDate: date, Status: model.FailureDigestFailed, TaskCount: len(items),
			Error: truncateDigestRunes(err.Error(), digestErrorMaxRunes), CreatedAt: now, UpdatedAt: now,
		}
		if saveErr := w.store.SaveFailureDigestRun(ctx, failed); saveErr != nil {
			return saveErr
		}
		w.observe("failed")
		w.logger.Error("failure digest delivery failed", "digest_date", date,
			"task_count", len(items), "result", "failed", "error", failed.Error)
		return nil
	}
	if err := w.store.SaveFailureDigestRun(ctx, &model.FailureDigestRun{
		DigestDate: date, Status: model.FailureDigestSent, TaskCount: len(items),
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		return err
	}
	w.observe("sent")
	w.logger.Info("failure digest sent", "digest_date", date, "task_count", len(items), "result", "sent")
	return nil
}

func (w *DigestWorker) finishDigest(ctx context.Context, date string, status model.FailureDigestStatus,
	taskCount int, now time.Time, message string) error {
	if err := w.store.SaveFailureDigestRun(ctx, &model.FailureDigestRun{
		DigestDate: date, Status: status, TaskCount: taskCount, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		return err
	}
	w.observe(string(status))
	level := slog.LevelInfo
	if status == model.FailureDigestUnconfigured {
		level = slog.LevelWarn
	}
	w.logger.Log(ctx, level, message, "digest_date", date, "task_count", taskCount, "result", string(status))
	return nil
}

func (w *DigestWorker) observe(result string) {
	if w.metrics != nil {
		w.metrics.ObserveFailureDigestResult(result)
	}
}

func (w *DigestWorker) buildNotification(date string, items []model.FailurePoolItem, now time.Time) (alert.Notification, error) {
	if w.signer == nil {
		return alert.Notification{}, errors.New("failure action signer is not configured")
	}
	notification := alert.Notification{
		Title:    truncateDigestRunes(fmt.Sprintf("[tickd] 每日异常任务汇总（%d 个待处理）", len(items)), digestTitleMaxRunes),
		Severity: "warning",
		Metadata: map[string]any{
			"source": "tickd", "event": "failure_digest",
			"digest_date": date, "task_count": len(items),
		},
	}
	var content strings.Builder
	fmt.Fprintf(&content, "日期：%s（%s）\n待处理：%d\n", date, w.location.String(), len(items))
	listed := len(items)
	if listed > digestMaxListedTasks {
		listed = digestMaxListedTasks
	}
	for i := 0; i < listed; i++ {
		item := items[i]
		fmt.Fprintf(&content, "\n%d. %s", i+1, item.TaskName)
		if item.GroupName != "" {
			fmt.Fprintf(&content, "（任务组：%s）", item.GroupName)
		}
		runID := ""
		if item.LatestRunID != nil {
			runID = *item.LatestRunID
		}
		ignoreToken, err := w.signer.Sign(model.FailurePoolActionIgnored, item.ID, item.TaskID, runID, now)
		if err != nil {
			return alert.Notification{}, fmt.Errorf("sign ignore token: %w", err)
		}
		handleToken, err := w.signer.Sign(model.FailurePoolActionHandled, item.ID, item.TaskID, runID, now)
		if err != nil {
			return alert.Notification{}, fmt.Errorf("sign handle token: %w", err)
		}
		fmt.Fprintf(&content, "\n状态：%s\n", item.Status)
		fmt.Fprintf(&content, "最近失败：%s\n", item.LastFailedAt.UTC().Format(time.RFC3339))
		fmt.Fprintf(&content, "连续失败：%d 次\n", item.FailureCount)
		fmt.Fprintf(&content, "错误摘要：%s\n", truncateDigestRunes(item.ErrorSummary, 512))
		fmt.Fprintf(&content, "查看详情：%s/ui/?view=failures\n", w.publicURL)
		fmt.Fprintf(&content, "忽略：%s/failure-action?token=%s\n", w.publicURL, ignoreToken)
		fmt.Fprintf(&content, "已处理：%s/failure-action?token=%s\n", w.publicURL, handleToken)
	}
	if len(items) > digestMaxListedTasks {
		fmt.Fprintf(&content, "\n还有 %d 个待处理任务，请打开完整失败任务池：%s/ui/?view=failures\n",
			len(items)-digestMaxListedTasks, w.publicURL)
	}
	fmt.Fprintf(&content, "\n完整失败任务池：%s/ui/?view=failures\n", w.publicURL)
	notification.Content = truncateDigestRunes(content.String(), digestContentMaxRunes)
	return notification, nil
}

func truncateDigestRunes(value string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= max {
		return value
	}
	return string(runes[:max])
}
