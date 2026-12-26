package service

import (
	"context"
	"testing"

	"tickd/internal/model"
)

func TestRecoverPendingAlertsMarksPendingFailed(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	task, err := svc.CreateTask(ctx, shellTaskInput())
	if err != nil {
		t.Fatal(err)
	}
	run, err := svc.TriggerTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.store.SetRunAlertStatus(ctx, run.ID, model.AlertStatusPending); err != nil {
		t.Fatal(err)
	}

	count, err := svc.RecoverPendingAlerts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("RecoverPendingAlerts count = %d, want 1", count)
	}
	got, err := svc.store.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AlertStatus != model.AlertStatusFailed {
		t.Fatalf("alert status = %q, want failed", got.AlertStatus)
	}
	if got.Status != model.RunQueued {
		t.Fatalf("run status = %q, want queued", got.Status)
	}
	count, err = svc.RecoverPendingAlerts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("second RecoverPendingAlerts count = %d, want 0", count)
	}
}
