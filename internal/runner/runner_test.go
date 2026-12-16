package runner

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"tickd/internal/clock"
	"tickd/internal/config"
	"tickd/internal/executor"
	"tickd/internal/model"
	"tickd/internal/runstate"
	"tickd/internal/snapshot"
	"tickd/internal/store"
)

func newRunnerTest(t *testing.T) (*Runner, *store.SQLiteStore, *clock.Fake) {
	t.Helper()
	st, err := store.Open(context.Background(), t.TempDir()+"/test.db", []byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	clk := &clock.Fake{T: now}
	cfg := config.Config{
		MaxWorkers:     2,
		MaxQueue:       100,
		DefaultTimeout: 10 * time.Second,
		MaxTimeout:     60 * time.Second,
		WorkDir:        t.TempDir(),
		LogDir:         t.TempDir(),
		LogMaxBytes:    1 << 20,
	}
	r := New(st, cfg, clk, nil, nil, nil, runstate.New(), nil)
	return r, st, clk
}

func runnerTask(t *testing.T, command string, maxAttempts, timeoutSeconds int) *model.Task {
	t.Helper()
	now := time.Now().UTC()
	return &model.Task{
		ID:                  uuid.NewString(),
		Name:                "task-" + uuid.NewString(),
		Type:                model.TaskTypeShell,
		Config:              json.RawMessage(`{"command":` + strconv.Quote(command) + `}`),
		ScheduleKind:        model.ScheduleInterval,
		IntervalSeconds:     60,
		Timezone:            "UTC",
		Enabled:             true,
		AlertEnabled:        true,
		MisfirePolicy:       model.MisfireSkip,
		ConcurrencyPolicy:   model.ConcurrencyForbid,
		TimeoutSeconds:      timeoutSeconds,
		MaxAttempts:         maxAttempts,
		RetryBackoffSeconds: 1,
		CreatedAt:           now,
		UpdatedAt:           now,
	}
}

func claimNewRun(t *testing.T, st *store.SQLiteStore, task *model.Task, now time.Time) *model.TaskRun {
	t.Helper()
	snap, err := snapshot.Build(task)
	if err != nil {
		t.Fatal(err)
	}
	run := &model.TaskRun{
		ID:             uuid.NewString(),
		TaskID:         task.ID,
		TaskName:       task.Name,
		TaskType:       task.Type,
		Trigger:        model.TriggerManual,
		Attempt:        1,
		ScheduledAt:    now,
		ConfigSnapshot: snap,
		CreatedAt:      now,
	}
	if err := st.CreateManualRun(context.Background(), run, 0, 100); err != nil {
		t.Fatal(err)
	}
	claimed, err := st.ClaimNextRun(context.Background(), now)
	if err != nil || claimed == nil {
		t.Fatalf("claim: %+v err=%v", claimed, err)
	}
	return claimed
}

func TestExecuteSucceedsAndWritesLog(t *testing.T) {
	ctx := context.Background()
	r, st, clk := newRunnerTest(t)
	task := runnerTask(t, "echo hello", 1, 5)
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	run := claimNewRun(t, st, task, clk.T)
	r.execute(run)
	got, err := st.GetRun(ctx, run.ID)
	if err != nil || got.Status != model.RunSucceeded {
		t.Fatalf("run %+v err=%v", got, err)
	}
	if got.LogPath == "" || got.LogSize == 0 {
		t.Fatalf("log path=%q size=%d", got.LogPath, got.LogSize)
	}
	full := r.cfg.LogDir + "/" + got.LogPath
	data, err := os.ReadFile(full)
	if err != nil || len(data) == 0 {
		t.Fatalf("read log: %v", err)
	}
	info, err := os.Stat(full)
	if err != nil || got.LogSize != info.Size() {
		t.Fatalf("log size = %d, file size = %v err=%v", got.LogSize, info, err)
	}
}

func TestExecuteDetachedChildIsSuccessAndNotRetried(t *testing.T) {
	if _, err := exec.LookPath("setsid"); err != nil {
		t.Skip("setsid is not available")
	}
	ctx := context.Background()
	r, st, clk := newRunnerTest(t)
	// Use a short WaitDelay so the test does not wait for the default 5s
	// grace period; the behavior under test is the status/retry decision.
	r.factory = func(model.TaskType) (executor.Executor, error) {
		return &executor.ShellExecutor{WorkdirRoot: r.cfg.WorkDir, WaitDelay: 50 * time.Millisecond}, nil
	}
	task := runnerTask(t, "setsid sleep 1 &", 2, 10)
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	run := claimNewRun(t, st, task, clk.T)
	r.execute(run)

	got, err := st.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.RunSucceeded {
		t.Fatalf("status = %s, error = %q; want succeeded", got.Status, got.Error)
	}
	runs, err := st.ListRuns(ctx, store.RunFilter{TaskID: task.ID, Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	if runs.Total != 1 {
		t.Fatalf("runs = %d, want 1 (success must not create a retry)", runs.Total)
	}
}

func TestTruncateKeepsValidUTF8(t *testing.T) {
	got := truncate("你好世界", 4)
	if !utf8.ValidString(got) {
		t.Fatalf("truncate produced invalid UTF-8: %q", got)
	}
	if got != "你" {
		t.Fatalf("truncate = %q, want %q", got, "你")
	}
	if truncate("abc", 5) != "abc" {
		t.Fatal("short value must be returned unchanged")
	}
}

func TestExecuteTimeout(t *testing.T) {
	ctx := context.Background()
	r, st, clk := newRunnerTest(t)
	task := runnerTask(t, "sleep 5", 1, 1)
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	run := claimNewRun(t, st, task, clk.T)
	start := time.Now()
	r.execute(run)
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("timeout took %s", elapsed)
	}
	got, err := st.GetRun(ctx, run.ID)
	if err != nil || got.Status != model.RunTimedOut {
		t.Fatalf("run %+v err=%v", got, err)
	}
}

func TestExecuteFailureCreatesRetry(t *testing.T) {
	ctx := context.Background()
	r, st, clk := newRunnerTest(t)
	task := runnerTask(t, "exit 3", 2, 5)
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	run := claimNewRun(t, st, task, clk.T)
	r.execute(run)
	got, err := st.GetRun(ctx, run.ID)
	if err != nil || got.Status != model.RunFailed {
		t.Fatalf("first run %+v err=%v", got, err)
	}
	page, err := st.ListRuns(ctx, store.RunFilter{TaskID: task.ID, Page: 1, PageSize: 10})
	if err != nil || page.Total != 2 {
		t.Fatalf("runs = %+v err=%v", page, err)
	}
	var retry *model.TaskRun
	for i := range page.Items {
		if page.Items[i].Trigger == model.TriggerRetry {
			retry = &page.Items[i]
		}
	}
	if retry == nil || retry.Attempt != 2 || retry.Status != model.RunQueued {
		t.Fatalf("retry = %+v", retry)
	}
}

type panicExecutor struct{}

func (panicExecutor) Execute(context.Context, model.RunSnapshot, io.Writer) executor.Result {
	panic("boom")
}

func TestRunWorkerRecoversPanic(t *testing.T) {
	ctx := context.Background()
	r, st, clk := newRunnerTest(t)
	task := runnerTask(t, "true", 1, 5)
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	run := claimNewRun(t, st, task, clk.T)
	r.factory = func(model.TaskType) (executor.Executor, error) { return panicExecutor{}, nil }
	r.runWorker(run)
	got, err := st.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.RunFailed || got.Reason != "panic" {
		t.Fatalf("panic run = %+v", got)
	}
}

func TestExecuteCancel(t *testing.T) {
	ctx := context.Background()
	r, st, clk := newRunnerTest(t)
	task := runnerTask(t, "sleep 5", 1, 10)
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	run := claimNewRun(t, st, task, clk.T)
	done := make(chan struct{})
	go func() {
		r.execute(run)
		close(done)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for {
		got, err := st.GetRun(ctx, run.ID)
		if err == nil && got.Status == model.RunRunning {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("run did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := st.RequestCancel(ctx, run.ID, clk.T); err != nil {
		t.Fatal(err)
	}
	r.state.Cancel(run.ID)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("cancel did not stop the run")
	}
	got, err := st.GetRun(ctx, run.ID)
	if err != nil || got.Status != model.RunCanceled {
		t.Fatalf("run %+v err=%v", got, err)
	}
}
