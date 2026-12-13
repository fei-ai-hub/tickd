package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"tickd/internal/clock"
	"tickd/internal/config"
	"tickd/internal/runstate"
	"tickd/internal/store"
)

func newTestService(t *testing.T) (*Service, *clock.Fake) {
	t.Helper()
	st, err := store.Open(context.Background(), t.TempDir()+"/test.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	clk := &clock.Fake{T: now}
	cfg := config.Config{
		WorkDir:        t.TempDir(),
		LogDir:         t.TempDir(),
		DefaultTimeout: 10 * time.Second,
		MaxTimeout:     60 * time.Second,
		MaxQueue:       100,
	}
	svc := New(st, cfg, clk, nil, nil, runstate.New(), nil)
	return svc, clk
}

func shellTaskInput() CreateTaskInput {
	return CreateTaskInput{
		Name:     "test-task",
		Type:     "shell",
		Config:   json.RawMessage(`{"command":"echo hi"}`),
		Schedule: ScheduleInput{Kind: "interval", IntervalSeconds: 60, Timezone: "UTC"},
	}
}

func TestCreateTriggerPauseResumeDelete(t *testing.T) {
	ctx := context.Background()
	svc, clk := newTestService(t)
	task, err := svc.CreateTask(ctx, shellTaskInput())
	if err != nil {
		t.Fatal(err)
	}
	if task.NextRunAt == nil || !task.NextRunAt.Equal(clk.T.Add(time.Minute)) {
		t.Fatalf("next = %v", task.NextRunAt)
	}
	run, err := svc.TriggerTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Status != "queued" {
		t.Fatalf("status = %s", run.Status)
	}
	paused, err := svc.PauseTask(ctx, task.ID)
	if err != nil || paused.Enabled {
		t.Fatalf("paused=%+v err=%v", paused, err)
	}
	got, err := svc.GetRun(ctx, run.ID)
	if err != nil || got.Status != "skipped" || got.Reason != "task_disabled" {
		t.Fatalf("run after pause: %+v err=%v", got, err)
	}
	resumed, err := svc.ResumeTask(ctx, task.ID)
	if err != nil || !resumed.Enabled || resumed.NextRunAt == nil {
		t.Fatalf("resumed=%+v err=%v", resumed, err)
	}
	if err := svc.DeleteTask(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.GetTask(ctx, task.ID); err != store.ErrNotFound {
		t.Fatalf("expected not found, got %v", err)
	}
}

func TestValidation(t *testing.T) {
	ctx := context.Background()
	svc, clk := newTestService(t)

	badCron := shellTaskInput()
	badCron.Schedule = ScheduleInput{Kind: "cron", Cron: "not a cron", Timezone: "UTC"}
	if _, err := svc.CreateTask(ctx, badCron); err == nil {
		t.Fatal("expected invalid cron to fail")
	}

	oncePast := shellTaskInput()
	past := clk.T.Add(-time.Hour)
	oncePast.Schedule = ScheduleInput{Kind: "once", RunAt: &past, Timezone: "UTC"}
	if _, err := svc.CreateTask(ctx, oncePast); err == nil {
		t.Fatal("expected past run_at to fail")
	}

	badWorkdir := shellTaskInput()
	badWorkdir.Config = json.RawMessage(`{"command":"true","workdir":"/etc"}`)
	if _, err := svc.CreateTask(ctx, badWorkdir); err == nil {
		t.Fatal("expected workdir escape to fail")
	}

	if _, err := svc.CreateTask(ctx, shellTaskInput()); err != nil {
		t.Fatal(err)
	}
	dup := shellTaskInput()
	if _, err := svc.CreateTask(ctx, dup); err == nil {
		t.Fatal("expected duplicate name to fail")
	}
}

func TestUpdateRecomputesNextOnScheduleChange(t *testing.T) {
	ctx := context.Background()
	svc, clk := newTestService(t)
	task, err := svc.CreateTask(ctx, shellTaskInput())
	if err != nil {
		t.Fatal(err)
	}
	name := "renamed"
	schedule := &ScheduleInput{Kind: "interval", IntervalSeconds: 120, Timezone: "UTC"}
	updated, err := svc.UpdateTask(ctx, task.ID, UpdateTaskInput{Name: &name, Schedule: schedule})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != "renamed" {
		t.Fatalf("name = %s", updated.Name)
	}
	if updated.NextRunAt == nil || !updated.NextRunAt.Equal(clk.T.Add(2*time.Minute)) {
		t.Fatalf("next = %v", updated.NextRunAt)
	}
}

func TestUpdateWithoutScheduleChangeKeepsNextRun(t *testing.T) {
	ctx := context.Background()
	svc, clk := newTestService(t)
	task, err := svc.CreateTask(ctx, shellTaskInput())
	if err != nil {
		t.Fatal(err)
	}
	originalNext := *task.NextRunAt
	clk.Advance(10 * time.Second)
	name := "renamed"
	sameSchedule := &ScheduleInput{Kind: "interval", IntervalSeconds: 60, Timezone: "UTC"}
	updated, err := svc.UpdateTask(ctx, task.ID, UpdateTaskInput{Name: &name, Schedule: sameSchedule})
	if err != nil {
		t.Fatal(err)
	}
	if updated.NextRunAt == nil || !updated.NextRunAt.Equal(originalNext) {
		t.Fatalf("next changed from %v to %v", originalNext, updated.NextRunAt)
	}
}
