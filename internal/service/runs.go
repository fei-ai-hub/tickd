package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"tickd/internal/alert"
	"tickd/internal/logfile"
	"tickd/internal/model"
	"tickd/internal/store"
)

// ErrLogNotFound indicates that a run has no log or its file is missing.
var ErrLogNotFound = errors.New("run log not found")

// GetRun returns a run by ID.
func (s *Service) GetRun(ctx context.Context, id string) (*model.TaskRun, error) {
	return s.store.GetRun(ctx, id)
}

// ListRuns returns a page of runs.
func (s *Service) ListRuns(ctx context.Context, filter store.RunFilter) (store.Page[model.TaskRun], error) {
	return s.store.ListRuns(ctx, filter)
}

// RunSummary aggregates run counts and duration for the given scope filters.
func (s *Service) RunSummary(ctx context.Context, filter store.RunFilter) (store.RunSummary, error) {
	return s.store.RunSummary(ctx, filter)
}

// CancelRun cancels a queued run or requests cancellation of a running one.
func (s *Service) CancelRun(ctx context.Context, id string) (model.RunStatus, error) {
	status, err := s.store.RequestCancel(ctx, id, s.clock.Now().UTC())
	if err != nil {
		return "", err
	}
	if status == model.RunRunning {
		s.state.Cancel(id)
	}
	s.logger.Info("run cancel requested", "run_id", id, "status", status)
	return status, nil
}

// TailRunLog returns the last lines of a run log.
func (s *Service) TailRunLog(ctx context.Context, id string, lines int) ([]byte, error) {
	run, err := s.store.GetRun(ctx, id)
	if err != nil {
		return nil, err
	}
	if run.LogPath == "" {
		return nil, ErrLogNotFound
	}
	full, err := logfile.Resolve(s.cfg.LogDir, run.LogPath)
	if err != nil {
		return nil, err
	}
	data, err := logfile.TailLines(full, lines)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrLogNotFound
	}
	return data, err
}

// Ready verifies that the database is reachable.
func (s *Service) Ready(ctx context.Context) error {
	return s.store.Ping(ctx)
}

// RecoverInterrupted marks runs left by a previous process as interrupted and
// schedules retries for tasks explicitly marked idempotent.
func (s *Service) RecoverInterrupted(ctx context.Context) (int, error) {
	now := s.clock.Now().UTC()
	retryFor := func(run *model.TaskRun, now time.Time) *model.TaskRun {
		var snapshot model.RunSnapshot
		if err := json.Unmarshal(run.ConfigSnapshot, &snapshot); err != nil {
			s.logger.Error("decode interrupted run snapshot", "run_id", run.ID, "error", err)
			return nil
		}
		if !snapshot.Idempotent || run.Attempt >= snapshot.MaxAttempts {
			return nil
		}
		return &model.TaskRun{
			ID:                   newID(),
			TaskID:               run.TaskID,
			TaskName:             run.TaskName,
			TaskType:             run.TaskType,
			Trigger:              model.TriggerRetry,
			Attempt:              run.Attempt + 1,
			RetryOfRunID:         &run.ID,
			ScheduledAt:          now,
			DispatchWhenDisabled: run.DispatchWhenDisabled,
			ConfigSnapshot:       run.ConfigSnapshot,
			CreatedAt:            now,
		}
	}
	recovered, queuedRetries, err := s.store.RecoverRunningWithRetries(ctx, now, s.cfg.MaxQueue, retryFor)
	if err != nil {
		return 0, err
	}
	if queuedRetries > 0 {
		s.logger.Info("scheduled recovery retries", "count", queuedRetries)
		s.wakeDispatcher()
	}
	for i := range recovered {
		run := recovered[i].Run
		if run.Status == model.RunCanceled || run.CancelRequested {
			s.logger.Info("recovered canceled run", "run_id", run.ID, "task_id", run.TaskID)
			continue
		}
		s.logger.Warn("recovered run left running by previous process",
			"run_id", run.ID, "task_id", run.TaskID, "attempt", run.Attempt)
		if recovered[i].RetryQueued {
			s.logger.Info("interrupted run retry queued; deferring alert",
				"run_id", run.ID, "task_id", run.TaskID, "attempt", run.Attempt)
			continue
		}
		if s.cfg.AlertOnInterrupted {
			alertEnabled := true
			var snapshot model.RunSnapshot
			if err := json.Unmarshal(run.ConfigSnapshot, &snapshot); err == nil && snapshot.AlertEnabled != nil {
				alertEnabled = *snapshot.AlertEnabled
			}
			payload := alert.NewPayload("run_interrupted", run.TaskID, run.TaskName,
				string(run.TaskType), run.ID, string(model.RunInterrupted), run.Attempt,
				run.ExitCode, run.HTTPStatus, run.DurationMS, run.Misfire, s.cfg.LogDir, run.LogPath)
			alert.Trigger(ctx, s.store, s.alerts, payload, alertEnabled, s.logger)
		}
	}
	return len(recovered), nil
}

// RecoverPendingAlerts resolves alert statuses left pending by a process that
// stopped before the in-memory delivery queue finished.
func (s *Service) RecoverPendingAlerts(ctx context.Context) (int, error) {
	count, err := s.store.MarkPendingRunAlertsFailed(ctx)
	if err != nil {
		return 0, err
	}
	if count > 0 {
		s.logger.Warn("marked pending run alerts failed", "count", count)
	}
	return count, nil
}

// Purge removes terminal runs and logs beyond retention settings.
func (s *Service) Purge(ctx context.Context) (int, error) {
	now := s.clock.Now().UTC()
	var cutoff time.Time
	if s.cfg.RetentionDays > 0 {
		cutoff = now.AddDate(0, 0, -s.cfg.RetentionDays)
	}
	total := 0
	for batch := 0; batch < 100; batch++ {
		paths, err := s.store.PurgeRuns(ctx, cutoff, s.cfg.MaxRunsPerTask, 500)
		if err != nil {
			return total, err
		}
		for _, path := range paths {
			if err := logfile.Remove(s.cfg.LogDir, path); err != nil {
				s.logger.Warn("remove run log", "path", path, "error", err)
			}
		}
		total += len(paths)
		if len(paths) < 500 {
			break
		}
	}
	if total > 0 {
		if s.metrics != nil {
			s.metrics.PurgedRuns.Add(float64(total))
		}
		s.logger.Info("purged run history", "runs", total)
	}
	return total, nil
}

// CleanupOrphanLogs removes run logs older than 24 hours that have no matching
// database row.
func (s *Service) CleanupOrphanLogs(ctx context.Context) error {
	root := s.cfg.LogDir
	info, err := os.Stat(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat log directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("log path %s is not a directory", root)
	}
	cutoff := s.clock.Now().UTC().Add(-24 * time.Hour)
	removed := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".log") {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.ModTime().After(cutoff) {
			return nil
		}
		id := strings.TrimSuffix(d.Name(), ".log")
		exists, err := s.store.RunExists(ctx, id)
		if err != nil {
			return err
		}
		if exists {
			return nil
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		removed++
		return nil
	})
	if err != nil {
		return fmt.Errorf("cleanup orphan logs: %w", err)
	}
	if removed > 0 {
		s.logger.Info("removed orphan run logs", "count", removed)
	}
	return nil
}
