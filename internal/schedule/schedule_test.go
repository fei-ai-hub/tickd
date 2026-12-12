package schedule

import (
	"context"
	"testing"
	"time"

	"tickd/internal/model"
)

func TestCronRespectsTimezone(t *testing.T) {
	task := model.Task{
		ScheduleKind: model.ScheduleCron,
		CronExpr:     "0 3 * * *",
		Timezone:     "Asia/Shanghai",
	}
	sched, err := New(task)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) // 08:00 Shanghai
	next, err := sched.FirstAfter(now)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 1, 1, 19, 0, 0, 0, time.UTC) // 03:00 Jan 2 Shanghai
	if !next.Equal(want) {
		t.Fatalf("next = %s, want %s", next, want)
	}
}

func TestLatestAtOrBeforeCoalescesMissedRuns(t *testing.T) {
	task := model.Task{
		ScheduleKind: model.ScheduleCron,
		CronExpr:     "* * * * *",
		Timezone:     "UTC",
	}
	sched, err := New(task)
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	now := time.Date(2026, 1, 1, 10, 5, 30, 0, time.UTC)
	latest, err := sched.LatestAtOrBefore(context.Background(), from, now)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 1, 1, 10, 5, 0, 0, time.UTC)
	if !latest.Equal(want) {
		t.Fatalf("latest = %s, want %s", latest, want)
	}
	next, ok := sched.Next(latest)
	if !ok || !next.Equal(time.Date(2026, 1, 1, 10, 6, 0, 0, time.UTC)) {
		t.Fatalf("next = %s, ok=%v", next, ok)
	}
}

func TestIntervalLatestDoesNotDrift(t *testing.T) {
	task := model.Task{ScheduleKind: model.ScheduleInterval, IntervalSeconds: 7, Timezone: "UTC"}
	sched, err := New(task)
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	now := from.Add(20 * time.Second)
	latest, err := sched.LatestAtOrBefore(context.Background(), from, now)
	if err != nil {
		t.Fatal(err)
	}
	if want := from.Add(14 * time.Second); !latest.Equal(want) {
		t.Fatalf("latest = %s, want %s", latest, want)
	}
	next, ok := sched.Next(latest)
	if !ok || !next.Equal(from.Add(21*time.Second)) {
		t.Fatalf("next = %s, ok=%v", next, ok)
	}
}

func TestOnceHasNoNextAfterRunAt(t *testing.T) {
	runAt := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	task := model.Task{ScheduleKind: model.ScheduleOnce, RunAt: &runAt, Timezone: "UTC"}
	sched, err := New(task)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := sched.Next(runAt); ok {
		t.Fatal("once schedule returned a next run")
	}
	first, err := sched.FirstAfter(runAt.Add(-time.Minute))
	if err != nil || !first.Equal(runAt) {
		t.Fatalf("first = %s, err=%v", first, err)
	}
	if _, err := sched.FirstAfter(runAt); err == nil {
		t.Fatal("expected past run_at to be rejected")
	}
}

func TestCronSkipsDSTFallbackDuplicate(t *testing.T) {
	task := model.Task{
		ScheduleKind: model.ScheduleCron,
		CronExpr:     "30 1 * * *",
		Timezone:     "America/New_York",
	}
	sched, err := New(task)
	if err != nil {
		t.Fatal(err)
	}
	// 2026-11-01 01:30 EDT (first occurrence of the repeated wall time).
	first := time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC)
	next, ok := sched.Next(first)
	if !ok {
		t.Fatal("expected next run")
	}
	// The second 01:30 (EST at 06:30Z) is skipped; next is the next day.
	want := time.Date(2026, 11, 2, 6, 30, 0, 0, time.UTC)
	if !next.Equal(want) {
		t.Fatalf("next = %s, want %s", next, want)
	}

	// Before the first 01:30, the first occurrence is still scheduled.
	before := time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC)
	next, ok = sched.Next(before)
	if !ok || !next.Equal(time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC)) {
		t.Fatalf("first occurrence next = %s, ok=%v", next, ok)
	}
}

func TestParseCronRejectsDescriptors(t *testing.T) {
	if _, err := ParseCron("@every 1m", time.UTC); err == nil {
		t.Fatal("expected descriptor to be rejected")
	}
}
