package store

import (
	"context"
	"testing"
	"time"

	"tickd/internal/model"
)

func TestListRunsMultiValueFiltersAndSummary(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	task := newTestTask(t, now.Add(time.Minute))
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	create := func(scheduled time.Time, trigger model.RunTrigger, attempt int, retryOf *string) *model.TaskRun {
		t.Helper()
		run := newRun(t, task, scheduled)
		run.Trigger = trigger
		run.Attempt = attempt
		run.RetryOfRunID = retryOf
		run.CreatedAt = scheduled
		if err := st.CreateManualRun(ctx, run, 0, 100); err != nil {
			t.Fatal(err)
		}
		return run
	}
	setState := func(id string, status model.RunStatus, alertStatus model.AlertStatus, duration int64, finished *time.Time) {
		t.Helper()
		var finishedAt any
		if finished != nil {
			finishedAt = timeToMillis(*finished)
		}
		if _, err := st.db.ExecContext(ctx, `UPDATE task_runs
			SET status = ?, alert_status = ?, duration_ms = ?, finished_at = ? WHERE id = ?`,
			string(status), string(alertStatus), duration, finishedAt, id); err != nil {
			t.Fatal(err)
		}
	}

	oldRun := create(now.Add(-48*time.Hour), model.TriggerSchedule, 1, nil)
	failedRun := create(now.Add(-2*time.Hour), model.TriggerManual, 1, nil)
	retryRun := create(now.Add(-time.Hour), model.TriggerRetry, 2, &failedRun.ID)
	runningRun := create(now.Add(-30*time.Minute), model.TriggerSchedule, 1, nil)
	queuedRun := create(now.Add(-time.Minute), model.TriggerSchedule, 1, nil)

	setState(oldRun.ID, model.RunSucceeded, model.AlertStatusSent, 1000, &now)
	setState(failedRun.ID, model.RunFailed, model.AlertStatusFailed, 3000, &now)
	setState(retryRun.ID, model.RunTimedOut, model.AlertStatusDropped, 5000, &now)
	setState(runningRun.ID, model.RunRunning, model.AlertStatusPending, 0, nil)
	setState(queuedRun.ID, model.RunQueued, model.AlertStatusNone, 0, nil)

	page, err := st.ListRuns(ctx, RunFilter{
		TaskID:   task.ID,
		Statuses: []string{"failed", "timed_out"},
		Page:     1,
		PageSize: 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 2 {
		t.Fatalf("multi-status total = %d, want 2; items=%+v", page.Total, page.Items)
	}
	for _, run := range page.Items {
		if run.Status != model.RunFailed && run.Status != model.RunTimedOut {
			t.Fatalf("unexpected multi-status run %+v", run)
		}
	}

	page, err = st.ListRuns(ctx, RunFilter{
		TaskID:        task.ID,
		AlertStatuses: []string{"failed", "partial", "dropped"},
		Page:          1,
		PageSize:      20,
	})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 2 {
		t.Fatalf("alert filter total = %d, want 2; items=%+v", page.Total, page.Items)
	}
	page, err = st.ListRuns(ctx, RunFilter{
		TaskID:   task.ID,
		Trigger:  "retry",
		Page:     1,
		PageSize: 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 1 || page.Items[0].ID != retryRun.ID {
		t.Fatalf("trigger filter = %+v, want retry run %s", page, retryRun.ID)
	}
	page, err = st.ListRuns(ctx, RunFilter{
		TaskID:       task.ID,
		RetryOfRunID: failedRun.ID,
		Page:         1,
		PageSize:     20,
	})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 1 || page.Items[0].ID != retryRun.ID {
		t.Fatalf("retry_of_run_id filter = %+v, want %s", page, retryRun.ID)
	}
	from := now.Add(-24 * time.Hour)
	to := now.Add(-15 * time.Minute)
	page, err = st.ListRuns(ctx, RunFilter{
		TaskID:   task.ID,
		From:     &from,
		To:       &to,
		Page:     1,
		PageSize: 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 3 {
		t.Fatalf("time filter total = %d, want 3; items=%+v", page.Total, page.Items)
	}

	summary, err := st.RunSummary(ctx, RunFilter{TaskID: task.ID})
	if err != nil {
		t.Fatal(err)
	}
	want := RunSummary{Total: 5, Running: 2, Succeeded: 1, Failed: 2, AlertAbnormal: 2, AvgDurationMS: 3000}
	if summary != want {
		t.Fatalf("summary = %+v, want %+v", summary, want)
	}
	summary, err = st.RunSummary(ctx, RunFilter{TaskID: task.ID, Trigger: "schedule"})
	if err != nil {
		t.Fatal(err)
	}
	wantSchedule := RunSummary{Total: 3, Running: 2, Succeeded: 1, AlertAbnormal: 0, AvgDurationMS: 1000}
	if summary != wantSchedule {
		t.Fatalf("schedule summary = %+v, want %+v", summary, wantSchedule)
	}
}
