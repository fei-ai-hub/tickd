package schedule

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/robfig/cron/v3"

	"tickd/internal/model"
)

const maxCatchUpIterations = 2_000_000

// ErrTooManyMissed is returned when catching up a cron task would require an
// unreasonable number of iterations.
var ErrTooManyMissed = errors.New("too many missed schedule occurrences")

// Schedule calculates run times for one task.
type Schedule struct {
	kind     model.ScheduleKind
	cron     cron.Schedule
	location *time.Location
	interval time.Duration
	runAt    time.Time
}

// New builds a schedule from a task definition.
func New(task model.Task) (*Schedule, error) {
	loc, err := time.LoadLocation(task.Timezone)
	if err != nil {
		return nil, fmt.Errorf("invalid timezone %q: %w", task.Timezone, err)
	}
	s := &Schedule{kind: task.ScheduleKind, location: loc}
	switch task.ScheduleKind {
	case model.ScheduleCron:
		spec, err := ParseCron(task.CronExpr, loc)
		if err != nil {
			return nil, err
		}
		s.cron = spec
	case model.ScheduleInterval:
		if task.IntervalSeconds < 1 || task.IntervalSeconds > 365*24*3600 {
			return nil, fmt.Errorf("interval_seconds must be between 1 and 31536000")
		}
		s.interval = time.Duration(task.IntervalSeconds) * time.Second
	case model.ScheduleOnce:
		if task.RunAt == nil {
			return nil, fmt.Errorf("run_at is required for once schedules")
		}
		s.runAt = task.RunAt.UTC()
	default:
		return nil, fmt.Errorf("unsupported schedule kind %q", task.ScheduleKind)
	}
	return s, nil
}

// ParseCron parses a standard five-field cron expression in loc. Descriptors
// such as @every are rejected so the API accepts exactly one cron dialect.
func ParseCron(expr string, loc *time.Location) (cron.Schedule, error) {
	parsed, err := cron.ParseStandard(expr)
	if err != nil {
		return nil, fmt.Errorf("invalid cron expression: %w", err)
	}
	spec, ok := parsed.(*cron.SpecSchedule)
	if !ok {
		return nil, fmt.Errorf("cron expression must use the five-field standard format")
	}
	spec.Location = loc
	return spec, nil
}

// Validate checks a task's schedule fields without executing it.
func Validate(task model.Task) error {
	_, err := New(task)
	return err
}

// Next returns the first scheduled time strictly after after.
func (s *Schedule) Next(after time.Time) (time.Time, bool) {
	switch s.kind {
	case model.ScheduleCron:
		next := s.cron.Next(after)
		if next.IsZero() {
			return next, false
		}
		return s.skipFallbackDuplicate(after, next), true
	case model.ScheduleInterval:
		return after.Add(s.interval), true
	case model.ScheduleOnce:
		if after.Before(s.runAt) {
			return s.runAt, true
		}
		return time.Time{}, false
	default:
		return time.Time{}, false
	}
}

// FirstAfter returns the first scheduled time after now. For once schedules,
// a run_at in the past is an error.
func (s *Schedule) FirstAfter(now time.Time) (time.Time, error) {
	switch s.kind {
	case model.ScheduleOnce:
		if !s.runAt.After(now) {
			return time.Time{}, fmt.Errorf("run_at must be in the future")
		}
		return s.runAt, nil
	default:
		next, ok := s.Next(now)
		if !ok {
			return time.Time{}, fmt.Errorf("schedule has no next run")
		}
		return next, nil
	}
}

// LatestAtOrBefore finds the most recent scheduled time at or before now,
// starting at from. It coalesces multiple missed occurrences to the latest one.
func (s *Schedule) LatestAtOrBefore(ctx context.Context, from, now time.Time) (time.Time, error) {
	if from.After(now) {
		return time.Time{}, nil
	}
	switch s.kind {
	case model.ScheduleInterval:
		elapsed := now.Sub(from)
		steps := int64(elapsed / s.interval)
		return from.Add(time.Duration(steps) * s.interval), nil
	case model.ScheduleOnce:
		return from.UTC(), nil
	case model.ScheduleCron:
		var latest time.Time
		current := from
		for i := 0; i < maxCatchUpIterations; i++ {
			if i%1024 == 0 {
				if err := ctx.Err(); err != nil {
					return time.Time{}, err
				}
			}
			if current.After(now) {
				break
			}
			latest = current
			next, ok := s.Next(current)
			if !ok || !next.After(current) {
				break
			}
			current = next
		}
		if current.After(now) || latest.IsZero() {
			return latest, nil
		}
		return time.Time{}, ErrTooManyMissed
	default:
		return time.Time{}, fmt.Errorf("unsupported schedule kind")
	}
}

// IsOnce reports whether the schedule has no further occurrences.
func (s *Schedule) IsOnce() bool {
	return s.kind == model.ScheduleOnce
}

// skipFallbackDuplicate drops the second occurrence of a wall-clock time
// during a DST fall-back. robfig/cron yields both instants; the design says an
// ambiguous local time runs only once.
func (s *Schedule) skipFallbackDuplicate(after, next time.Time) time.Time {
	cursor := next
	for i := 0; i < 200; i++ {
		cursorLocal := cursor.In(s.location)
		afterLocal := after.In(s.location)
		if !sameLocalDate(cursorLocal, afterLocal) || laterLocalWall(cursorLocal, afterLocal) {
			return cursor
		}
		cursor = s.cron.Next(cursor)
		if cursor.IsZero() {
			return cursor
		}
	}
	return cursor
}

func sameLocalDate(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd
}

func laterLocalWall(a, b time.Time) bool {
	ah, am, as := a.Clock()
	bh, bm, bs := b.Clock()
	if ah != bh {
		return ah > bh
	}
	if am != bm {
		return am > bm
	}
	return as > bs
}
