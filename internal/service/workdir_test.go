package service

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"tickd/internal/executor"
)

func TestDeleteTaskCleansAutoWorkdirButKeepsExplicitWorkdir(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)

	defaultInput := shellTaskInput()
	defaultInput.Name = "auto-workdir-task"
	defaultTask, err := svc.CreateTask(ctx, defaultInput)
	if err != nil {
		t.Fatal(err)
	}
	autoDir, err := executor.TaskWorkdir(svc.cfg.WorkDir, defaultTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(autoDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(autoDir, "generated.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteTask(ctx, defaultTask.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(autoDir); !os.IsNotExist(err) {
		t.Fatalf("auto workdir still exists after delete: err=%v", err)
	}

	customDir := filepath.Join(svc.cfg.WorkDir, "custom-shared-path")
	if err := os.MkdirAll(customDir, 0o750); err != nil {
		t.Fatal(err)
	}
	customFile := filepath.Join(customDir, "keep.txt")
	if err := os.WriteFile(customFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(executor.ShellConfig{Command: "true", Workdir: customDir})
	if err != nil {
		t.Fatal(err)
	}
	customInput := shellTaskInput()
	customInput.Name = "explicit-workdir-task"
	customInput.Config = raw
	customTask, err := svc.CreateTask(ctx, customInput)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteTask(ctx, customTask.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(customFile); err != nil {
		t.Fatalf("explicit custom workdir was removed: %v", err)
	}
}

func TestDeleteTaskPreservesExplicitWorkdirNestedUnderAutoDir(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	input := shellTaskInput()
	input.Name = "nested-custom-workdir-task"
	task, err := svc.CreateTask(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	autoDir, err := executor.TaskWorkdir(svc.cfg.WorkDir, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	nestedDir := filepath.Join(autoDir, "explicit", "nested")
	if err := os.MkdirAll(nestedDir, 0o750); err != nil {
		t.Fatal(err)
	}
	nestedFile := filepath.Join(nestedDir, "keep.txt")
	if err := os.WriteFile(nestedFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(executor.ShellConfig{Command: "true", Workdir: nestedDir})
	if err != nil {
		t.Fatal(err)
	}
	rawConfig := json.RawMessage(raw)
	if _, err := svc.UpdateTask(ctx, task.ID, UpdateTaskInput{Config: &rawConfig}); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteTask(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(nestedFile); err != nil {
		t.Fatalf("explicit workdir nested under auto dir was removed: %v", err)
	}
}
