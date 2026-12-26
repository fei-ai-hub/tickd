package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"runtime/debug"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"tickd/internal/alert"
	"tickd/internal/clock"
	"tickd/internal/config"
	"tickd/internal/executor"
	"tickd/internal/logfile"
	"tickd/internal/metrics"
	"tickd/internal/model"
	"tickd/internal/runstate"
	"tickd/internal/store"
)

// Factory creates an executor for a task type.
type Factory func(model.TaskType) (executor.Executor, error)

// Runner claims queued runs and executes them with a bounded worker pool.
type Runner struct {
	store       *store.SQLiteStore
	cfg         config.Config
	clock       clock.Clock
	logger      *slog.Logger
	metrics     *metrics.Metrics
	alerts      *alert.Dispatcher
	state       *runstate.Manager
	factory     Factory
	wake        chan struct{}
	done        chan struct{}
	workersDone chan struct{}
	workersOnce sync.Once
	wg          sync.WaitGroup
}

// New creates a Runner.
func New(st *store.SQLiteStore, cfg config.Config, clk clock.Clock, logger *slog.Logger,
	m *metrics.Metrics, alerts *alert.Dispatcher, state *runstate.Manager, factory Factory) *Runner {
	if clk == nil {
		clk = clock.System{}
	}
	if logger == nil {
		logger = slog.Default()
	}
	if state == nil {
		state = runstate.New()
	}
	if factory == nil {
		factory = func(taskType model.TaskType) (executor.Executor, error) {
			return executor.New(taskType, cfg.WorkDir, cfg.HTTPAllowedHosts)
		}
	}
	return &Runner{
		store: st, cfg: cfg, clock: clk, logger: logger, metrics: m, alerts: alerts,
		state: state, factory: factory, wake: make(chan struct{}, 1), done: make(chan struct{}),
		workersDone: make(chan struct{}),
	}
}

// Wake nudges the dispatcher.
func (r *Runner) Wake() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Run dispatches queued runs until ctx is canceled.
func (r *Runner) Run(ctx context.Context) {
	defer close(r.done)
	sem := make(chan struct{}, r.cfg.MaxWorkers)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()

	for {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			return
		}
		claimed, err := r.store.ClaimNextRun(ctx, r.clock.Now().UTC())
		if err != nil {
			<-sem
			r.logger.Error("claim run failed", "error", err)
			if !r.wait(ctx, ticker) {
				return
			}
			continue
		}
		if claimed == nil {
			<-sem
			if !r.wait(ctx, ticker) {
				return
			}
			continue
		}
		if r.metrics != nil {
			r.metrics.WorkerBusy.Inc()
		}
		r.wg.Add(1)
		go func(run *model.TaskRun) {
			defer r.wg.Done()
			defer func() {
				<-sem
				if r.metrics != nil {
					r.metrics.WorkerBusy.Dec()
				}
			}()
			r.runWorker(run)
		}(claimed)
	}
}

func (r *Runner) wait(ctx context.Context, ticker *time.Ticker) bool {
	select {
	case <-ctx.Done():
		return false
	case <-ticker.C:
		return true
	case <-r.wake:
		return true
	}
}

// Wait blocks until the dispatcher loop and all workers finish, or ctx
// expires. It reports completion.
func (r *Runner) Wait(ctx context.Context) bool {
	select {
	case <-r.done:
	default:
		select {
		case <-r.done:
		case <-ctx.Done():
			return false
		}
	}
	r.workersOnce.Do(func() {
		go func() {
			r.wg.Wait()
			close(r.workersDone)
		}()
	})
	select {
	case <-r.workersDone:
		return true
	default:
	}
	select {
	case <-r.workersDone:
		return true
	case <-ctx.Done():
		return false
	}
}

