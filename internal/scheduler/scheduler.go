package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"tickd/internal/clock"
	"tickd/internal/config"
	"tickd/internal/metrics"
	"tickd/internal/model"
	"tickd/internal/schedule"
	"tickd/internal/snapshot"
	"tickd/internal/store"
)

// Scheduler turns due task schedules into queued runs.
type Scheduler struct {
	store   *store.SQLiteStore
	cfg     config.Config
	clock   clock.Clock
	logger  *slog.Logger
	metrics *metrics.Metrics
	notify  func()

	lastTick atomic.Int64
	done     chan struct{}
	wakeCh   chan struct{}
}

// New creates a Scheduler.
func New(st *store.SQLiteStore, cfg config.Config, clk clock.Clock, logger *slog.Logger,
	m *metrics.Metrics, wake func()) *Scheduler {
	if clk == nil {
		clk = clock.System{}
	}
	if logger == nil {
		logger = slog.Default()
	}
	if wake == nil {
		wake = func() {}
	}
	return &Scheduler{
		store: st, cfg: cfg, clock: clk, logger: logger, metrics: m,
		notify: wake, done: make(chan struct{}), wakeCh: make(chan struct{}, 1),
	}
}

// Wake asks the scheduler to tick immediately, for example after a task's
// schedule was changed through the API.
func (s *Scheduler) Wake() {
	select {
	case s.wakeCh <- struct{}{}:
	default:
	}
}

// Run ticks the scheduler until ctx is canceled.
func (s *Scheduler) Run(ctx context.Context) {
	defer close(s.done)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	s.runTick(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.runTick(ctx)
		case <-s.wakeCh:
			s.runTick(ctx)
		}
	}
}

func (s *Scheduler) runTick(ctx context.Context) {
	defer func() {
		if rec := recover(); rec != nil {
			s.logger.Error("scheduler panic recovered", "panic", rec)
		}
	}()
	now := s.clock.Now().UTC()
	if err := s.Tick(ctx, now); err != nil {
		s.logger.Error("scheduler tick failed", "error", err)
		return
	}
	s.lastTick.Store(now.UnixNano())
}

// Tick processes all due tasks at now. It is exported for deterministic tests.
func (s *Scheduler) Tick(ctx context.Context, now time.Time) error {
	tasks, err := s.store.ListDueTasks(ctx, now, 100)
	if err != nil {
		return err
	}
	maxLag := time.Duration(0)
	for i := range tasks {
		task := tasks[i]
		lag, err := s.tickTask(ctx, &task, now)
		if err != nil {
			s.logger.Error("schedule task", "task_id", task.ID, "name", task.Name, "error", err)
			continue
		}
		if lag > maxLag {
			maxLag = lag
		}
	}
	if s.metrics != nil {
		s.metrics.SchedulerTicks.Inc()
		s.metrics.SchedulerLag.Set(maxLag.Seconds())
	}
	return nil
}

