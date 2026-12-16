package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"tickd/internal/model"
)

func TestSoftDeleteTaskDeletesRunsAndReturnsLogPaths(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	task := newTestTask(t, now.Add(time.Minute))
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}

	finished := newRun(t, task, now)
	if err := st.CreateManualRun(ctx, finished, 0, 100); err != nil {
		t.Fatal(err)
	}
	claimed, err := st.ClaimNextRun(ctx, now.Add(time.Hour))
	if err != nil || claimed == nil || claimed.ID != finished.ID {
		t.Fatalf("claim run: %+v err=%v", claimed, err)
	}
	if _, err := st.FinishRun(ctx, finished.ID, RunFinish{
		Status:     model.RunSucceeded,
		FinishedAt: now,
		DurationMS: 5,
		LogPath:    "2026/12/16/done.log",
		LogSize:    12,
	}); err != nil {
		t.Fatal(err)
	}

	queued := newRun(t, task, now)
	if err := st.CreateManualRun(ctx, queued, 0, 100); err != nil {
		t.Fatal(err)
	}
	canceled := newRun(t, task, now)
	if err := st.CreateManualRun(ctx, canceled, 0, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RequestCancel(ctx, canceled.ID, now); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveCheckinSite(ctx, &model.CheckinSite{
		PluginID: "v2ex", TaskID: task.ID, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	paths, err := st.SoftDeleteTask(ctx, task.ID, now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 1 || paths[0] != "2026/12/16/done.log" {
		t.Fatalf("log paths = %v, want [2026/12/16/done.log]", paths)
	}
	if _, err := st.GetTask(ctx, task.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetTask after delete error = %v, want ErrNotFound", err)
	}
	page, err := st.ListRuns(ctx, RunFilter{TaskID: task.ID, Page: 1, PageSize: 20})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 0 || len(page.Items) != 0 {
		t.Fatalf("runs after delete = total %d items %+v", page.Total, page.Items)
	}
	if _, err := st.GetCheckinSite(ctx, "v2ex"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("checkin site after delete error = %v, want ErrNotFound", err)
	}
	if _, err := st.SoftDeleteTask(ctx, task.ID, now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("repeated delete error = %v, want ErrNotFound", err)
	}
}

func TestSoftDeleteTaskRejectsRunningRun(t *testing.T) {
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
	claimed, err := st.ClaimNextRun(ctx, now.Add(time.Hour))
	if err != nil || claimed == nil || claimed.ID != run.ID || claimed.Status != model.RunRunning {
		t.Fatalf("claim run: %+v err=%v", claimed, err)
	}

	paths, err := st.SoftDeleteTask(ctx, task.ID, now)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("delete running task error = %v, want ErrConflict", err)
	}
	if len(paths) != 0 {
		t.Fatalf("delete running task paths = %v, want none", paths)
	}
	gotTask, err := st.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("task should remain after rejected delete: %v", err)
	}
	if !gotTask.Enabled || gotTask.Revision != task.Revision {
		t.Fatalf("task changed after rejected delete: %+v", gotTask)
	}
	page, err := st.ListRuns(ctx, RunFilter{TaskID: task.ID, Page: 1, PageSize: 20})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != run.ID || page.Items[0].Status != model.RunRunning {
		t.Fatalf("runs after rejected delete = total %d items %+v", page.Total, page.Items)
	}

	if _, err := st.FinishRun(ctx, run.ID, RunFinish{
		Status: model.RunSucceeded, FinishedAt: now, DurationMS: 1,
	}); err != nil {
		t.Fatal(err)
	}
	paths, err = st.SoftDeleteTask(ctx, task.ID, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) != 0 {
		t.Fatalf("delete after finish paths = %v, want none", paths)
	}
	if _, err := st.GetTask(ctx, task.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetTask after delete error = %v, want ErrNotFound", err)
	}
	page, err = st.ListRuns(ctx, RunFilter{TaskID: task.ID, Page: 1, PageSize: 20})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 0 {
		t.Fatalf("runs after delete total = %d, want 0", page.Total)
	}
}