func (r *Runner) runWorker(run *model.TaskRun) {
	defer func() {
		if rec := recover(); rec != nil {
			now := r.clock.Now().UTC()
			stack := debug.Stack()
			err := fmt.Errorf("panic: %v", rec)
			r.logger.Error("run panicked", "run_id", run.ID, "task_id", run.TaskID,
				"panic", rec, "stack", string(stack))
			var logSize int64
			var truncated bool
			if run.LogPath != "" {
				if full, err := logfile.Resolve(r.cfg.LogDir, run.LogPath); err == nil {
					if file, err := os.OpenFile(full, os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
						fmt.Fprintf(file, "[tickd] run panic: %v\n", rec)
						_ = file.Close()
					}
					if info, err := os.Stat(full); err == nil {
						logSize = info.Size()
						truncated = logSize >= r.cfg.LogMaxBytes
					}
				}
			}
			duration := int64(0)
			if run.StartedAt != nil {
				duration = now.Sub(*run.StartedAt).Milliseconds()
				if duration < 0 {
					duration = 0
				}
			}
			finish := store.RunFinish{
				Status: model.RunFailed, FinishedAt: now, DurationMS: duration,
				Error: truncate(err.Error(), 4096), Reason: "panic", LogPath: run.LogPath,
				LogSize: logSize, LogTruncated: truncated,
			}
			actual, finishErr := r.store.FinishRun(context.Background(), run.ID, finish)
			if finishErr != nil {
				r.logger.Error("finish panicked run", "run_id", run.ID, "error", finishErr)
				return
			}
			if r.metrics != nil {
				r.metrics.ObserveRun(string(actual), string(run.TaskType), time.Duration(duration)*time.Millisecond)
			}
			if actual != model.RunCanceled {
				r.maybeAlert(run, actual, executor.Result{Err: err}, finish, run.LogPath)
			}
		}
	}()
	r.execute(run)
}

func (r *Runner) execute(run *model.TaskRun) {
	start := r.clock.Now().UTC()
	var snapshot model.RunSnapshot
	if err := json.Unmarshal(run.ConfigSnapshot, &snapshot); err != nil {
		r.finish(run, model.RunFailed, start, start, nil, nil, fmt.Errorf("decode snapshot: %w", err), "", "", 0, false)
		return
	}
	timeout := time.Duration(snapshot.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = r.cfg.DefaultTimeout
	}

	relPath := logfile.NewRunPath(run.CreatedAt, run.ID)
	var file *os.File
	var writer *logfile.LimitedWriter
	if f, err := logfile.Create(r.cfg.LogDir, relPath); err != nil {
		r.logger.Error("create run log", "run_id", run.ID, "error", err)
		r.finish(run, model.RunFailed, start, start, nil, nil, err, "cannot create log file", "", 0, false)
		return
	} else {
		file = f
		writer = logfile.NewLimitedWriter(file, r.cfg.LogMaxBytes)
	}
	run.LogPath = relPath
	if err := r.store.SetRunLogPath(context.Background(), run.ID, relPath); err != nil {
		r.logger.Warn("record run log path", "run_id", run.ID, "error", err)
	}
	defer func() {
		if file != nil {
			_ = file.Close()
		}
	}()

	fmt.Fprintf(writer, "[tickd] run start run_id=%s task_id=%s task=%s type=%s attempt=%d trigger=%s scheduled_at=%s\n",
		run.ID, run.TaskID, run.TaskName, run.TaskType, run.Attempt, run.Trigger, run.ScheduledAt.Format(time.RFC3339))

	baseCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.state.Register(run.ID, cancel)
	defer r.state.Unregister(run.ID)

	if r.state.ShuttingDown() {
		r.finishWithLog(run, model.RunInterrupted, start, nil, nil, errors.New("process shutting down"), "shutdown", relPath, writer)
		return
	}
	latest, err := r.store.GetRun(context.Background(), run.ID)
	if err == nil && latest.CancelRequested {
		r.finishWithLog(run, model.RunCanceled, start, nil, nil, errors.New("cancel requested"), "manual_cancel", relPath, writer)
		return
	}

	exec, err := r.factory(run.TaskType)
	if err != nil {
		r.finishWithLog(run, model.RunFailed, start, nil, nil, err, "", relPath, writer)
		return
	}
	timeoutCtx, timeoutCancel := context.WithTimeout(baseCtx, timeout)
	defer timeoutCancel()

	execStart := r.clock.Now().UTC()
	result := exec.Execute(timeoutCtx, snapshot, writer)
	execEnd := r.clock.Now().UTC()
	duration := execEnd.Sub(execStart)

	status := model.RunSucceeded
	errMsg := ""
	reason := ""
	switch {
	case baseCtx.Err() != nil:
		if r.state.ShuttingDown() {
			status = model.RunInterrupted
			reason = "shutdown"
		} else {
			status = model.RunCanceled
			reason = "manual_cancel"
		}
		errMsg = "execution canceled"
	case errors.Is(timeoutCtx.Err(), context.DeadlineExceeded):
		status = model.RunTimedOut
		reason = "timeout"
		errMsg = fmt.Sprintf("execution exceeded %s", timeout)
	case result.Err != nil:
		status = model.RunFailed
		errMsg = truncate(result.Err.Error(), 4096)
	case result.ExitCode != nil && *result.ExitCode != 0:
		status = model.RunFailed
		errMsg = fmt.Sprintf("exit code %d", *result.ExitCode)
	}
	if result.Err != nil && status == model.RunFailed {
		errMsg = truncate(result.Err.Error(), 4096)
	}

	fmt.Fprintf(writer, "[tickd] run finish status=%s duration_ms=%d\n", status, duration.Milliseconds())
	if logErr := writer.Err(); logErr != nil {
		// A log write failure is an infrastructure error, not a reason to
		// re-run a command that may already have completed successfully.
		result.Retryable = false
		if status == model.RunSucceeded {
			status = model.RunFailed
			reason = "log_write_failed"
		}
		if errMsg == "" {
			errMsg = truncate(logErr.Error(), 4096)
		} else {
			errMsg = truncate(errMsg+"; log write failed: "+logErr.Error(), 4096)
		}
	}
	finish := store.RunFinish{
		Status:       status,
		FinishedAt:   execEnd,
		DurationMS:   duration.Milliseconds(),
		ExitCode:     result.ExitCode,
		HTTPStatus:   result.HTTPStatus,
		Error:        errMsg,
		Reason:       reason,
		LogPath:      relPath,
		LogSize:      writer.Written(),
		LogTruncated: writer.Truncated(),
	}
	retry := r.buildRetry(run, &snapshot, result, status)
	actual, retryQueued, finishErr := r.store.FinishRunWithRetry(
		context.Background(), run.ID, finish, retry, r.cfg.MaxQueue)
	if finishErr != nil {
		r.logger.Error("finish run", "run_id", run.ID, "error", finishErr)
	} else {
		status = actual
	}
	if err := file.Close(); err != nil {
		r.logger.Warn("close run log", "run_id", run.ID, "error", err)
	}
	file = nil
	if finishErr != nil {
		return
	}
	if r.metrics != nil {
		r.metrics.ObserveRun(string(status), string(run.TaskType), duration)
	}
	r.logger.Info("run finished", "run_id", run.ID, "task_id", run.TaskID,
		"task", run.TaskName, "status", status, "attempt", run.Attempt, "duration_ms", duration.Milliseconds())

	if retryQueued {
		r.Wake()
		r.logger.Info("retry queued", "run_id", retry.ID, "retry_of", run.ID, "attempt", retry.Attempt)
	} else {
		if retry != nil {
			r.logger.Info("retry not queued", "run_id", retry.ID, "retry_of", run.ID, "attempt", retry.Attempt)
		}
		r.maybeAlert(run, status, result, finish, relPath)
	}
}

