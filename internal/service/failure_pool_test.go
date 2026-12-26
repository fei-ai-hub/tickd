package service

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"tickd/internal/failurepool"
	"tickd/internal/model"
	"tickd/internal/store"
)

const serviceFailureTestSecret = "01234567890123456789012345678901"

func seedServiceFailure(t *testing.T, svc *Service, clk interface{ Now() time.Time }, name, errMsg string) (*model.Task, *model.FailurePoolItem) {
	t.Helper()
	ctx := context.Background()
	input := shellTaskInput()
	input.Name = name
	task, err := svc.CreateTask(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.TriggerTask(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	now := clk.Now().UTC()
	claimed, err := svc.store.ClaimNextRun(ctx, now)
	if err != nil || claimed == nil {
		t.Fatalf("claim: %+v err=%v", claimed, err)
	}
	if _, err := svc.store.FinishRun(ctx, claimed.ID, store.RunFinish{
		Status: model.RunFailed, FinishedAt: now.Add(time.Second), Error: errMsg,
	}); err != nil {
		t.Fatal(err)
	}
	item, err := svc.store.GetFailurePoolItemByTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	return task, item
}

func finishServiceRun(t *testing.T, svc *Service, clk interface{ Now() time.Time }, task *model.Task, status model.RunStatus) {
	t.Helper()
	ctx := context.Background()
	if _, err := svc.TriggerTask(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	now := clk.Now().UTC().Add(2 * time.Second)
	claimed, err := svc.store.ClaimNextRun(ctx, now)
	if err != nil || claimed == nil {
		t.Fatalf("claim finish run: %+v err=%v", claimed, err)
	}
	if _, err := svc.store.FinishRun(ctx, claimed.ID, store.RunFinish{
		Status: status, FinishedAt: now.Add(time.Second),
	}); err != nil {
		t.Fatal(err)
	}
}

func newServiceFailureSigner(t *testing.T) *failurepool.ActionSigner {
	t.Helper()
	signer, err := failurepool.NewActionSigner([]byte(serviceFailureTestSecret))
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func TestFailurePoolListValidationAndDefault(t *testing.T) {
	ctx := context.Background()
	svc, clk := newTestService(t)
	taskA, itemA := seedServiceFailure(t, svc, clk, "pool-alpha", "refused")
	_, itemB := seedServiceFailure(t, svc, clk, "pool-beta", "timeout")
	if _, err := svc.ApplyFailurePoolAction(ctx, itemB.ID, model.FailurePoolActionHandled, FailurePoolActionMeta{
		Source: "web_ui", Actor: "admin",
	}); err != nil {
		t.Fatal(err)
	}

	page, err := svc.ListFailurePool(ctx, FailurePoolFilterInput{})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != itemA.ID {
		t.Fatalf("default list = %+v", page)
	}
	page, err = svc.ListFailurePool(ctx, FailurePoolFilterInput{States: []string{"open", "handled"}})
	if err != nil || page.Total != 2 {
		t.Fatalf("multi state list = %+v err=%v", page, err)
	}
	page, err = svc.ListFailurePool(ctx, FailurePoolFilterInput{TaskID: taskA.ID})
	if err != nil || page.Total != 1 || page.Items[0].TaskID != taskA.ID {
		t.Fatalf("task filter = %+v err=%v", page, err)
	}
	page, err = svc.ListFailurePool(ctx, FailurePoolFilterInput{Query: "REFUSED"})
	if err != nil || page.Total != 1 || page.Items[0].ID != itemA.ID {
		t.Fatalf("query filter = %+v err=%v", page, err)
	}
	page, err = svc.ListFailurePool(ctx, FailurePoolFilterInput{States: []string{"open", "handled"}, Page: 2, PageSize: 1})
	if err != nil || page.Total != 2 || len(page.Items) != 1 || page.Page != 2 || page.PageSize != 1 {
		t.Fatalf("pagination = %+v err=%v", page, err)
	}

	_, err = svc.ListFailurePool(ctx, FailurePoolFilterInput{States: []string{"bogus"}})
	var validation *ValidationError
	if !errors.As(err, &validation) || validation.Field != "state" {
		t.Fatalf("invalid state error = %v, want ValidationError field state", err)
	}
	_, err = svc.ListFailurePool(ctx, FailurePoolFilterInput{Query: strings.Repeat("a", 129)})
	if !errors.As(err, &validation) || validation.Field != "q" {
		t.Fatalf("long query error = %v, want ValidationError field q", err)
	}
}

func TestFailurePoolAuthenticatedActions(t *testing.T) {
	ctx := context.Background()
	svc, clk := newTestService(t)
	_, item := seedServiceFailure(t, svc, clk, "pool-actions", "boom")

	updated, err := svc.ApplyFailurePoolAction(ctx, item.ID, model.FailurePoolActionIgnored, FailurePoolActionMeta{
		Source: "web_ui", Actor: "operator", ClientIP: "192.0.2.10", UserAgent: "ua", RequestID: "req-1",
	})
	if err != nil || updated.State != model.FailurePoolIgnored {
		t.Fatalf("ignore = %+v err=%v", updated, err)
	}
	updated, err = svc.ApplyFailurePoolAction(ctx, item.ID, model.FailurePoolActionIgnored, FailurePoolActionMeta{
		Source: "web_ui", Actor: "operator",
	})
	if err != nil || updated.State != model.FailurePoolIgnored {
		t.Fatalf("idempotent ignore = %+v err=%v", updated, err)
	}
	updated, err = svc.ApplyFailurePoolAction(ctx, item.ID, model.FailurePoolActionRestored, FailurePoolActionMeta{
		Source: "web_ui", Actor: "admin",
	})
	if err != nil || updated.State != model.FailurePoolOpen {
		t.Fatalf("restore = %+v err=%v", updated, err)
	}
	updated, err = svc.ApplyFailurePoolAction(ctx, item.ID, model.FailurePoolActionHandled, FailurePoolActionMeta{
		Source: "api", Actor: "admin",
	})
	if err != nil || updated.State != model.FailurePoolHandled {
		t.Fatalf("handle = %+v err=%v", updated, err)
	}
	updated, err = svc.ApplyFailurePoolAction(ctx, item.ID, model.FailurePoolActionRestored, FailurePoolActionMeta{
		Source: "api", Actor: "operator",
	})
	if err != nil || updated.State != model.FailurePoolOpen {
		t.Fatalf("restore handle = %+v err=%v", updated, err)
	}
	if _, err := svc.ApplyFailurePoolAction(ctx, "missing", model.FailurePoolActionIgnored, FailurePoolActionMeta{Source: "web_ui"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing action error = %v, want ErrNotFound", err)
	}
	_, err = svc.ApplyFailurePoolAction(ctx, item.ID, model.FailurePoolActionAutoResolved, FailurePoolActionMeta{Source: "web_ui"})
	var validation *ValidationError
	if !errors.As(err, &validation) || validation.Field != "action" {
		t.Fatalf("invalid action error = %v, want ValidationError field action", err)
	}

	// Resolved item rejects actions.
	task, err := svc.store.GetTask(ctx, item.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	finishServiceRun(t, svc, clk, task, model.RunSucceeded)
	if _, err := svc.ApplyFailurePoolAction(ctx, item.ID, model.FailurePoolActionHandled, FailurePoolActionMeta{Source: "web_ui"}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("resolved action error = %v, want ErrConflict", err)
	}
}

func TestInspectFailureAction(t *testing.T) {
	ctx := context.Background()
	svc, clk := newTestService(t)
	signer := newServiceFailureSigner(t)
	svc.SetFailureActionSigner(signer)
	now := clk.T.UTC()
	_, item := seedServiceFailure(t, svc, clk, "inspect-task", "error\nline")
	runID := *item.LatestRunID
	token, err := signer.Sign(model.FailurePoolActionIgnored, item.ID, item.TaskID, runID, now)
	if err != nil {
		t.Fatal(err)
	}
	view, err := svc.InspectFailureAction(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	if view.Outcome != FailureActionConfirm || view.Action != model.FailurePoolActionIgnored ||
		view.PoolID != item.ID || view.TaskName != "inspect-task" || view.ErrorSummary != "error line" ||
		!view.LastFailedAt.Equal(item.LastFailedAt) || !view.ExpiresAt.Equal(now.Add(failurepool.ActionTokenTTL)) || view.Message == "" {
		t.Fatalf("confirm view = %+v", view)
	}

	// Already ignored state maps to already.
	if _, err := svc.ApplyFailurePoolAction(ctx, item.ID, model.FailurePoolActionIgnored, FailurePoolActionMeta{Source: "web_ui"}); err != nil {
		t.Fatal(err)
	}
	view, err = svc.InspectFailureAction(ctx, token)
	if err != nil || view.Outcome != FailureActionAlready {
		t.Fatalf("already view = %+v err=%v", view, err)
	}

	// A newer failed run makes the old token stale.
	task, err := svc.store.GetTask(ctx, item.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	finishServiceRun(t, svc, clk, task, model.RunFailed)
	view, err = svc.InspectFailureAction(ctx, token)
	if err != nil || view.Outcome != FailureActionStale {
		t.Fatalf("stale view = %+v err=%v", view, err)
	}

	// Resolved item maps to resolved.
	finishServiceRun(t, svc, clk, task, model.RunSucceeded)
	view, err = svc.InspectFailureAction(ctx, token)
	if err != nil || view.Outcome != FailureActionResolved {
		t.Fatalf("resolved view = %+v err=%v", view, err)
	}

	// Expired and tampered tokens propagate signer sentinel errors.
	expiredToken, err := signer.Sign(model.FailurePoolActionIgnored, item.ID, item.TaskID, runID, now.Add(-31*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.InspectFailureAction(ctx, expiredToken); !errors.Is(err, failurepool.ErrExpiredToken) {
		t.Fatalf("expired token error = %v", err)
	}
	if _, err := svc.InspectFailureAction(ctx, token+"x"); !errors.Is(err, failurepool.ErrInvalidToken) {
		t.Fatalf("tampered token error = %v", err)
	}

	// Purged run yields empty run ID token and still confirms.
	svc2, clk2 := newTestService(t)
	svc2.SetFailureActionSigner(signer)
	_, item2 := seedServiceFailure(t, svc2, clk2, "purged-inspect", "boom")
	if _, err := svc2.store.PurgeRuns(ctx, clk2.T.UTC().Add(48*time.Hour), 1000, 100); err != nil {
		t.Fatal(err)
	}
	emptyRunToken, err := signer.Sign(model.FailurePoolActionHandled, item2.ID, item2.TaskID, "", clk2.T.UTC())
	if err != nil {
		t.Fatal(err)
	}
	view, err = svc2.InspectFailureAction(ctx, emptyRunToken)
	if err != nil || view.Outcome != FailureActionConfirm {
		t.Fatalf("purged confirm view = %+v err=%v", view, err)
	}
	if _, err := svc2.ApplyFailureActionLink(ctx, emptyRunToken, FailurePoolActionMeta{ClientIP: "192.0.2.2"}); err != nil {
		t.Fatal(err)
	}

	// Soft-deleted task yields not_found view.
	svc3, clk3 := newTestService(t)
	svc3.SetFailureActionSigner(signer)
	task3, item3 := seedServiceFailure(t, svc3, clk3, "deleted-inspect", "boom")
	token3, err := signer.Sign(model.FailurePoolActionIgnored, item3.ID, item3.TaskID, *item3.LatestRunID, clk3.T.UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err := svc3.DeleteTask(ctx, task3.ID); err != nil {
		t.Fatal(err)
	}
	view, err = svc3.InspectFailureAction(ctx, token3)
	if err != nil || view.Outcome != FailureActionNotFound {
		t.Fatalf("deleted view = %+v err=%v", view, err)
	}

	// Task ID mismatch in a valid signature is rejected as invalid.
	mismatch, err := signer.Sign(model.FailurePoolActionIgnored, item2.ID, "other-task", "", clk2.T.UTC())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc2.InspectFailureAction(ctx, mismatch); !errors.Is(err, failurepool.ErrInvalidToken) {
		t.Fatalf("task mismatch error = %v", err)
	}
}

func TestApplyFailureActionLink(t *testing.T) {
	ctx := context.Background()
	svc, clk := newTestService(t)
	signer := newServiceFailureSigner(t)
	now := clk.T.UTC()
	_, item := seedServiceFailure(t, svc, clk, "link-task", "boom")
	token, err := signer.Sign(model.FailurePoolActionIgnored, item.ID, item.TaskID, *item.LatestRunID, now)
	if err != nil {
		t.Fatal(err)
	}

	// Missing signer is an error.
	if _, err := svc.ApplyFailureActionLink(ctx, token, FailurePoolActionMeta{}); err == nil {
		t.Fatal("ApplyFailureActionLink without signer should fail")
	}
	svc.SetFailureActionSigner(signer)
	view, err := svc.ApplyFailureActionLink(ctx, token, FailurePoolActionMeta{
		ClientIP: "192.0.2.3", UserAgent: "browser", RequestID: "req-link",
	})
	if err != nil || view.Outcome != FailureActionApplied {
		t.Fatalf("apply link view = %+v err=%v", view, err)
	}
	updated, err := svc.store.GetFailurePoolItem(ctx, item.ID)
	if err != nil || updated.State != model.FailurePoolIgnored {
		t.Fatalf("after link apply = %+v err=%v", updated, err)
	}
	view, err = svc.ApplyFailureActionLink(ctx, token, FailurePoolActionMeta{})
	if err != nil || view.Outcome != FailureActionAlready {
		t.Fatalf("idempotent link view = %+v err=%v", view, err)
	}

	// New failure makes token stale and preserves the latest open state.
	task, err := svc.store.GetTask(ctx, item.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	finishServiceRun(t, svc, clk, task, model.RunFailed)
	_ = task
	// task stays ignored with the newer failed run; old token is stale.
	before, err := svc.store.GetFailurePoolItemByTask(ctx, item.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	view, err = svc.ApplyFailureActionLink(ctx, token, FailurePoolActionMeta{})
	if err != nil || view.Outcome != FailureActionStale {
		t.Fatalf("stale link view = %+v err=%v", view, err)
	}
	after, err := svc.store.GetFailurePoolItemByTask(ctx, item.TaskID)
	if err != nil || after.State != before.State || after.FailureCount != before.FailureCount ||
		after.LatestRunID == nil || before.LatestRunID == nil || *after.LatestRunID != *before.LatestRunID {
		t.Fatalf("stale link changed item: before=%+v after=%+v err=%v", before, after, err)
	}

	// Resolved item returns resolved and does not mutate.
	finishServiceRun(t, svc, clk, task, model.RunSucceeded)
	view, err = svc.ApplyFailureActionLink(ctx, token, FailurePoolActionMeta{})
	if err != nil || view.Outcome != FailureActionResolved {
		t.Fatalf("resolved link view = %+v err=%v", view, err)
	}

	// Missing pool item returns not_found view.
	missing, err := signer.Sign(model.FailurePoolActionHandled, "missing-pool", "missing-task", "missing-run", now)
	if err != nil {
		t.Fatal(err)
	}
	view, err = svc.ApplyFailureActionLink(ctx, missing, FailurePoolActionMeta{})
	if err != nil || view.Outcome != FailureActionNotFound {
		t.Fatalf("missing link view = %+v err=%v", view, err)
	}
}

func TestFailurePoolActionLogsWithoutToken(t *testing.T) {
	ctx := context.Background()
	svc, clk := newTestService(t)
	var buf bytes.Buffer
	svc.logger = slog.New(slog.NewJSONHandler(&buf, nil))
	_, item := seedServiceFailure(t, svc, clk, "log-task", "boom")
	token, err := newServiceFailureSigner(t).Sign(model.FailurePoolActionIgnored, item.ID, item.TaskID, *item.LatestRunID, clk.T.UTC())
	if err != nil {
		t.Fatal(err)
	}
	svc.SetFailureActionSigner(newServiceFailureSigner(t))
	if _, err := svc.ApplyFailureActionLink(ctx, token, FailurePoolActionMeta{RequestID: "req-log"}); err != nil {
		t.Fatal(err)
	}
	logs := buf.String()
	if !strings.Contains(logs, "req-log") || strings.Contains(logs, token) || strings.Contains(logs, "failure-action?token=") {
		t.Fatalf("unexpected logs: %s", logs)
	}
}
