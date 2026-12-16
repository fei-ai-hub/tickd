package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"tickd/internal/model"
	"tickd/internal/store"
)

func writeRunLog(t *testing.T, root, rel string) string {
	t.Helper()
	full := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte("run log\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return full
}

func TestDeleteTaskRemovesRunsAndLogs(t *testing.T) {
	ctx := context.Background()
	svc, clk := newTestService(t)
	task, err := svc.CreateTask(ctx, shellTaskInput())
	if err != nil {
		t.Fatal(err)
	}
	r1, err := svc.TriggerTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := svc.store.ClaimNextRun(ctx, clk.T)
	if err != nil || claimed == nil || claimed.ID != r1.ID {
		t.Fatalf("claim run: %+v err=%v", claimed, err)
	}
	if _, err := svc.store.FinishRun(ctx, r1.ID, store.RunFinish{
		Status:     model.RunSucceeded,
		FinishedAt: clk.T,
		DurationMS: 5,
		LogPath:    "2026/12/16/run-1.log",
		LogSize:    8,
	}); err != nil {
		t.Fatal(err)
	}
	logFile := writeRunLog(t, svc.cfg.LogDir, "2026/12/16/run-1.log")
	r2, err := svc.TriggerTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}

	if err := svc.DeleteTask(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.GetTask(ctx, task.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetTask after delete error = %v, want ErrNotFound", err)
	}
	for _, id := range []string{r1.ID, r2.ID} {
		if _, err := svc.GetRun(ctx, id); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("GetRun(%s) after delete error = %v, want ErrNotFound", id, err)
		}
	}
	if _, err := os.Stat(logFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("run log after delete error = %v, want ErrNotExist", err)
	}
}

func TestDeleteTaskRejectsRunningRun(t *testing.T) {
	ctx := context.Background()
	svc, clk := newTestService(t)
	task, err := svc.CreateTask(ctx, shellTaskInput())
	if err != nil {
		t.Fatal(err)
	}
	run, err := svc.TriggerTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := svc.store.ClaimNextRun(ctx, clk.T)
	if err != nil || claimed == nil || claimed.ID != run.ID {
		t.Fatalf("claim run: %+v err=%v", claimed, err)
	}
	if err := svc.store.SetRunLogPath(ctx, run.ID, "2026/12/16/running.log"); err != nil {
		t.Fatal(err)
	}
	logFile := writeRunLog(t, svc.cfg.LogDir, "2026/12/16/running.log")

	if err := svc.DeleteTask(ctx, task.ID); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("DeleteTask with running run error = %v, want ErrConflict", err)
	}
	if _, err := svc.GetTask(ctx, task.ID); err != nil {
		t.Fatalf("task should remain after rejected delete: %v", err)
	}
	gotRun, err := svc.GetRun(ctx, run.ID)
	if err != nil || gotRun.Status != model.RunRunning {
		t.Fatalf("run after rejected delete = %+v err=%v", gotRun, err)
	}
	if _, err := os.Stat(logFile); err != nil {
		t.Fatalf("log after rejected delete error = %v, want file to remain", err)
	}
}

func TestDeleteTaskIgnoresLogRemoveFailure(t *testing.T) {
	ctx := context.Background()
	svc, clk := newTestService(t)
	task, err := svc.CreateTask(ctx, shellTaskInput())
	if err != nil {
		t.Fatal(err)
	}
	run, err := svc.TriggerTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := svc.store.ClaimNextRun(ctx, clk.T)
	if err != nil || claimed == nil || claimed.ID != run.ID {
		t.Fatalf("claim run: %+v err=%v", claimed, err)
	}
	if _, err := svc.store.FinishRun(ctx, run.ID, store.RunFinish{
		Status:     model.RunSucceeded,
		FinishedAt: clk.T,
		DurationMS: 1,
		LogPath:    "../escape.log",
	}); err != nil {
		t.Fatal(err)
	}

	if err := svc.DeleteTask(ctx, task.ID); err != nil {
		t.Fatalf("DeleteTask should ignore log removal failure: %v", err)
	}
	if _, err := svc.GetTask(ctx, task.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetTask after delete error = %v, want ErrNotFound", err)
	}
	if _, err := svc.GetRun(ctx, run.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetRun after delete error = %v, want ErrNotFound", err)
	}
}
