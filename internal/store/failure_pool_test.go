package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"tickd/internal/model"
)

func claimRunningRun(t *testing.T, st *SQLiteStore, task *model.Task, now time.Time) *model.TaskRun {
	t.Helper()
	run := newRun(t, task, now)
	if err := st.CreateManualRun(context.Background(), run, 0, 1000); err != nil {
		t.Fatal(err)
	}
	claimed, err := st.ClaimNextRun(context.Background(), now)
	if err != nil || claimed == nil {
		t.Fatalf("claim running run: run=%+v err=%v", claimed, err)
	}
	return claimed
}

func finishStatus(t *testing.T, st *SQLiteStore, run *model.TaskRun, status model.RunStatus, now time.Time, errMsg string) {
	t.Helper()
	if _, err := st.FinishRun(context.Background(), run.ID, RunFinish{
		Status: status, FinishedAt: now, Error: errMsg,
	}); err != nil {
		t.Fatalf("finish run %s: %v", run.ID, err)
	}
}

func createPoolTask(t *testing.T, st *SQLiteStore, name string, groupID *string) *model.Task {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Millisecond)
	task := newTestTask(t, now.Add(time.Minute))
	task.Name = name
	task.GroupID = groupID
	if err := st.CreateTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	return task
}

func TestMigration012FailureTablesExist(t *testing.T) {
	st := newTestStore(t)
	for _, table := range []string{"failure_pool", "failure_pool_actions", "failure_digest_runs"} {
		var name string
		if err := st.db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&name); err != nil {
			t.Fatalf("table %s missing: %v", table, err)
		}
	}
	var version int
	if err := st.db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 12 {
		t.Fatalf("schema version = %d, want 12", version)
	}
}