func (r *Runner) finishWithLog(run *model.TaskRun, status model.RunStatus, start time.Time,
	exitCode, httpStatus *int, err error, reason, relPath string, writer *logfile.LimitedWriter) {
	now := r.clock.Now().UTC()
	msg := ""
	if err != nil {
		msg = truncate(err.Error(), 4096)
	}
	run.LogPath = relPath
	fmt.Fprintf(writer, "[tickd] run finish status=%s reason=%s error=%s\n", status, reason, msg)
	if logErr := writer.Err(); logErr != nil && msg == "" {
		msg = truncate(logErr.Error(), 4096)
	}
	finish := store.RunFinish{
		Status: status, FinishedAt: now, DurationMS: now.Sub(start).Milliseconds(),
		ExitCode: exitCode, HTTPStatus: httpStatus, Error: msg, Reason: reason,
		LogPath: relPath, LogSize: writer.Written(), LogTruncated: writer.Truncated(),
	}
	if actual, err := r.store.FinishRun(context.Background(), run.ID, finish); err != nil {
		r.logger.Error("finish run", "run_id", run.ID, "error", err)
	} else {
		status = actual
	}
	if r.metrics != nil {
		r.metrics.ObserveRun(string(status), string(run.TaskType), now.Sub(start))
	}
	r.maybeAlert(run, status, executor.Result{ExitCode: exitCode, HTTPStatus: httpStatus, Err: err}, finish, relPath)
}

