package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"tickd/internal/model"
	"tickd/internal/snapshot"
)

func newTestStore(t *testing.T) *SQLiteStore {
	t.Helper()
	st, err := Open(context.Background(), t.TempDir()+"/test.db", []byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func newTestTask(t *testing.T, next time.Time) *model.Task {
	t.Helper()
	now := time.Now().UTC()
	task := &model.Task{
		ID:                  uuid.NewString(),
		Name:                "task-" + uuid.NewString(),
		Type:                model.TaskTypeShell,
		Config:              json.RawMessage(`{"command":"true"}`),
		ScheduleKind:        model.ScheduleInterval,
		IntervalSeconds:     60,
		Timezone:            "UTC",
		Enabled:             true,
		AlertEnabled:        true,
		NextRunAt:           &next,
		MisfirePolicy:       model.MisfireSkip,
		ConcurrencyPolicy:   model.ConcurrencyForbid,
		TimeoutSeconds:      5,
		MaxAttempts:         1,
		RetryBackoffSeconds: 1,
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	return task
}

func newRun(t *testing.T, task *model.Task, scheduled time.Time) *model.TaskRun {
	t.Helper()
	snap, err := snapshot.Build(task)
	if err != nil {
		t.Fatal(err)
	}
	return &model.TaskRun{
		ID:             uuid.NewString(),
		TaskID:         task.ID,
		TaskName:       task.Name,
		TaskType:       task.Type,
		Trigger:        model.TriggerManual,
		Attempt:        1,
		ScheduledAt:    scheduled,
		ConfigSnapshot: snap,
		CreatedAt:      time.Now().UTC(),
	}
}

func TestConcurrentUpdatesConflictOnRevision(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	next := time.Now().UTC().Add(time.Minute).Truncate(time.Millisecond)
	task := newTestTask(t, next)
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	a, err := st.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	b, err := st.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	a.Name = "first"
	a.UpdatedAt = time.Now().UTC()
	if err := st.UpdateTask(ctx, a, a.Revision, &next, "", a.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	b.Name = "second"
	b.UpdatedAt = time.Now().UTC()
	if err := st.UpdateTask(ctx, b, b.Revision, &next, "", b.UpdatedAt); err != ErrConflict {
		t.Fatalf("stale update error = %v, want conflict", err)
	}
}

func TestRecoverCanceledRun(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	task := newTestTask(t, now.Add(time.Minute))
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	run := newRun(t, task, now)
	if err := st.CreateManualRun(ctx, run, 0, 100); err != nil {
		t.Fatal(err)
	}
	claimed, err := st.ClaimNextRun(ctx, now)
	if err != nil || claimed == nil {
		t.Fatalf("claim: %+v err=%v", claimed, err)
	}
	if _, err := st.RequestCancel(ctx, run.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecoverRunning(ctx, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetRun(ctx, run.ID)
	if err != nil || got.Status != model.RunCanceled {
		t.Fatalf("recovered canceled run = %+v err=%v", got, err)
	}
}

func TestRecoverRunningWithRetriesAtomic(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	task := newTestTask(t, now.Add(time.Minute))
	task.MaxAttempts = 2
	task.Idempotent = true
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	run := newRun(t, task, now)
	if err := st.CreateManualRun(ctx, run, 0, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ClaimNextRun(ctx, now); err != nil {
		t.Fatal(err)
	}
	var retryID string
	runs, queued, err := st.RecoverRunningWithRetries(ctx, now.Add(time.Second), 100,
		func(run *model.TaskRun, now time.Time) *model.TaskRun {
			if !task.Idempotent || run.Attempt >= task.MaxAttempts {
				return nil
			}
			retryID = uuid.NewString()
			return &model.TaskRun{
				ID: retryID, TaskID: run.TaskID, TaskName: run.TaskName, TaskType: run.TaskType,
				Trigger: model.TriggerRetry, Attempt: run.Attempt + 1, RetryOfRunID: &run.ID,
				ScheduledAt: now, DispatchWhenDisabled: run.DispatchWhenDisabled,
				ConfigSnapshot: run.ConfigSnapshot, CreatedAt: now,
			}
		})
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].Run.Status != model.RunInterrupted || !runs[0].RetryQueued || queued != 1 {
		t.Fatalf("runs=%+v queued=%d", runs, queued)
	}
	gotRetry, err := st.GetRun(ctx, retryID)
	if err != nil || gotRetry.Status != model.RunQueued || gotRetry.Attempt != 2 {
		t.Fatalf("retry=%+v err=%v", gotRetry, err)
	}
}

func TestRetryAllowedForExhaustedOnce(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	runAt := time.Now().UTC().Add(-time.Minute)
	task := newTestTask(t, time.Now().UTC().Add(time.Minute))
	task.ScheduleKind = model.ScheduleOnce
	task.RunAt = &runAt
	task.NextRunAt = nil
	task.Enabled = false
	task.Paused = false
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	run := newRun(t, task, time.Now().UTC())
	run.Trigger = model.TriggerRetry
	run.DispatchWhenDisabled = true
	created, status, err := st.CreateRetryRun(ctx, run, 100)
	if err != nil {
		t.Fatal(err)
	}
	if !created || status != model.RunQueued {
		t.Fatalf("created=%v status=%s", created, status)
	}
	if claimed, err := st.ClaimNextRun(ctx, time.Now().UTC().Add(time.Second)); err != nil || claimed == nil {
		t.Fatalf("claim: %+v err=%v", claimed, err)
	}
}

func TestFinishRunHonorsCancelRequest(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	task := newTestTask(t, now.Add(time.Minute))
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	run := newRun(t, task, now)
	if err := st.CreateManualRun(ctx, run, 0, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ClaimNextRun(ctx, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RequestCancel(ctx, run.ID, now); err != nil {
		t.Fatal(err)
	}
	actual, err := st.FinishRun(ctx, run.ID, RunFinish{
		Status: model.RunSucceeded, FinishedAt: now, DurationMS: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if actual != model.RunCanceled {
		t.Fatalf("actual status = %s, want canceled", actual)
	}
	got, err := st.GetRun(ctx, run.ID)
	if err != nil || got.Status != model.RunCanceled {
		t.Fatalf("stored run = %+v err=%v", got, err)
	}
}

func TestSetRunLogPath(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	task := newTestTask(t, now.Add(time.Minute))
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	run := newRun(t, task, now)
	if err := st.CreateManualRun(ctx, run, 0, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ClaimNextRun(ctx, now); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRunLogPath(ctx, run.ID, "2026/12/13/x.log"); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetRun(ctx, run.ID)
	if err != nil || got.LogPath != "2026/12/13/x.log" {
		t.Fatalf("run log path = %q err=%v", got.LogPath, err)
	}
}

func TestListTasksOmitsConfig(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	task := newTestTask(t, time.Now().UTC().Add(time.Minute))
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	page, err := st.ListTasks(ctx, TaskFilter{Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 {
		t.Fatalf("items = %d", len(page.Items))
	}
	if len(page.Items[0].Config) != 0 {
		t.Fatalf("list task must omit config, got %s", page.Items[0].Config)
	}
	full, err := st.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(full.Config) == 0 {
		t.Fatal("detail task must include config")
	}
}

func TestScheduledRunCASChecksRevision(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	due := now.Add(-time.Second)
	task := newTestTask(t, due)
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	next := now.Add(time.Minute)
	run := newRun(t, task, now)
	created, _, err := st.EnqueueScheduledRun(ctx, task.ID, due, task.Revision+1, &next, true, run, 100)
	if err != nil {
		t.Fatal(err)
	}
	if created {
		t.Fatal("stale task revision must not enqueue a scheduled run")
	}
	page, err := st.ListRuns(ctx, RunFilter{TaskID: task.ID, Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 0 {
		t.Fatalf("runs = %d, want 0", page.Total)
	}
}

func TestManualRunRejectsStaleRevision(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	task := newTestTask(t, time.Now().UTC().Add(time.Minute))
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	run := newRun(t, task, time.Now().UTC())
	if err := st.CreateManualRun(ctx, run, task.Revision+1, 100); !errors.Is(err, ErrConflict) {
		t.Fatalf("error = %v, want ErrConflict", err)
	}
}

func TestTaskCRUDAndOptimisticUpdate(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	next := time.Now().UTC().Add(time.Minute)
	task := newTestTask(t, next)
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetTask(ctx, task.ID)
	if err != nil || got.Name != task.Name {
		t.Fatalf("get: %+v err=%v", got, err)
	}
	got.Name = "renamed"
	got.UpdatedAt = time.Now().UTC()
	if err := st.UpdateTask(ctx, got, got.Revision, task.NextRunAt, "", got.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	afterUpdate, err := st.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	advanced := next.Add(time.Minute)
	if ok, err := st.AdvanceTaskSchedule(ctx, task.ID, next, afterUpdate.Revision, &advanced, true); err != nil || !ok {
		t.Fatalf("advance: ok=%v err=%v", ok, err)
	}
	got.Name = "again"
	got.UpdatedAt = time.Now().UTC()
	if err := st.UpdateTask(ctx, got, got.Revision, task.NextRunAt, "", got.UpdatedAt); err != ErrConflict {
		t.Fatalf("expected conflict, got %v", err)
	}
	page, err := st.ListTasks(ctx, TaskFilter{Page: 1, PageSize: 10})
	if err != nil || page.Total != 1 {
		t.Fatalf("list: %+v err=%v", page, err)
	}
}

func TestFinishRunWithRetryAtomic(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	task := newTestTask(t, now.Add(time.Minute))
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	run := newRun(t, task, now)
	if err := st.CreateManualRun(ctx, run, 0, 100); err != nil {
		t.Fatal(err)
	}
	claimed, err := st.ClaimNextRun(ctx, now)
	if err != nil || claimed == nil {
		t.Fatalf("claim: run=%+v err=%v", claimed, err)
	}
	retry := newRun(t, task, now)
	retry.Trigger = model.TriggerRetry
	retry.Attempt = 2
	retry.RetryOfRunID = &run.ID
	finish := RunFinish{
		Status: model.RunFailed, FinishedAt: now, DurationMS: 1, Error: "boom",
		LogPath: "2026/12/13/x.log", LogSize: 10,
	}
	status, queued, err := st.FinishRunWithRetry(ctx, run.ID, finish, retry, 100)
	if err != nil {
		t.Fatal(err)
	}
	if status != model.RunFailed || !queued {
		t.Fatalf("status=%s queued=%v", status, queued)
	}
	gotRun, err := st.GetRun(ctx, run.ID)
	if err != nil || gotRun.Status != model.RunFailed {
		t.Fatalf("run = %+v err=%v", gotRun, err)
	}
	gotRetry, err := st.GetRun(ctx, retry.ID)
	if err != nil || gotRetry.Status != model.RunQueued || gotRetry.Attempt != 2 {
		t.Fatalf("retry = %+v err=%v", gotRetry, err)
	}
}

func TestFinishRunWithRetryRespectsCancel(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	task := newTestTask(t, now.Add(time.Minute))
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	run := newRun(t, task, now)
	if err := st.CreateManualRun(ctx, run, 0, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ClaimNextRun(ctx, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RequestCancel(ctx, run.ID, now); err != nil {
		t.Fatal(err)
	}
	retry := newRun(t, task, now)
	retry.Trigger = model.TriggerRetry
	retry.Attempt = 2
	retry.RetryOfRunID = &run.ID
	status, queued, err := st.FinishRunWithRetry(ctx, run.ID, RunFinish{
		Status: model.RunFailed, FinishedAt: now, DurationMS: 1,
	}, retry, 100)
	if err != nil {
		t.Fatal(err)
	}
	if status != model.RunCanceled || queued {
		t.Fatalf("status=%s queued=%v, want canceled without retry", status, queued)
	}
	if _, err := st.GetRun(ctx, retry.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("retry run should not exist, err=%v", err)
	}
}

func TestEnqueueAndClaim(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	due := now.Add(-time.Second)
	task := newTestTask(t, due)
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	next := now.Add(time.Minute)
	run := newRun(t, task, due)
	run.Trigger = model.TriggerSchedule
	created, status, err := st.EnqueueScheduledRun(ctx, task.ID, due, task.Revision, &next, true, run, 100)
	if err != nil || !created || status != model.RunQueued {
		t.Fatalf("enqueue created=%v status=%s err=%v", created, status, err)
	}
	claimed, err := st.ClaimNextRun(ctx, now)
	if err != nil || claimed == nil || claimed.ID != run.ID {
		t.Fatalf("claim: %+v err=%v", claimed, err)
	}
	if claimed.Status != model.RunRunning || claimed.StartedAt == nil {
		t.Fatalf("claimed status=%s started=%v", claimed.Status, claimed.StartedAt)
	}
	finish := RunFinish{Status: model.RunSucceeded, FinishedAt: now, DurationMS: 10, LogPath: "x/y.log", LogSize: 12}
	if _, err := st.FinishRun(ctx, run.ID, finish); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetRun(ctx, run.ID)
	if err != nil || got.Status != model.RunSucceeded || got.LogPath != "x/y.log" {
		t.Fatalf("got %+v err=%v", got, err)
	}
}

func TestClaimSkipsOverlap(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	task := newTestTask(t, now.Add(-time.Second))
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	first := newRun(t, task, now.Add(-time.Second))
	second := newRun(t, task, now.Add(-time.Second))
	if err := st.CreateManualRun(ctx, first, 0, 100); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateManualRun(ctx, second, 0, 100); err != nil {
		t.Fatal(err)
	}
	claimed, err := st.ClaimNextRun(ctx, now)
	if err != nil || claimed == nil || claimed.ID != first.ID {
		t.Fatalf("first claim: %+v err=%v", claimed, err)
	}
	claimed, err = st.ClaimNextRun(ctx, now)
	if err != nil || claimed != nil {
		t.Fatalf("second claim should be skipped: %+v err=%v", claimed, err)
	}
	got, err := st.GetRun(ctx, second.ID)
	if err != nil || got.Status != model.RunSkipped || got.Reason != "overlap" {
		t.Fatalf("second run %+v err=%v", got, err)
	}
}

func TestClaimDefersOverlappingRetry(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	task := newTestTask(t, now.Add(time.Minute))
	task.MaxAttempts = 2
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	first := newRun(t, task, now)
	if err := st.CreateManualRun(ctx, first, 0, 100); err != nil {
		t.Fatal(err)
	}
	claimed, err := st.ClaimNextRun(ctx, now)
	if err != nil || claimed == nil || claimed.ID != first.ID {
		t.Fatalf("claim first: run=%+v err=%v", claimed, err)
	}
	retryAt := now.Add(2 * time.Second)
	retry := newRun(t, task, retryAt)
	retry.Trigger = model.TriggerRetry
	retry.Attempt = 2
	retry.RetryOfRunID = &first.ID
	retry.CreatedAt = now
	status, queued, err := st.FinishRunWithRetry(ctx, first.ID,
		RunFinish{Status: model.RunFailed, FinishedAt: now, DurationMS: 1}, retry, 100)
	if err != nil || status != model.RunFailed || !queued {
		t.Fatalf("finish with retry: status=%s queued=%v err=%v", status, queued, err)
	}

	blocker := newRun(t, task, now)
	if err := st.CreateManualRun(ctx, blocker, 0, 100); err != nil {
		t.Fatal(err)
	}
	claimed, err = st.ClaimNextRun(ctx, now)
	if err != nil || claimed == nil || claimed.ID != blocker.ID {
		t.Fatalf("claim blocker: run=%+v err=%v", claimed, err)
	}
	claimed, err = st.ClaimNextRun(ctx, retryAt)
	if err != nil || claimed != nil {
		t.Fatalf("overlapping retry claim should defer and return no run: run=%+v err=%v", claimed, err)
	}
	got, err := st.GetRun(ctx, retry.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.RunQueued {
		t.Fatalf("deferred retry status = %q, want queued", got.Status)
	}
	if !got.ScheduledAt.After(retryAt) {
		t.Fatalf("deferred retry scheduled_at = %v, want after %v", got.ScheduledAt, retryAt)
	}

	if _, err := st.FinishRun(ctx, blocker.ID,
		RunFinish{Status: model.RunSucceeded, FinishedAt: retryAt, DurationMS: 1}); err != nil {
		t.Fatal(err)
	}
	claimed, err = st.ClaimNextRun(ctx, got.ScheduledAt)
	if err != nil || claimed == nil || claimed.ID != retry.ID || claimed.Attempt != 2 {
		t.Fatalf("claim deferred retry: run=%+v err=%v", claimed, err)
	}
}

func TestQueueFullSkipped(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	task := newTestTask(t, now.Add(-time.Second))
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	queued := newRun(t, task, now)
	if err := st.CreateManualRun(ctx, queued, 0, 100); err != nil {
		t.Fatal(err)
	}
	next := now.Add(time.Minute)
	run := newRun(t, task, now)
	created, status, err := st.EnqueueScheduledRun(ctx, task.ID, *task.NextRunAt, task.Revision, &next, true, run, 1)
	if err != nil || !created || status != model.RunSkipped {
		t.Fatalf("created=%v status=%s err=%v", created, status, err)
	}
	got, err := st.GetRun(ctx, run.ID)
	if err != nil || got.Reason != "queue_full" {
		t.Fatalf("run %+v err=%v", got, err)
	}
}

func TestCancelAndRecovery(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	task := newTestTask(t, now.Add(time.Minute))
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	queued := newRun(t, task, now)
	if err := st.CreateManualRun(ctx, queued, 0, 100); err != nil {
		t.Fatal(err)
	}
	status, err := st.RequestCancel(ctx, queued.ID, now)
	if err != nil || status != model.RunCanceled {
		t.Fatalf("cancel status=%s err=%v", status, err)
	}

	running := newRun(t, task, now)
	if err := st.CreateManualRun(ctx, running, 0, 100); err != nil {
		t.Fatal(err)
	}
	claimed, err := st.ClaimNextRun(ctx, now)
	if err != nil || claimed == nil {
		t.Fatalf("claim: %+v err=%v", claimed, err)
	}
	if _, err := st.RecoverRunning(ctx, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetRun(ctx, claimed.ID)
	if err != nil || got.Status != model.RunInterrupted {
		t.Fatalf("recovered %+v err=%v", got, err)
	}
}

func TestPurgeRuns(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	task := newTestTask(t, now.Add(time.Minute))
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	run := newRun(t, task, now.Add(-time.Hour))
	if err := st.CreateManualRun(ctx, run, 0, 100); err != nil {
		t.Fatal(err)
	}
	claimed, err := st.ClaimNextRun(ctx, now.Add(-time.Hour))
	if err != nil || claimed == nil {
		t.Fatalf("claim: %+v err=%v", claimed, err)
	}
	if _, err := st.FinishRun(ctx, run.ID, RunFinish{
		Status: model.RunSucceeded, FinishedAt: now.Add(-48 * time.Hour), LogPath: "2026/01/01/x.log",
	}); err != nil {
		t.Fatal(err)
	}
	paths, err := st.PurgeRuns(ctx, now.Add(-24*time.Hour), 1000, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 1 || paths[0] != "2026/01/01/x.log" {
		t.Fatalf("paths = %v", paths)
	}
	if _, err := st.GetRun(ctx, run.ID); err != ErrNotFound {
		t.Fatalf("expected run deleted, got %v", err)
	}
}

func TestListTasksSearchTreatsWildcardsLiterally(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC()
	for _, name := range []string{"a_b", "axb"} {
		task := newTestTask(t, now.Add(time.Minute))
		task.Name = name
		if err := st.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
	page, err := st.ListTasks(ctx, TaskFilter{Query: "a_b", Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 1 || len(page.Items) != 1 || page.Items[0].Name != "a_b" {
		t.Fatalf("search result = %+v, want only literal a_b", page)
	}
}