func TestFinishRunSyncsFailurePoolTransitions(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	task := createPoolTask(t, st, "pool-task", nil)

	run1 := claimRunningRun(t, st, task, now)
	finishStatus(t, st, run1, model.RunFailed, now.Add(time.Second), "exit code 1")
	item, err := st.ListFailurePool(ctx, FailurePoolFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if item.Total != 1 || len(item.Items) != 1 {
		t.Fatalf("pool after first failure = %+v", item)
	}
	got := item.Items[0]
	if got.State != model.FailurePoolOpen || got.TaskID != task.ID || got.TaskName != task.Name ||
		got.LatestRunID == nil || *got.LatestRunID != run1.ID || got.Status != model.RunFailed ||
		got.ErrorSummary != "exit code 1" || got.FailureCount != 1 ||
		!got.FirstFailedAt.Equal(now.Add(time.Second)) || !got.LastFailedAt.Equal(now.Add(time.Second)) {
		t.Fatalf("pool item after first failure = %+v", got)
	}

	run2 := claimRunningRun(t, st, task, now.Add(2*time.Second))
	finishStatus(t, st, run2, model.RunTimedOut, now.Add(3*time.Second), "")
	item, err = st.ListFailurePool(ctx, FailurePoolFilter{})
	if err != nil {
		t.Fatal(err)
	}
	got = item.Items[0]
	if got.State != model.FailurePoolOpen || got.Status != model.RunTimedOut || got.FailureCount != 2 ||
		!got.FirstFailedAt.Equal(now.Add(time.Second)) || !got.LastFailedAt.Equal(now.Add(3*time.Second)) ||
		got.LatestRunID == nil || *got.LatestRunID != run2.ID {
		t.Fatalf("pool item after second failure = %+v", got)
	}

	// Retry queued: not final, pool unchanged.
	run3 := claimRunningRun(t, st, task, now.Add(4*time.Second))
	retry := newRun(t, task, now.Add(5*time.Second))
	retry.ID = "retry-run-3"
	retry.Trigger = model.TriggerRetry
	retry.Attempt = 2
	retry.RetryOfRunID = &run3.ID
	retry.ConfigSnapshot = run3.ConfigSnapshot
	if _, queued, err := st.FinishRunWithRetry(ctx, run3.ID, RunFinish{
		Status: model.RunFailed, FinishedAt: now.Add(5 * time.Second), Error: "temporary",
	}, retry, 100); err != nil || !queued {
		t.Fatalf("FinishRunWithRetry queued=%v err=%v", queued, err)
	}
	item, err = st.ListFailurePool(ctx, FailurePoolFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if item.Items[0].FailureCount != 2 || *item.Items[0].LatestRunID != run2.ID {
		t.Fatalf("queued retry changed pool: %+v", item.Items[0])
	}
	// Claim and finish the queued retry with a full queue so it is skipped as final.
	retryRun, err := st.GetRun(ctx, retry.ID)
	if err != nil {
		t.Fatal(err)
	}
	if retryRun.Status != model.RunQueued {
		t.Fatalf("retry status = %s", retryRun.Status)
	}
	if _, err := st.RequestCancel(ctx, retry.ID, now.Add(5*time.Second)); err != nil {
		t.Fatalf("cancel queued retry: %v", err)
	}
	// Mark the queued retry skipped via a final failure of a new run with an unqueueable retry instead.
	// First complete a run where a retry is generated but queue is full => current failure is final.
	// Use a second task to avoid claiming the existing queued retry interfering.
	taskFull := createPoolTask(t, st, "pool-full", nil)
	runFull := claimRunningRun(t, st, taskFull, now.Add(6*time.Second))
	skippedRetry := newRun(t, taskFull, now.Add(7*time.Second))
	skippedRetry.ID = "skipped-retry"
	skippedRetry.Trigger = model.TriggerRetry
	skippedRetry.Attempt = 2
	skippedRetry.RetryOfRunID = &runFull.ID
	skippedRetry.ConfigSnapshot = runFull.ConfigSnapshot
	actual, queued, err := st.FinishRunWithRetry(ctx, runFull.ID, RunFinish{
		Status: model.RunFailed, FinishedAt: now.Add(7 * time.Second), Error: "full queue",
	}, skippedRetry, 0)
	if err != nil || actual != model.RunFailed || queued {
		t.Fatalf("FinishRunWithRetry full queue actual=%s queued=%v err=%v", actual, queued, err)
	}
	fullItem, err := st.GetFailurePoolItemByTask(ctx, taskFull.ID)
	if err != nil || fullItem.State != model.FailurePoolOpen || *fullItem.LatestRunID != runFull.ID {
		t.Fatalf("queue-full final failure pool = %+v err=%v", fullItem, err)
	}

	// Success resolves the open item and records auto_resolved audit.
	successTask := createPoolTask(t, st, "pool-success", nil)
	successFail := claimRunningRun(t, st, successTask, now.Add(8*time.Second))
	finishStatus(t, st, successFail, model.RunFailed, now.Add(9*time.Second), "boom")
	successRun := claimRunningRun(t, st, successTask, now.Add(10*time.Second))
	finishStatus(t, st, successRun, model.RunSucceeded, now.Add(11*time.Second), "")
	successItem, err := st.GetFailurePoolItemByTask(ctx, successTask.ID)
	if err != nil || successItem.State != model.FailurePoolResolved {
		t.Fatalf("pool after success = %+v err=%v", successItem, err)
	}
	var count int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM failure_pool_actions WHERE pool_id = ? AND action = ?`,
		successItem.ID, string(model.FailurePoolActionAutoResolved)).Scan(&count); err != nil || count != 1 {
		t.Fatalf("auto_resolved audit count=%d err=%v", count, err)
	}

	// Cancelled/interrupted do not change pool state.
	canceledRun := claimRunningRun(t, st, successTask, now.Add(12*time.Second))
	finishStatus(t, st, canceledRun, model.RunCanceled, now.Add(13*time.Second), "")
	stillResolved, err := st.GetFailurePoolItemByTask(ctx, successTask.ID)
	if err != nil || stillResolved.State != model.FailurePoolResolved {
		t.Fatalf("canceled changed pool: %+v err=%v", stillResolved, err)
	}

	// Handled then new failure reopens with count reset and reopened audit.
	handledTask := createPoolTask(t, st, "pool-handled", nil)
	handledFail := claimRunningRun(t, st, handledTask, now.Add(14*time.Second))
	finishStatus(t, st, handledFail, model.RunFailed, now.Add(15*time.Second), "first")
	handledItem, err := st.GetFailurePoolItemByTask(ctx, handledTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, result, err := st.ApplyFailurePoolAction(ctx, FailurePoolActionInput{
		ID: handledItem.ID, Action: model.FailurePoolActionHandled, Source: "web_ui", Actor: "admin", Now: now.Add(16 * time.Second),
	}); err != nil || result != FailurePoolActionApplied {
		t.Fatalf("handle result=%s err=%v", result, err)
	}
	reopenedRun := claimRunningRun(t, st, handledTask, now.Add(17*time.Second))
	finishStatus(t, st, reopenedRun, model.RunFailed, now.Add(18*time.Second), "again")
	reopenedItem, err := st.GetFailurePoolItemByTask(ctx, handledTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reopenedItem.State != model.FailurePoolOpen || reopenedItem.FailureCount != 1 ||
		!reopenedItem.FirstFailedAt.Equal(now.Add(18*time.Second)) ||
		*reopenedItem.LatestRunID != reopenedRun.ID {
		t.Fatalf("reopened item = %+v", reopenedItem)
	}
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM failure_pool_actions WHERE pool_id = ? AND action = ?`,
		reopenedItem.ID, string(model.FailurePoolActionReopened)).Scan(&count); err != nil || count != 1 {
		t.Fatalf("reopened audit count=%d err=%v", count, err)
	}

	// Ignored keeps ignoring new failures until success resolves it.
	ignoredTask := createPoolTask(t, st, "pool-ignored", nil)
	ignoredFail := claimRunningRun(t, st, ignoredTask, now.Add(19*time.Second))
	finishStatus(t, st, ignoredFail, model.RunFailed, now.Add(20*time.Second), "x")
	ignoredItem, err := st.GetFailurePoolItemByTask(ctx, ignoredTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, result, err := st.ApplyFailurePoolAction(ctx, FailurePoolActionInput{
		ID: ignoredItem.ID, Action: model.FailurePoolActionIgnored, Source: "web_ui", Actor: "operator", Now: now.Add(21 * time.Second),
	}); err != nil || result != FailurePoolActionApplied {
		t.Fatalf("ignore result=%s err=%v", result, err)
	}
	ignoredAgain := claimRunningRun(t, st, ignoredTask, now.Add(22*time.Second))
	finishStatus(t, st, ignoredAgain, model.RunFailed, now.Add(23*time.Second), "y")
	ignoredAfter, err := st.GetFailurePoolItemByTask(ctx, ignoredTask.ID)
	if err != nil || ignoredAfter.State != model.FailurePoolIgnored || ignoredAfter.FailureCount != 2 {
		t.Fatalf("ignored item after failure = %+v err=%v", ignoredAfter, err)
	}
	ignoredSuccess := claimRunningRun(t, st, ignoredTask, now.Add(24*time.Second))
	finishStatus(t, st, ignoredSuccess, model.RunSucceeded, now.Add(25*time.Second), "")
	ignoredResolved, err := st.GetFailurePoolItemByTask(ctx, ignoredTask.ID)
	if err != nil || ignoredResolved.State != model.FailurePoolResolved {
		t.Fatalf("ignored item after success = %+v err=%v", ignoredResolved, err)
	}
}

func TestFailurePoolRetentionPurgeAndSoftDelete(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	task := createPoolTask(t, st, "pool-retention", nil)
	run := claimRunningRun(t, st, task, now)
	finishStatus(t, st, run, model.RunFailed, now.Add(time.Second), "old failure")
	item, err := st.GetFailurePoolItemByTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.PurgeRuns(ctx, now.Add(48*time.Hour), 1000, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetRun(ctx, run.ID); err != ErrNotFound {
		t.Fatalf("purged run error=%v, want ErrNotFound", err)
	}
	afterPurge, err := st.GetFailurePoolItem(ctx, item.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterPurge.LatestRunID != nil || afterPurge.ErrorSummary != "old failure" || afterPurge.FailureCount != 1 {
		t.Fatalf("pool after purge = %+v", afterPurge)
	}
	if _, result, err := st.ApplyFailurePoolAction(ctx, FailurePoolActionInput{
		ID: item.ID, Action: model.FailurePoolActionHandled, ExpectedRunID: "", Source: "web_ui", Actor: "admin", Now: now.Add(3 * time.Hour),
	}); err != nil || result != FailurePoolActionApplied {
		t.Fatalf("action after purge result=%s err=%v", result, err)
	}
	if _, err := st.SoftDeleteTask(ctx, task.ID, now.Add(4*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetFailurePoolItem(ctx, item.ID); err != ErrNotFound {
		t.Fatalf("pool item after task delete error=%v, want ErrNotFound", err)
	}
	var actions int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM failure_pool_actions WHERE pool_id = ?`, item.ID).Scan(&actions); err != nil || actions != 0 {
		t.Fatalf("actions after task delete = %d err=%v", actions, err)
	}
}

func TestFailurePoolActionExpectedRunIDEnforcesEmptyRun(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	task := createPoolTask(t, st, "pool-empty-run", nil)
	run := claimRunningRun(t, st, task, now)
	finishStatus(t, st, run, model.RunFailed, now.Add(time.Second), "boom")
	item, err := st.GetFailurePoolItemByTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	// An empty expected run id from a purged-run token must not match a current
	// non-null latest_run_id.
	if _, result, err := st.ApplyFailurePoolAction(ctx, FailurePoolActionInput{
		ID: item.ID, Action: model.FailurePoolActionIgnored,
		ExpectedRunID: "", CheckExpectedRunID: true, Source: "digest_link", Now: now.Add(2 * time.Second),
	}); err != nil || result != FailurePoolActionStaleRun {
		t.Fatalf("empty expected run with current run result=%s err=%v", result, err)
	}
	after, err := st.GetFailurePoolItem(ctx, item.ID)
	if err != nil || after.State != model.FailurePoolOpen {
		t.Fatalf("stale empty-run action changed state: %+v err=%v", after, err)
	}
	// Once the run is purged (latest_run_id NULL), the empty expected run matches.
	if _, err := st.PurgeRuns(ctx, now.Add(48*time.Hour), 1000, 100); err != nil {
		t.Fatal(err)
	}
	if _, result, err := st.ApplyFailurePoolAction(ctx, FailurePoolActionInput{
		ID: item.ID, Action: model.FailurePoolActionIgnored,
		ExpectedRunID: "", CheckExpectedRunID: true, Source: "digest_link", Now: now.Add(3 * time.Hour),
	}); err != nil || result != FailurePoolActionApplied {
		t.Fatalf("purged empty expected run result=%s err=%v", result, err)
	}
}

func TestFailurePoolListFiltersAndActions(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	g1 := &model.TaskGroup{ID: "group-1", Name: "ops", CreatedAt: now, UpdatedAt: now}
	if err := st.CreateTaskGroup(ctx, g1); err != nil {
		t.Fatal(err)
	}
	taskA := createPoolTask(t, st, "Alpha Backup", &g1.ID)
	taskB := createPoolTask(t, st, "beta-check", nil)
	taskC := createPoolTask(t, st, "gamma-job", &g1.ID)

	runA := claimRunningRun(t, st, taskA, now)
	finishStatus(t, st, runA, model.RunFailed, now.Add(time.Second), "Connection REFUSED")
	runB := claimRunningRun(t, st, taskB, now.Add(2*time.Second))
	finishStatus(t, st, runB, model.RunTimedOut, now.Add(3*time.Second), "timeout")
	runC := claimRunningRun(t, st, taskC, now.Add(4*time.Second))
	finishStatus(t, st, runC, model.RunFailed, now.Add(5*time.Second), "disk full")

	page, err := st.ListFailurePool(ctx, FailurePoolFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 3 || len(page.Items) != 3 || page.Items[0].TaskID != taskC.ID || page.Items[2].TaskID != taskA.ID {
		t.Fatalf("default order = %+v", page)
	}
	if page.Items[0].GroupName != "ops" || page.Items[1].GroupName != "" {
		t.Fatalf("group names = %q / %q", page.Items[0].GroupName, page.Items[1].GroupName)
	}
	if got, err := st.GetFailurePoolItemByTask(ctx, taskA.ID); err != nil || got.GroupName != "ops" {
		t.Fatalf("get by task = %+v err=%v", got, err)
	}

	// Filter states/task/group/query/pagination.
	page, err = st.ListFailurePool(ctx, FailurePoolFilter{States: []string{"open"}, TaskID: taskB.ID})
	if err != nil || page.Total != 1 || page.Items[0].TaskID != taskB.ID {
		t.Fatalf("state filter = %+v err=%v", page, err)
	}
	page, err = st.ListFailurePool(ctx, FailurePoolFilter{TaskID: taskA.ID})
	if err != nil || page.Total != 1 || page.Items[0].TaskID != taskA.ID {
		t.Fatalf("task filter = %+v err=%v", page, err)
	}
	page, err = st.ListFailurePool(ctx, FailurePoolFilter{GroupID: g1.ID})
	if err != nil || page.Total != 2 {
		t.Fatalf("group filter = %+v err=%v", page, err)
	}
	page, err = st.ListFailurePool(ctx, FailurePoolFilter{GroupID: "none"})
	if err != nil || page.Total != 1 || page.Items[0].TaskID != taskB.ID {
		t.Fatalf("none group filter = %+v err=%v", page, err)
	}
	page, err = st.ListFailurePool(ctx, FailurePoolFilter{Query: "refused"})
	if err != nil || page.Total != 1 || page.Items[0].TaskID != taskA.ID {
		t.Fatalf("query error filter = %+v err=%v", page, err)
	}
	page, err = st.ListFailurePool(ctx, FailurePoolFilter{Query: "alpha"})
	if err != nil || page.Total != 1 || page.Items[0].TaskID != taskA.ID {
		t.Fatalf("query name filter = %+v err=%v", page, err)
	}
	page, err = st.ListFailurePool(ctx, FailurePoolFilter{Page: 2, PageSize: 2})
	if err != nil || page.Total != 3 || len(page.Items) != 1 || page.Page != 2 || page.PageSize != 2 {
		t.Fatalf("pagination = %+v err=%v", page, err)
	}

	// Actions and audit.
	itemA, err := st.GetFailurePoolItemByTask(ctx, taskA.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, result, err := st.ApplyFailurePoolAction(ctx, FailurePoolActionInput{
		ID: itemA.ID, Action: model.FailurePoolActionIgnored, ExpectedRunID: runA.ID,
		Source: "digest_link", Actor: "link", ClientIP: "192.0.2.1", UserAgent: "ua", RequestID: "req-1", Now: now.Add(6 * time.Second),
	}); err != nil || result != FailurePoolActionApplied {
		t.Fatalf("ignore result=%s err=%v", result, err)
	}
	ignored, err := st.GetFailurePoolItem(ctx, itemA.ID)
	if err != nil || ignored.State != model.FailurePoolIgnored {
		t.Fatalf("ignored item = %+v err=%v", ignored, err)
	}
	ignoredPage, err := st.ListFailurePool(ctx, FailurePoolFilter{States: []string{"ignored"}})
	if err != nil || ignoredPage.Total != 1 || ignoredPage.Items[0].TaskID != taskA.ID {
		t.Fatalf("ignored state filter = %+v err=%v", ignoredPage, err)
	}
	if _, result, err := st.ApplyFailurePoolAction(ctx, FailurePoolActionInput{
		ID: itemA.ID, Action: model.FailurePoolActionIgnored, ExpectedRunID: runA.ID,
		Source: "digest_link", Actor: "link", Now: now.Add(7 * time.Second),
	}); err != nil || result != FailurePoolActionAlready {
		t.Fatalf("idempotent ignore result=%s err=%v", result, err)
	}
	var actionCount int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM failure_pool_actions WHERE pool_id = ?`, itemA.ID).Scan(&actionCount); err != nil || actionCount != 1 {
		t.Fatalf("action count = %d err=%v", actionCount, err)
	}
	var source, actor, clientIP, userAgent, requestID, action string
	if err := st.db.QueryRowContext(ctx, `SELECT action, source, actor, client_ip, user_agent, request_id FROM failure_pool_actions WHERE pool_id = ?`, itemA.ID).
		Scan(&action, &source, &actor, &clientIP, &userAgent, &requestID); err != nil {
		t.Fatal(err)
	}
	if action != "ignored" || source != "digest_link" || actor != "link" || clientIP != "192.0.2.1" ||
		userAgent != "ua" || requestID != "req-1" {
		t.Fatalf("audit = %s/%s/%s/%s/%s/%s", action, source, actor, clientIP, userAgent, requestID)
	}
	if _, result, err := st.ApplyFailurePoolAction(ctx, FailurePoolActionInput{
		ID: itemA.ID, Action: model.FailurePoolActionRestored, Source: "web_ui", Actor: "operator", Now: now.Add(8 * time.Second),
	}); err != nil || result != FailurePoolActionApplied {
		t.Fatalf("restore result=%s err=%v", result, err)
	}
	if _, result, err := st.ApplyFailurePoolAction(ctx, FailurePoolActionInput{
		ID: itemA.ID, Action: model.FailurePoolActionHandled, ExpectedRunID: "wrong-run", Source: "digest_link", Now: now.Add(9 * time.Second),
	}); err != nil || result != FailurePoolActionStaleRun {
		t.Fatalf("stale result=%s err=%v", result, err)
	}
	if _, result, err := st.ApplyFailurePoolAction(ctx, FailurePoolActionInput{
		ID: itemA.ID, Action: model.FailurePoolActionHandled, ExpectedRunID: runA.ID, Source: "web_ui", Actor: "operator", Now: now.Add(10 * time.Second),
	}); err != nil || result != FailurePoolActionApplied {
		t.Fatalf("handle result=%s err=%v", result, err)
	}
	if _, result, err := st.ApplyFailurePoolAction(ctx, FailurePoolActionInput{
		ID: itemA.ID, Action: model.FailurePoolActionIgnored, ExpectedRunID: runA.ID, Source: "digest_link", Now: now.Add(11 * time.Second),
	}); err != nil || result != FailurePoolActionApplied {
		t.Fatalf("handled->ignored token transition result=%s err=%v", result, err)
	}
	// Resolved action returns resolved result.
	if _, err := st.db.ExecContext(ctx, `UPDATE failure_pool SET state='resolved' WHERE id = ?`, itemA.ID); err != nil {
		t.Fatal(err)
	}
	if _, result, err := st.ApplyFailurePoolAction(ctx, FailurePoolActionInput{
		ID: itemA.ID, Action: model.FailurePoolActionHandled, Source: "web_ui", Now: now.Add(12 * time.Second),
	}); err != nil || result != FailurePoolActionResolved {
		t.Fatalf("resolved result=%s err=%v", result, err)
	}
	// Null latest_run_id can be acted on with empty expected run id.
	if _, err := st.db.ExecContext(ctx, `UPDATE failure_pool SET state='open', latest_run_id=NULL WHERE id = ?`, itemA.ID); err != nil {
		t.Fatal(err)
	}
	if _, result, err := st.ApplyFailurePoolAction(ctx, FailurePoolActionInput{
		ID: itemA.ID, Action: model.FailurePoolActionIgnored, ExpectedRunID: "", Source: "web_ui", Now: now.Add(13 * time.Second),
	}); err != nil || result != FailurePoolActionApplied {
		t.Fatalf("null run action result=%s err=%v", result, err)
	}
}

func TestNormalizeFailureErrorSummary(t *testing.T) {
	if got := normalizeFailureErrorSummary("line1\nline2\t\x00", "reason"); got != "line1 line2" {
		t.Fatalf("normalized = %q", got)
	}
	if got := normalizeFailureErrorSummary("  ", "reason-only"); got != "reason-only" {
		t.Fatalf("reason fallback = %q", got)
	}
	long := strings.Repeat("错", 600)
	got := normalizeFailureErrorSummary(long, "")
	if len([]rune(got)) != 512 || !strings.HasPrefix(got, "错") {
		t.Fatalf("long summary rune count = %d", len([]rune(got)))
	}
}

func TestFailureDigestRunStore(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	if _, err := st.GetFailureDigestRun(ctx, "2026-12-26"); err != ErrNotFound {
		t.Fatalf("missing digest run error = %v", err)
	}
	now := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	if err := st.SaveFailureDigestRun(ctx, &model.FailureDigestRun{
		DigestDate: "2026-12-26", Status: model.FailureDigestSending, TaskCount: 2,
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetFailureDigestRun(ctx, "2026-12-26")
	if err != nil || got.Status != model.FailureDigestSending || got.TaskCount != 2 || !got.CreatedAt.Equal(now) {
		t.Fatalf("digest run = %+v err=%v", got, err)
	}
	if err := st.SaveFailureDigestRun(ctx, &model.FailureDigestRun{
		DigestDate: "2026-12-26", Status: model.FailureDigestSent, TaskCount: 3,
		Error: "ignored on success", CreatedAt: now, UpdatedAt: now.Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	got, err = st.GetFailureDigestRun(ctx, "2026-12-26")
	if err != nil || got.Status != model.FailureDigestSent || got.TaskCount != 3 ||
		!got.UpdatedAt.Equal(now.Add(time.Minute)) || !got.CreatedAt.Equal(now) {
		t.Fatalf("updated digest run = %+v err=%v", got, err)
	}
	var count int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM failure_digest_runs`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("digest rows = %d err=%v", count, err)
	}
}
