package scheduler

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"tickd/internal/clock"
	"tickd/internal/config"
	"tickd/internal/model"
	"tickd/internal/store"
)

func newSchedulerTest(t *testing.T) (*Scheduler, *store.SQLiteStore, *clock.Fake, *int32) {
	t.Helper()
	st, err := store.Open(context.Background(), t.TempDir()+"/test.db", []byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	clk := &clock.Fake{T: now}
	var wakes int32
	cfg := config.Config{
		MisfireGrace: 60 * time.Second,
		MaxQueue:     100,
		WorkDir:      t.TempDir(),
		LogDir:       t.TempDir(),
	}
	s := New(st, cfg, clk, nil, nil, func() { atomic.AddInt32(&wakes, 1) })
	return s, st, clk, &wakes
}

func schedulerTask(t *testing.T, next time.Time, policy model.MisfirePolicy) *model.Task {
	t.Helper()
	now := time.Now().UTC()
	return &model.Task{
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
		MisfirePolicy:       policy,
		ConcurrencyPolicy:   model.ConcurrencyForbid,
		TimeoutSeconds:      5,
		MaxAttempts:         1,
		RetryBackoffSeconds: 1,
		CreatedAt:           now,
		UpdatedAt:           now,
	}
}

func TestTickEnqueuesAndAdvances(t *testing.T) {
	ctx := context.Background()
	s, st, clk, wakes := newSchedulerTest(t)
	task := schedulerTask(t, clk.T.Add(-time.Second), model.MisfireSkip)
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	if err := s.Tick(ctx, clk.T); err != nil {
		t.Fatal(err)
	}
	runs, err := st.ListRuns(ctx, store.RunFilter{TaskID: task.ID, Page: 1, PageSize: 10})
	if err != nil || runs.Total != 1 {
		t.Fatalf("runs = %+v err=%v", runs, err)
	}
	if runs.Items[0].Status != model.RunQueued || runs.Items[0].Misfire {
		t.Fatalf("run = %+v", runs.Items[0])
	}
	if atomic.LoadInt32(wakes) != 1 {
		t.Fatalf("wakes = %d", atomic.LoadInt32(wakes))
	}
	got, err := st.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.NextRunAt == nil || !got.NextRunAt.After(clk.T) {
		t.Fatalf("next = %v", got.NextRunAt)
	}
}

func TestMisfireSkipAndRunOnce(t *testing.T) {
	ctx := context.Background()
	s, st, clk, _ := newSchedulerTest(t)
	old := clk.T.Add(-10 * time.Minute)
	skipTask := schedulerTask(t, old, model.MisfireSkip)
	skipTask.IntervalSeconds = 3600
	if err := st.CreateTask(ctx, skipTask); err != nil {
		t.Fatal(err)
	}
	if err := s.Tick(ctx, clk.T); err != nil {
		t.Fatal(err)
	}
	runs, err := st.ListRuns(ctx, store.RunFilter{TaskID: skipTask.ID, Page: 1, PageSize: 10})
	if err != nil || runs.Total != 0 {
		t.Fatalf("skip runs = %+v err=%v", runs, err)
	}

	runOnceTask := schedulerTask(t, old, model.MisfireRunOnce)
	runOnceTask.IntervalSeconds = 3600
	if err := st.CreateTask(ctx, runOnceTask); err != nil {
		t.Fatal(err)
	}
	if err := s.Tick(ctx, clk.T); err != nil {
		t.Fatal(err)
	}
	runs, err = st.ListRuns(ctx, store.RunFilter{TaskID: runOnceTask.ID, Page: 1, PageSize: 10})
	if err != nil || runs.Total != 1 || !runs.Items[0].Misfire {
		t.Fatalf("run_once runs = %+v err=%v", runs, err)
	}

	// A frequent interval must still honor skip after a long outage; the
	// latest occurrence is close to now, but the original due time is not.
	frequentSkip := schedulerTask(t, clk.T.Add(-10*time.Minute), model.MisfireSkip)
	frequentSkip.IntervalSeconds = 60
	if err := st.CreateTask(ctx, frequentSkip); err != nil {
		t.Fatal(err)
	}
	if err := s.Tick(ctx, clk.T); err != nil {
		t.Fatal(err)
	}
	runs, err = st.ListRuns(ctx, store.RunFilter{TaskID: frequentSkip.ID, Page: 1, PageSize: 10})
	if err != nil || runs.Total != 0 {
		t.Fatalf("frequent skip runs = %+v err=%v", runs, err)
	}

	frequentOnce := schedulerTask(t, clk.T.Add(-10*time.Minute), model.MisfireRunOnce)
	frequentOnce.IntervalSeconds = 60
	if err := st.CreateTask(ctx, frequentOnce); err != nil {
		t.Fatal(err)
	}
	if err := s.Tick(ctx, clk.T); err != nil {
		t.Fatal(err)
	}
	runs, err = st.ListRuns(ctx, store.RunFilter{TaskID: frequentOnce.ID, Page: 1, PageSize: 10})
	if err != nil || runs.Total != 1 || !runs.Items[0].Misfire {
		t.Fatalf("frequent run_once runs = %+v err=%v", runs, err)
	}
}

func TestOnceMisfireSkipRecordsSkippedRun(t *testing.T) {
	ctx := context.Background()
	s, st, clk, _ := newSchedulerTest(t)
	runAt := clk.T.Add(-10 * time.Minute)
	task := schedulerTask(t, runAt, model.MisfireSkip)
	task.ScheduleKind = model.ScheduleOnce
	task.RunAt = &runAt
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	if err := s.Tick(ctx, clk.T); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Enabled || got.NextRunAt != nil {
		t.Fatalf("once task should be exhausted: %+v", got)
	}
	runs, err := st.ListRuns(ctx, store.RunFilter{TaskID: task.ID, Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	if runs.Total != 1 {
		t.Fatalf("runs = %d, want one skipped run", runs.Total)
	}
	run := runs.Items[0]
	if run.Status != model.RunSkipped || run.Reason != "misfire" || !run.Misfire {
		t.Fatalf("run = %+v, want skipped/misfire", run)
	}
	claimed, err := st.ClaimNextRun(ctx, clk.T)
	if err != nil {
		t.Fatal(err)
	}
	if claimed != nil {
		t.Fatalf("skipped run must not be claimable: %+v", claimed)
	}
}

func TestOnceTaskDisabledAfterTick(t *testing.T) {
	ctx := context.Background()
	s, st, clk, _ := newSchedulerTest(t)
	runAt := clk.T.Add(-time.Second)
	task := schedulerTask(t, runAt, model.MisfireSkip)
	task.ScheduleKind = model.ScheduleOnce
	task.RunAt = &runAt
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	if err := s.Tick(ctx, clk.T); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Enabled || got.NextRunAt != nil {
		t.Fatalf("task still enabled: %+v", got)
	}
	runs, err := st.ListRuns(ctx, store.RunFilter{TaskID: task.ID, Page: 1, PageSize: 10})
	if err != nil || runs.Total != 1 {
		t.Fatalf("runs = %+v err=%v", runs, err)
	}
	claimed, err := st.ClaimNextRun(ctx, clk.T)
	if err != nil {
		t.Fatal(err)
	}
	if claimed == nil || claimed.ID != runs.Items[0].ID || claimed.Status != model.RunRunning {
		t.Fatalf("once run was not claimable: %+v", claimed)
	}
}
