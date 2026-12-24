package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"tickd/internal/alert"
	"tickd/internal/config"
	"tickd/internal/model"
	"tickd/internal/runner"
)

func startTestAlertWebhook(t *testing.T, ctx context.Context, svc *Service) chan alert.Outcome {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	d := alert.New(config.Config{
		AlertWebhookURL: server.URL,
		AlertTimeout:    2 * time.Second,
	}, svc.logger, nil)
	d.Start(ctx)
	svc.alerts = d
	outcomes := make(chan alert.Outcome, 4)
	d.SetResultHandler(func(outcome alert.Outcome) {
		svc.RecordAlertOutcome(outcome)
		outcomes <- outcome
	})
	return outcomes
}

func TestTaskAlertEnabledDefaultsAndUpdate(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)

	defaultTask, err := svc.CreateTask(ctx, shellTaskInput())
	if err != nil {
		t.Fatal(err)
	}
	if !defaultTask.AlertEnabled {
		t.Fatalf("default task AlertEnabled = false, want true")
	}

	off := false
	offInput := shellTaskInput()
	offInput.Name = "alert-off-task"
	offInput.AlertEnabled = &off
	disabledTask, err := svc.CreateTask(ctx, offInput)
	if err != nil {
		t.Fatal(err)
	}
	if disabledTask.AlertEnabled {
		t.Fatalf("disabled task AlertEnabled = true, want false")
	}

	on := true
	updated, err := svc.UpdateTask(ctx, disabledTask.ID, UpdateTaskInput{AlertEnabled: &on})
	if err != nil {
		t.Fatal(err)
	}
	if !updated.AlertEnabled {
		t.Fatalf("updated task AlertEnabled = false, want true")
	}
	got, err := svc.GetTask(ctx, disabledTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.AlertEnabled {
		t.Fatalf("persisted task AlertEnabled = false, want true")
	}

	updated, err = svc.UpdateTask(ctx, defaultTask.ID, UpdateTaskInput{AlertEnabled: &off})
	if err != nil {
		t.Fatal(err)
	}
	if updated.AlertEnabled {
		t.Fatalf("updated default task AlertEnabled = true, want false")
	}
	got, err = svc.GetTask(ctx, defaultTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AlertEnabled {
		t.Fatalf("persisted default task AlertEnabled = true, want false")
	}

	for _, tc := range []struct {
		taskID string
		want   bool
	}{
		{defaultTask.ID, false},
		{disabledTask.ID, true},
	} {
		run, err := svc.TriggerTask(ctx, tc.taskID)
		if err != nil {
			t.Fatal(err)
		}
		var snap model.RunSnapshot
		if err := json.Unmarshal(run.ConfigSnapshot, &snap); err != nil {
			t.Fatal(err)
		}
		if snap.AlertEnabled == nil || *snap.AlertEnabled != tc.want {
			t.Fatalf("run snapshot AlertEnabled = %v, want %v", snap.AlertEnabled, tc.want)
		}
	}
}

func TestTaskAlertOnSuccessDefaultsAndUpdate(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)

	defaultTask, err := svc.CreateTask(ctx, shellTaskInput())
	if err != nil {
		t.Fatal(err)
	}
	if defaultTask.AlertOnSuccess {
		t.Fatalf("default task AlertOnSuccess = true, want false")
	}

	on := true
	onInput := shellTaskInput()
	onInput.Name = "success-alert-on-task"
	onInput.AlertOnSuccess = &on
	enabledTask, err := svc.CreateTask(ctx, onInput)
	if err != nil {
		t.Fatal(err)
	}
	if !enabledTask.AlertOnSuccess {
		t.Fatalf("enabled task AlertOnSuccess = false, want true")
	}

	off := false
	updated, err := svc.UpdateTask(ctx, enabledTask.ID, UpdateTaskInput{AlertOnSuccess: &off})
	if err != nil {
		t.Fatal(err)
	}
	if updated.AlertOnSuccess {
		t.Fatalf("updated task AlertOnSuccess = true, want false")
	}
	got, err := svc.GetTask(ctx, enabledTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AlertOnSuccess {
		t.Fatalf("persisted task AlertOnSuccess = true, want false")
	}

	updated, err = svc.UpdateTask(ctx, defaultTask.ID, UpdateTaskInput{AlertOnSuccess: &on})
	if err != nil {
		t.Fatal(err)
	}
	if !updated.AlertOnSuccess {
		t.Fatalf("updated default task AlertOnSuccess = false, want true")
	}
	got, err = svc.GetTask(ctx, defaultTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.AlertOnSuccess {
		t.Fatalf("persisted default task AlertOnSuccess = false, want true")
	}

	for _, tc := range []struct {
		taskID string
		want   bool
	}{
		{defaultTask.ID, true},
		{enabledTask.ID, false},
	} {
		run, err := svc.TriggerTask(ctx, tc.taskID)
		if err != nil {
			t.Fatal(err)
		}
		var snap model.RunSnapshot
		if err := json.Unmarshal(run.ConfigSnapshot, &snap); err != nil {
			t.Fatal(err)
		}
		if snap.AlertOnSuccess == nil || *snap.AlertOnSuccess != tc.want {
			t.Fatalf("run snapshot AlertOnSuccess = %v, want %v", snap.AlertOnSuccess, tc.want)
		}
	}
}

func TestRecordAlertOutcomeStoresDeliveries(t *testing.T) {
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

	svc.RecordAlertOutcome(alert.Outcome{
		Payload: alert.Payload{Run: alert.RunInfo{ID: run.ID}},
		Results: []alert.TargetResult{
			{Target: "webhook", Status: "success"},
			{Target: "notify_hub", Status: "failed", Error: "boom"},
		},
	})

	got, err := svc.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AlertStatus != model.AlertStatusPartial {
		t.Fatalf("AlertStatus = %q, want %q", got.AlertStatus, model.AlertStatusPartial)
	}

	deliveries, err := svc.ListRunAlertDeliveries(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(deliveries) != 2 {
		t.Fatalf("deliveries = %+v, want 2", deliveries)
	}
	if deliveries[0].Target != "webhook" || deliveries[0].Status != model.AlertDeliverySuccess ||
		deliveries[0].Error != "" || deliveries[0].RunID != run.ID {
		t.Fatalf("webhook delivery = %+v", deliveries[0])
	}
	if !deliveries[0].UpdatedAt.Equal(clk.T) {
		t.Fatalf("webhook UpdatedAt = %v, want %v", deliveries[0].UpdatedAt, clk.T)
	}
	if deliveries[1].Target != "notify_hub" || deliveries[1].Status != model.AlertDeliveryFailed ||
		deliveries[1].Error != "boom" || deliveries[1].RunID != run.ID {
		t.Fatalf("notify_hub delivery = %+v", deliveries[1])
	}
	if !deliveries[1].UpdatedAt.Equal(clk.T) {
		t.Fatalf("notify_hub UpdatedAt = %v, want %v", deliveries[1].UpdatedAt, clk.T)
	}

	svc.RecordAlertOutcome(alert.Outcome{
		Payload: alert.Payload{Run: alert.RunInfo{ID: run.ID}},
		Results: []alert.TargetResult{
			{Target: "webhook", Status: "success"},
			{Target: "notify_hub", Status: "success"},
		},
	})

	got, err = svc.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AlertStatus != model.AlertStatusSent {
		t.Fatalf("AlertStatus = %q, want %q", got.AlertStatus, model.AlertStatusSent)
	}
	deliveries, err = svc.ListRunAlertDeliveries(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(deliveries) != 2 {
		t.Fatalf("deliveries after upsert = %+v, want 2", deliveries)
	}
	for _, delivery := range deliveries {
		if delivery.Status != model.AlertDeliverySuccess || delivery.Error != "" {
			t.Fatalf("delivery after upsert = %+v, want success without error", delivery)
		}
	}
}

func TestRecoverInterruptedHonorsTaskAlert(t *testing.T) {
	ctx := context.Background()
	svc, clk := newTestService(t)
	svc.cfg.AlertOnInterrupted = true

	off := false
	offInput := shellTaskInput()
	offInput.AlertEnabled = &off
	disabledTask, err := svc.CreateTask(ctx, offInput)
	if err != nil {
		t.Fatal(err)
	}
	disabledRun, err := svc.TriggerTask(ctx, disabledTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := svc.store.ClaimNextRun(ctx, clk.T)
	if err != nil || claimed == nil || claimed.ID != disabledRun.ID {
		t.Fatalf("claim disabled run: claimed=%+v err=%v", claimed, err)
	}
	if n, err := svc.RecoverInterrupted(ctx); err != nil || n != 1 {
		t.Fatalf("recover disabled task run: n=%d err=%v", n, err)
	}
	got, err := svc.GetRun(ctx, disabledRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.RunInterrupted || got.AlertStatus != model.AlertStatusDisabled {
		t.Fatalf("disabled task run = status %q alert %q, want interrupted/disabled", got.Status, got.AlertStatus)
	}

	enabledInput := shellTaskInput()
	enabledInput.Name = "default-alert-task"
	enabledTask, err := svc.CreateTask(ctx, enabledInput)
	if err != nil {
		t.Fatal(err)
	}
	enabledRun, err := svc.TriggerTask(ctx, enabledTask.ID)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err = svc.store.ClaimNextRun(ctx, clk.T)
	if err != nil || claimed == nil || claimed.ID != enabledRun.ID {
		t.Fatalf("claim enabled run: claimed=%+v err=%v", claimed, err)
	}
	if n, err := svc.RecoverInterrupted(ctx); err != nil || n != 1 {
		t.Fatalf("recover enabled task run: n=%d err=%v", n, err)
	}
	got, err = svc.GetRun(ctx, enabledRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.RunInterrupted || got.AlertStatus != model.AlertStatusUnconfigured {
		t.Fatalf("enabled task run = status %q alert %q, want interrupted/unconfigured", got.Status, got.AlertStatus)
	}
}

func TestRecoverInterruptedDefersAlertWhenRetryQueued(t *testing.T) {
	ctx := context.Background()
	svc, clk := newTestService(t)
	svc.cfg.AlertOnInterrupted = true

	maxAttempts := 2
	idempotent := true
	input := shellTaskInput()
	input.Name = "idempotent-interrupted"
	input.MaxAttempts = &maxAttempts
	input.Idempotent = &idempotent
	task, err := svc.CreateTask(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	run, err := svc.TriggerTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := svc.store.ClaimNextRun(ctx, clk.T)
	if err != nil || claimed == nil || claimed.ID != run.ID {
		t.Fatalf("claim run: claimed=%+v err=%v", claimed, err)
	}
	if n, err := svc.RecoverInterrupted(ctx); err != nil || n != 1 {
		t.Fatalf("recover interrupted with retry: n=%d err=%v", n, err)
	}
	first, err := svc.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if first.Status != model.RunInterrupted {
		t.Fatalf("first status = %q, want interrupted", first.Status)
	}
	if first.AlertStatus != model.AlertStatusNone {
		t.Fatalf("first AlertStatus = %q, want empty while retry queued", first.AlertStatus)
	}

	retryRun, err := svc.store.ClaimNextRun(ctx, clk.T)
	if err != nil || retryRun == nil || retryRun.Attempt != 2 {
		t.Fatalf("claim recovery retry: run=%+v err=%v", retryRun, err)
	}
	if n, err := svc.RecoverInterrupted(ctx); err != nil || n != 1 {
		t.Fatalf("recover interrupted without retries left: n=%d err=%v", n, err)
	}
	final, err := svc.GetRun(ctx, retryRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if final.Status != model.RunInterrupted || final.AlertStatus != model.AlertStatusUnconfigured {
		t.Fatalf("final run = status %q alert %q, want interrupted/unconfigured", final.Status, final.AlertStatus)
	}
}

func TestRecoverInterruptedAlertsWhenRetryCannotBeQueued(t *testing.T) {
	cases := []struct {
		name       string
		afterClaim func(t *testing.T, ctx context.Context, svc *Service, taskID string)
	}{
		{
			name: "queue_full",
			afterClaim: func(t *testing.T, ctx context.Context, svc *Service, taskID string) {
				svc.cfg.MaxQueue = 0
			},
		},
		{
			name: "paused",
			afterClaim: func(t *testing.T, ctx context.Context, svc *Service, taskID string) {
				if _, err := svc.PauseTask(ctx, taskID); err != nil {
					t.Fatal(err)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			svc, clk := newTestService(t)
			svc.cfg.AlertOnInterrupted = true
			outcomes := startTestAlertWebhook(t, ctx, svc)

			maxAttempts := 2
			idempotent := true
			input := shellTaskInput()
			input.Name = "recovery-no-retry-" + tc.name
			input.MaxAttempts = &maxAttempts
			input.Idempotent = &idempotent
			task, err := svc.CreateTask(ctx, input)
			if err != nil {
				t.Fatal(err)
			}
			run, err := svc.TriggerTask(ctx, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			claimed, err := svc.store.ClaimNextRun(ctx, clk.T)
			if err != nil || claimed == nil || claimed.ID != run.ID {
				t.Fatalf("claim run: claimed=%+v err=%v", claimed, err)
			}
			tc.afterClaim(t, ctx, svc, task.ID)
			if n, err := svc.RecoverInterrupted(ctx); err != nil || n != 1 {
				t.Fatalf("recover interrupted: n=%d err=%v", n, err)
			}
			select {
			case outcome := <-outcomes:
				if outcome.Payload.Event != "run_interrupted" {
					t.Fatalf("outcome event = %q, want run_interrupted", outcome.Payload.Event)
				}
				if outcome.Payload.Run.ID != run.ID || outcome.Payload.Run.Attempt != 1 ||
					outcome.Payload.Run.Status != string(model.RunInterrupted) {
					t.Fatalf("outcome run = %+v, want interrupted first attempt %s", outcome.Payload.Run, run.ID)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for recovery interrupted alert")
			}
			got, err := svc.GetRun(ctx, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.AlertStatus != model.AlertStatusSent {
				t.Fatalf("recovered run AlertStatus = %q, want %q", got.AlertStatus, model.AlertStatusSent)
			}
		})
	}
}

func TestRecoveredRetryRunsAndAlertsOnFinalFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc, clk := newTestService(t)
	svc.cfg.MaxWorkers = 1
	svc.cfg.LogMaxBytes = 1 << 20
	svc.cfg.AlertOnInterrupted = true
	outcomes := startTestAlertWebhook(t, ctx, svc)

	maxAttempts := 2
	idempotent := true
	input := shellTaskInput()
	input.Name = "recovery-retry-final-failure"
	input.Config = json.RawMessage(`{"command":"exit 1"}`)
	input.MaxAttempts = &maxAttempts
	input.Idempotent = &idempotent
	task, err := svc.CreateTask(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	run, err := svc.TriggerTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := svc.store.ClaimNextRun(ctx, clk.T)
	if err != nil || claimed == nil || claimed.ID != run.ID {
		t.Fatalf("claim run: claimed=%+v err=%v", claimed, err)
	}
	if n, err := svc.RecoverInterrupted(ctx); err != nil || n != 1 {
		t.Fatalf("recover interrupted: n=%d err=%v", n, err)
	}
	first, err := svc.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if first.AlertStatus != model.AlertStatusNone {
		t.Fatalf("first AlertStatus = %q, want empty while recovery retry queued", first.AlertStatus)
	}

	r := runner.New(svc.store, svc.cfg, clk, svc.logger, nil, svc.alerts, nil, nil)
	go r.Run(ctx)
	var outcome alert.Outcome
	select {
	case outcome = <-outcomes:
		if outcome.Payload.Event != "run_failed" {
			t.Fatalf("outcome event = %q, want run_failed", outcome.Payload.Event)
		}
		if outcome.Payload.Run.ID == run.ID || outcome.Payload.Run.Attempt != 2 {
			t.Fatalf("outcome run = %+v, want final attempt 2 != %s", outcome.Payload.Run, run.ID)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for recovered retry failure alert")
	}
	final, err := svc.GetRun(ctx, outcome.Payload.Run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if final.Status != model.RunFailed || final.AlertStatus != model.AlertStatusSent {
		t.Fatalf("final retry = status %q alert %q, want failed/sent", final.Status, final.AlertStatus)
	}
	cancel()
	waitCtx, waitCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer waitCancel()
	if !r.Wait(waitCtx) {
		t.Fatal("runner did not stop")
	}
}

func TestRecoverInterruptedSkipsAlertWhenInterruptedDisabled(t *testing.T) {
	ctx := context.Background()
	svc, clk := newTestService(t)
	svc.cfg.AlertOnInterrupted = false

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
		t.Fatalf("claim run: claimed=%+v err=%v", claimed, err)
	}
	if n, err := svc.RecoverInterrupted(ctx); err != nil || n != 1 {
		t.Fatalf("recover run: n=%d err=%v", n, err)
	}
	got, err := svc.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.RunInterrupted {
		t.Fatalf("status = %q, want interrupted", got.Status)
	}
	if got.AlertStatus != model.AlertStatusNone {
		t.Fatalf("AlertStatus = %q, want empty", got.AlertStatus)
	}
}