func (r *Runner) finish(run *model.TaskRun, status model.RunStatus, start, end time.Time,
	exitCode, httpStatus *int, err error, reason, relPath string, logSize int64, truncated bool) {
	msg := ""
	if err != nil {
		msg = truncate(err.Error(), 4096)
	}
	run.LogPath = relPath
	finish := store.RunFinish{
		Status: status, FinishedAt: end, DurationMS: end.Sub(start).Milliseconds(),
		ExitCode: exitCode, HTTPStatus: httpStatus, Error: msg, Reason: reason,
		LogPath: relPath, LogSize: logSize, LogTruncated: truncated,
	}
	if actual, err := r.store.FinishRun(context.Background(), run.ID, finish); err != nil {
		r.logger.Error("finish run", "run_id", run.ID, "error", err)
	} else {
		status = actual
	}
	if r.metrics != nil {
		r.metrics.ObserveRun(string(status), string(run.TaskType), end.Sub(start))
	}
	r.maybeAlert(run, status, executor.Result{ExitCode: exitCode, HTTPStatus: httpStatus, Err: err}, finish, relPath)
}

func (r *Runner) buildRetry(run *model.TaskRun, snapshot *model.RunSnapshot, result executor.Result,
	status model.RunStatus) *model.TaskRun {
	if status != model.RunFailed && status != model.RunTimedOut {
		return nil
	}
	if status == model.RunFailed && !result.Retryable {
		return nil
	}
	if run.Attempt >= snapshot.MaxAttempts {
		return nil
	}
	backoff := retryBackoff(snapshot.RetryBackoffSeconds, run.Attempt)
	now := r.clock.Now().UTC()
	return &model.TaskRun{
		ID:                   newID(),
		TaskID:               run.TaskID,
		TaskName:             run.TaskName,
		TaskType:             run.TaskType,
		Trigger:              model.TriggerRetry,
		Attempt:              run.Attempt + 1,
		RetryOfRunID:         &run.ID,
		ScheduledAt:          now.Add(backoff),
		DispatchWhenDisabled: run.DispatchWhenDisabled,
		ConfigSnapshot:       run.ConfigSnapshot,
		CreatedAt:            now,
	}
}

func (r *Runner) maybeAlert(run *model.TaskRun, status model.RunStatus, result executor.Result,
	finish store.RunFinish, logPath string) {
	alertEnabled := true
	var snapshot model.RunSnapshot
	hasSnapshot := json.Unmarshal(run.ConfigSnapshot, &snapshot) == nil
	if hasSnapshot && snapshot.AlertEnabled != nil {
		alertEnabled = *snapshot.AlertEnabled
	}
	event := ""
	switch status {
	case model.RunSucceeded:
		if !hasSnapshot || snapshot.AlertOnSuccess == nil || !*snapshot.AlertOnSuccess {
			return
		}
		event = "run_succeeded"
	case model.RunFailed, model.RunTimedOut:
		event = "run_failed"
	case model.RunInterrupted:
		if !r.cfg.AlertOnInterrupted {
			return
		}
		event = "run_interrupted"
	default:
		return
	}
	payload := alert.NewPayload(event, run.TaskID, run.TaskName, string(run.TaskType),
		run.ID, string(status), run.Attempt, result.ExitCode, result.HTTPStatus,
		finish.DurationMS, run.Misfire, r.cfg.LogDir, logPath)
	alert.Trigger(context.Background(), r.store, r.alerts, payload, alertEnabled, r.logger)
}

func retryBackoff(baseSeconds, attempt int) time.Duration {
	if baseSeconds <= 0 {
		return 0
	}
	if attempt < 1 {
		attempt = 1
	}
	multiplier := int64(1)
	for i := 1; i < attempt; i++ {
		multiplier *= 2
		if multiplier > 3600 {
			multiplier = 3600
			break
		}
	}
	seconds := int64(baseSeconds) * multiplier
	if seconds > 3600 {
		seconds = 3600
	}
	// Add up to 20% jitter to avoid synchronized retries.
	if seconds > 0 {
		seconds += rand.Int64N(seconds/5 + 1)
	}
	return time.Duration(seconds) * time.Second
}

func truncate(value string, max int) string {
	if len(value) <= max {
		return value
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut]
}

func newID() string {
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.NewString()
	}
	return id.String()
}