func (s *Scheduler) tickTask(ctx context.Context, task *model.Task, now time.Time) (time.Duration, error) {
	if task.NextRunAt == nil {
		return 0, fmt.Errorf("due task has no next_run_at")
	}
	sched, err := schedule.New(*task)
	if err != nil {
		return 0, err
	}
	latest, err := sched.LatestAtOrBefore(ctx, *task.NextRunAt, now)
	if errors.Is(err, schedule.ErrTooManyMissed) {
		next, hasNext := sched.Next(now)
		var nextPtr *time.Time
		enabled := true
		if hasNext {
			next = next.UTC()
			nextPtr = &next
		} else {
			enabled = false
		}
		if _, advanceErr := s.store.AdvanceTaskSchedule(ctx, task.ID, *task.NextRunAt, task.Revision, nextPtr, enabled); advanceErr != nil {
			return 0, advanceErr
		}
		return 0, fmt.Errorf("%w; advanced without catch-up", err)
	}
	if err != nil {
		return 0, err
	}
	if latest.IsZero() {
		return 0, fmt.Errorf("no scheduled occurrence found")
	}

	// Misfire is determined from the original due time, not the latest
	// occurrence. Coalescing must not make a long outage look like a normal
	// on-time tick for frequent schedules.
	lag := now.Sub(*task.NextRunAt)
	missed := lag > s.cfg.MisfireGrace
	shouldRun := !missed
	misfire := false
	if missed {
		switch task.MisfirePolicy {
		case model.MisfireRunOnce:
			shouldRun = true
			misfire = true
		case model.MisfireSkip, "":
		default:
			return 0, fmt.Errorf("unknown misfire policy %q", task.MisfirePolicy)
		}
	}

	next, hasNext := sched.Next(latest)
	var nextPtr *time.Time
	enabled := true
	if hasNext {
		next = next.UTC()
		nextPtr = &next
	} else {
		enabled = false
	}

	if !shouldRun {
		// A once task has no further occurrence: advancing the schedule would
		// silently lose the only run it will ever have. Record the skip so
		// operators can see why the task never ran.
		if !hasNext && task.ScheduleKind == model.ScheduleOnce {
			snapshotData, err := snapshot.Build(task)
			if err != nil {
				return 0, err
			}
			scheduledAt := (*task.NextRunAt).UTC()
			skipped := &model.TaskRun{
				ID:                   newRunID(),
				TaskID:               task.ID,
				TaskName:             task.Name,
				TaskType:             task.Type,
				Trigger:              model.TriggerSchedule,
				Attempt:              1,
				ScheduledAt:          scheduledAt,
				Misfire:              true,
				DispatchWhenDisabled: true,
				ConfigSnapshot:       snapshotData,
				CreatedAt:            now,
			}
			created, err := s.store.SkipScheduledRun(ctx, task.ID, *task.NextRunAt, task.Revision, nextPtr, enabled, skipped, "misfire")
			if err != nil {
				return 0, err
			}
			if created {
				s.logger.Info("once task skipped after misfire", "task_id", task.ID,
					"scheduled_at", scheduledAt.Format(time.RFC3339))
			}
			return lag, nil
		}
		created, err := s.store.AdvanceTaskSchedule(ctx, task.ID, *task.NextRunAt, task.Revision, nextPtr, enabled)
		if err != nil {
			return 0, err
		}
		if !created {
			s.logger.Debug("task schedule changed before advancement", "task_id", task.ID)
		}
		return lag, nil
	}

	scheduledAt := latest.UTC()
	if !misfire && task.JitterSeconds > 0 {
		scheduledAt = scheduledAt.Add(jitter(task.JitterSeconds))
	}
	snapshotData, err := snapshot.Build(task)
	if err != nil {
		return 0, err
	}
	run := &model.TaskRun{
		ID:                   newRunID(),
		TaskID:               task.ID,
		TaskName:             task.Name,
		TaskType:             task.Type,
		Trigger:              model.TriggerSchedule,
		Attempt:              1,
		ScheduledAt:          scheduledAt,
		Misfire:              misfire,
		DispatchWhenDisabled: !hasNext,
		ConfigSnapshot:       snapshotData,
		CreatedAt:            now,
	}
	created, status, err := s.store.EnqueueScheduledRun(ctx, task.ID, *task.NextRunAt, task.Revision, nextPtr, enabled, run, s.cfg.MaxQueue)
	if err != nil {
		return 0, err
	}
	if !created {
		return lag, nil
	}
	if status == model.RunQueued {
		s.notify()
	}
	return lag, nil
}

// Wait blocks until the scheduler loop exits or ctx expires.
func (s *Scheduler) Wait(ctx context.Context) bool {
	select {
	case <-s.done:
		return true
	default:
	}
	select {
	case <-s.done:
		return true
	case <-ctx.Done():
		return false
	}
}

// Ready reports whether the scheduler has ticked recently.
func (s *Scheduler) Ready(now time.Time) bool {
	last := s.lastTick.Load()
	if last == 0 {
		return false
	}
	return now.Sub(time.Unix(0, last)) < 5*time.Second
}

func jitter(seconds int) time.Duration {
	if seconds <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(seconds)*1000+1)) * time.Millisecond
}

func newRunID() string {
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.NewString()
	}
	return id.String()
}
