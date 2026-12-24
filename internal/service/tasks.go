package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"tickd/internal/executor"
	"tickd/internal/logfile"
	"tickd/internal/model"
	"tickd/internal/schedule"
	"tickd/internal/snapshot"
	"tickd/internal/store"
)

var taskNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]{0,63}$`)

// CreateTask creates and validates a new task.
func (s *Service) CreateTask(ctx context.Context, input CreateTaskInput) (*model.Task, error) {
	groupID := normalizeGroupID(input.GroupID)
	group, err := s.loadTaskGroupRef(ctx, groupID)
	if err != nil {
		return nil, err
	}
	input.GroupID = groupID
	task, err := s.buildTask(input, s.clock.Now().UTC())
	if err != nil {
		return nil, err
	}
	if group != nil {
		task.GroupName = group.Name
	}
	if err := s.store.CreateTask(ctx, task); err != nil {
		return nil, err
	}
	s.logger.Info("task created", "task_id", task.ID, "name", task.Name, "type", task.Type)
	s.wakeDispatcher()
	return task, nil
}

// normalizeGroupID trims a task group reference and treats empty values as
// ungrouped.
func normalizeGroupID(raw *string) *string {
	if raw == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*raw)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

// loadTaskGroupRef resolves a normalized group reference to an existing group.
func (s *Service) loadTaskGroupRef(ctx context.Context, groupID *string) (*model.TaskGroup, error) {
	if groupID == nil {
		return nil, nil
	}
	group, err := s.store.GetTaskGroup(ctx, *groupID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, invalid("group_id", "task group not found")
	}
	if err != nil {
		return nil, fmt.Errorf("load task group: %w", err)
	}
	return group, nil
}

// validateTaskGroupRef verifies that a normalized group reference exists.
func (s *Service) validateTaskGroupRef(ctx context.Context, groupID *string) error {
	_, err := s.loadTaskGroupRef(ctx, groupID)
	return err
}

// buildTask constructs and validates a task without persisting it.
func (s *Service) buildTask(input CreateTaskInput, now time.Time) (*model.Task, error) {
	task := &model.Task{
		ID:                  newID(),
		Name:                strings.TrimSpace(input.Name),
		Description:         strings.TrimSpace(input.Description),
		GroupID:             input.GroupID,
		Type:                input.Type,
		Config:              append(json.RawMessage(nil), input.Config...),
		ScheduleKind:        input.Schedule.Kind,
		CronExpr:            strings.TrimSpace(input.Schedule.Cron),
		IntervalSeconds:     input.Schedule.IntervalSeconds,
		RunAt:               input.Schedule.RunAt,
		Timezone:            input.Schedule.Timezone,
		Enabled:             true,
		AlertEnabled:        true,
		MisfirePolicy:       model.MisfireSkip,
		ConcurrencyPolicy:   model.ConcurrencyForbid,
		TimeoutSeconds:      int(s.cfg.DefaultTimeout.Seconds()),
		MaxAttempts:         1,
		RetryBackoffSeconds: 30,
		JitterSeconds:       0,
		Revision:            1,
		Paused:              false,
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	if task.Timezone == "" {
		task.Timezone = "UTC"
	}
	if input.TimeoutSeconds != nil {
		task.TimeoutSeconds = *input.TimeoutSeconds
	}
	if input.MaxAttempts != nil {
		task.MaxAttempts = *input.MaxAttempts
	}
	if input.RetryBackoffSeconds != nil {
		task.RetryBackoffSeconds = *input.RetryBackoffSeconds
	}
	if input.JitterSeconds != nil {
		task.JitterSeconds = *input.JitterSeconds
	}
	if input.ConcurrencyPolicy != nil {
		task.ConcurrencyPolicy = *input.ConcurrencyPolicy
	}
	if input.MisfirePolicy != nil {
		task.MisfirePolicy = *input.MisfirePolicy
	}
	if input.Idempotent != nil {
		task.Idempotent = *input.Idempotent
	}
	if input.AlertEnabled != nil {
		task.AlertEnabled = *input.AlertEnabled
	}
	if input.AlertOnSuccess != nil {
		task.AlertOnSuccess = *input.AlertOnSuccess
	}
	if task.RunAt != nil {
		t := task.RunAt.UTC()
		task.RunAt = &t
	}

	if err := s.validateTask(task); err != nil {
		return nil, err
	}
	next, err := s.computeNext(task, now)
	if err != nil {
		return nil, err
	}
	task.NextRunAt = &next
	return task, nil
}

// UpdateTask applies a partial update using an optimistic next_run_at check.
func (s *Service) UpdateTask(ctx context.Context, id string, input UpdateTaskInput) (*model.Task, error) {
	current, err := s.store.GetTask(ctx, id)
	if err != nil {
		return nil, err
	}
	updated := *current
	updated.UpdatedAt = s.clock.Now().UTC()

	if input.Name != nil {
		updated.Name = strings.TrimSpace(*input.Name)
	}
	if input.Description != nil {
		updated.Description = strings.TrimSpace(*input.Description)
	}
	if input.Type != nil {
		updated.Type = *input.Type
	}
	scheduleChanged := false
	if input.Schedule != nil {
		previous := *current
		updated.ScheduleKind = input.Schedule.Kind
		updated.CronExpr = strings.TrimSpace(input.Schedule.Cron)
		updated.IntervalSeconds = input.Schedule.IntervalSeconds
		updated.RunAt = input.Schedule.RunAt
		if updated.RunAt != nil {
			t := updated.RunAt.UTC()
			updated.RunAt = &t
		}
		updated.Timezone = input.Schedule.Timezone
		if updated.Timezone == "" {
			updated.Timezone = "UTC"
		}
		scheduleChanged = updated.ScheduleKind != previous.ScheduleKind ||
			updated.CronExpr != previous.CronExpr ||
			updated.IntervalSeconds != previous.IntervalSeconds ||
			updated.Timezone != previous.Timezone ||
			(updated.RunAt == nil) != (previous.RunAt == nil) ||
			(updated.RunAt != nil && !updated.RunAt.Equal(*previous.RunAt))
	}
	if input.Config != nil {
		updated.Config = append(json.RawMessage(nil), (*input.Config)...)
	}
	if input.TimeoutSeconds != nil {
		updated.TimeoutSeconds = *input.TimeoutSeconds
	}
	if input.MaxAttempts != nil {
		updated.MaxAttempts = *input.MaxAttempts
	}
	if input.RetryBackoffSeconds != nil {
		updated.RetryBackoffSeconds = *input.RetryBackoffSeconds
	}
	if input.JitterSeconds != nil {
		updated.JitterSeconds = *input.JitterSeconds
	}
	if input.ConcurrencyPolicy != nil {
		updated.ConcurrencyPolicy = *input.ConcurrencyPolicy
	}
	if input.MisfirePolicy != nil {
		updated.MisfirePolicy = *input.MisfirePolicy
	}
	if input.Idempotent != nil {
		updated.Idempotent = *input.Idempotent
	}
	if input.AlertEnabled != nil {
		updated.AlertEnabled = *input.AlertEnabled
	}
	if input.AlertOnSuccess != nil {
		updated.AlertOnSuccess = *input.AlertOnSuccess
	}
	if input.GroupIDSet {
		groupID := normalizeGroupID(input.GroupID)
		if err := s.validateTaskGroupRef(ctx, groupID); err != nil {
			return nil, err
		}
		updated.GroupID = groupID
	}

	wasEnabled := current.Enabled
	wasPaused := current.Paused
	if input.Enabled != nil {
		updated.Enabled = *input.Enabled
		updated.Paused = !*input.Enabled
	}
	if err := s.validateTask(&updated); err != nil {
		return nil, err
	}

	recompute := scheduleChanged || (!wasEnabled && updated.Enabled) || (updated.NextRunAt == nil && updated.Enabled)
	if recompute {
		next, err := s.computeNext(&updated, updated.UpdatedAt)
		if err != nil {
			return nil, err
		}
		updated.NextRunAt = &next
	}
	skipReason := ""
	if updated.Paused && !wasPaused {
		skipReason = "task_disabled"
	}
	if err := s.store.UpdateTask(ctx, &updated, current.Revision, current.NextRunAt, skipReason, updated.UpdatedAt); err != nil {
		return nil, err
	}
	result, err := s.store.GetTask(ctx, id)
	if err != nil {
		return nil, err
	}
	s.logger.Info("task updated", "task_id", updated.ID, "name", updated.Name,
		"revision", updated.Revision, "enabled", updated.Enabled, "paused", updated.Paused)
	s.wakeDispatcher()
	return result, nil
}

// GetTask returns one active task.
func (s *Service) GetTask(ctx context.Context, id string) (*model.Task, error) {
	return s.store.GetTask(ctx, id)
}

// ListTasks returns a page of active tasks.
func (s *Service) ListTasks(ctx context.Context, filter store.TaskFilter) (store.Page[model.Task], error) {
	return s.store.ListTasks(ctx, filter)
}

// DeleteTask soft-deletes a task and cancels its queued runs.
func (s *Service) DeleteTask(ctx context.Context, id string) error {
	current, err := s.store.GetTask(ctx, id)
	if err != nil {
		return err
	}
	now := s.clock.Now().UTC()
	paths, err := s.store.SoftDeleteTask(ctx, id, now)
	if err != nil {
		return err
	}
	for _, path := range paths {
		if err := logfile.Remove(s.cfg.LogDir, path); err != nil {
			s.logger.Warn("remove run log", "path", path, "error", err)
		}
	}
	if current.Type == model.TaskTypeShell {
		if workdir, err := executor.TaskWorkdir(s.cfg.WorkDir, id); err != nil {
			s.logger.Warn("resolve task workdir for cleanup", "task_id", id, "error", err)
		} else if !s.canCleanAutoWorkdir(current, workdir) {
			s.logger.Info("skip removing task workdir with explicit custom config",
				"task_id", id, "workdir", workdir)
		} else if err := os.RemoveAll(workdir); err != nil {
			s.logger.Warn("remove task workdir", "task_id", id, "workdir", workdir, "error", err)
		}
	}
	s.logger.Info("task deleted", "task_id", id, "removed_logs", len(paths))
	s.wakeDispatcher()
	return nil
}

// canCleanAutoWorkdir reports whether the task's auto workdir is not covered
// by an explicit custom workdir override. It defaults to false when config
// cannot be safely inspected so deletion never removes unknown custom data.
func (s *Service) canCleanAutoWorkdir(task *model.Task, autoDir string) bool {
	if task == nil || task.Type != model.TaskTypeShell {
		return false
	}
	parsed, err := executor.ParseConfig(task.Type, task.Config)
	if err != nil {
		s.logger.Warn("parse task config for workdir cleanup", "task_id", task.ID, "error", err)
		return false
	}
	shell, ok := parsed.(executor.ShellConfig)
	if !ok {
		return false
	}
	root := filepath.Clean(s.cfg.WorkDir)
	if shell.Workdir == "" || filepath.Clean(shell.Workdir) == root {
		return true
	}
	custom := filepath.Clean(shell.Workdir)
	if !filepath.IsAbs(custom) {
		return false
	}
	rel, err := filepath.Rel(autoDir, custom)
	if err != nil {
		return false
	}
	if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
		return false
	}
	return true
}

// PauseTask stops future scheduled runs and skips queued runs.
func (s *Service) PauseTask(ctx context.Context, id string) (*model.Task, error) {
	current, err := s.store.GetTask(ctx, id)
	if err != nil {
		return nil, err
	}
	if current.Paused {
		return current, nil
	}
	now := s.clock.Now().UTC()
	updated := *current
	updated.Enabled = false
	updated.Paused = true
	updated.UpdatedAt = now
	if err := s.store.UpdateTask(ctx, &updated, current.Revision, current.NextRunAt, "task_disabled", now); err != nil {
		return nil, err
	}
	s.logger.Info("task paused", "task_id", id)
	s.wakeDispatcher()
	return &updated, nil
}

// ResumeTask enables a task and computes the next run from now without a
// catch-up run.
func (s *Service) ResumeTask(ctx context.Context, id string) (*model.Task, error) {
	current, err := s.store.GetTask(ctx, id)
	if err != nil {
		return nil, err
	}
	if current.Enabled && !current.Paused {
		return current, nil
	}
	now := s.clock.Now().UTC()
	updated := *current
	updated.Enabled = true
	updated.Paused = false
	updated.UpdatedAt = now
	next, err := s.computeNext(&updated, now)
	if err != nil {
		return nil, err
	}
	updated.NextRunAt = &next
	if err := s.store.UpdateTask(ctx, &updated, current.Revision, current.NextRunAt, "", now); err != nil {
		return nil, err
	}
	s.logger.Info("task resumed", "task_id", id)
	s.wakeDispatcher()
	return &updated, nil
}

// TriggerTask creates a manual run using the current task definition.
func (s *Service) TriggerTask(ctx context.Context, id string) (*model.TaskRun, error) {
	task, err := s.store.GetTask(ctx, id)
	if err != nil {
		return nil, err
	}
	now := s.clock.Now().UTC()
	snapshot, err := snapshot.Build(task)
	if err != nil {
		return nil, err
	}
	run := &model.TaskRun{
		ID:                   newID(),
		TaskID:               task.ID,
		TaskName:             task.Name,
		TaskType:             task.Type,
		Trigger:              model.TriggerManual,
		Status:               model.RunQueued,
		Attempt:              1,
		ScheduledAt:          now,
		DispatchWhenDisabled: true,
		ConfigSnapshot:       snapshot,
		CreatedAt:            now,
	}
	if err := s.store.CreateManualRun(ctx, run, task.Revision, s.cfg.MaxQueue); err != nil {
		return nil, err
	}
	s.wakeDispatcher()
	s.logger.Info("manual run queued", "task_id", task.ID, "run_id", run.ID)
	return run, nil
}

func (s *Service) validateTask(task *model.Task) error {
	if !taskNamePattern.MatchString(task.Name) {
		return invalid("name", "name must be 1-64 characters using letters, numbers, dot, dash or underscore, and must not start with a dot")
	}
	if len(task.Description) > 4096 {
		return invalid("description", "description must not exceed 4096 characters")
	}
	if task.Type != model.TaskTypeShell && task.Type != model.TaskTypeHTTP {
		return invalid("type", "type must be shell or http")
	}
	if task.Timezone == "" {
		task.Timezone = "UTC"
	}
	if _, err := time.LoadLocation(task.Timezone); err != nil {
		return invalidSchedule("schedule.timezone", fmt.Sprintf("invalid timezone %q", task.Timezone))
	}
	switch task.ScheduleKind {
	case model.ScheduleCron:
		if strings.TrimSpace(task.CronExpr) == "" {
			return invalidSchedule("schedule.cron", "cron expression is required")
		}
		if len(task.CronExpr) > 256 {
			return invalidSchedule("schedule.cron", "cron expression is too long")
		}
		if _, err := schedule.ParseCron(task.CronExpr, time.UTC); err != nil {
			return invalidSchedule("schedule.cron", err.Error())
		}
	case model.ScheduleInterval:
		if task.IntervalSeconds < 1 || task.IntervalSeconds > 365*24*3600 {
			return invalidSchedule("schedule.interval_seconds", "interval_seconds must be between 1 and 31536000")
		}
	case model.ScheduleOnce:
		if task.RunAt == nil {
			return invalidSchedule("schedule.run_at", "run_at is required for once schedules")
		}
	default:
		return invalidSchedule("schedule.kind", "schedule kind must be cron, interval or once")
	}
	maxTimeout := int(s.cfg.MaxTimeout.Seconds())
	if task.TimeoutSeconds < 1 || task.TimeoutSeconds > maxTimeout {
		return invalid("timeout_seconds", fmt.Sprintf("timeout_seconds must be between 1 and %d", maxTimeout))
	}
	if task.MaxAttempts < 1 || task.MaxAttempts > 10 {
		return invalid("max_attempts", "max_attempts must be between 1 and 10")
	}
	if task.RetryBackoffSeconds < 0 || task.RetryBackoffSeconds > 3600 {
		return invalid("retry_backoff_seconds", "retry_backoff_seconds must be between 0 and 3600")
	}
	if task.JitterSeconds < 0 || task.JitterSeconds > 3600 {
		return invalid("jitter_seconds", "jitter_seconds must be between 0 and 3600")
	}
	if task.ConcurrencyPolicy != model.ConcurrencyForbid && task.ConcurrencyPolicy != model.ConcurrencyAllow {
		return invalid("concurrency_policy", "concurrency_policy must be forbid or allow")
	}
	if task.MisfirePolicy != model.MisfireSkip && task.MisfirePolicy != model.MisfireRunOnce {
		return invalid("misfire_policy", "misfire_policy must be skip or run_once")
	}
	if len(task.Config) == 0 || string(task.Config) == "null" {
		return invalid("config", "config is required")
	}
	if err := executor.ValidateConfig(task.Type, task.Config, s.cfg.WorkDir, s.cfg.HTTPAllowedHosts); err != nil {
		return invalid("config", err.Error())
	}
	return nil
}

func (s *Service) computeNext(task *model.Task, now time.Time) (time.Time, error) {
	sched, err := schedule.New(*task)
	if err != nil {
		return time.Time{}, invalidSchedule("schedule", err.Error())
	}
	next, err := sched.FirstAfter(now)
	if err != nil {
		return time.Time{}, invalidSchedule("schedule", err.Error())
	}
	return next.UTC(), nil
}

func newID() string {
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.NewString()
	}
	return id.String()
}
