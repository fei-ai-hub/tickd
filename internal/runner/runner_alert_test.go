package runner

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"tickd/internal/alert"
	"tickd/internal/config"
	"tickd/internal/executor"
	"tickd/internal/model"
	"tickd/internal/store"
)

func TestRunnerMaybeAlertHonorsTaskAlertSetting(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var webhookCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		webhookCalls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	r, st, clk := newRunnerTest(t)
	d := alert.New(config.Config{
		AlertWebhookURL: server.URL,
		AlertTimeout:    2 * time.Second,
	}, r.logger, nil)
	d.Start(ctx)
	r.alerts = d

	outcomes := make(chan alert.Outcome, 1)
	d.SetResultHandler(func(outcome alert.Outcome) {
		now := r.clock.Now().UTC()
		deliveries := make([]model.RunAlertDelivery, 0, len(outcome.Results))
		for _, result := range outcome.Results {
			deliveries = append(deliveries, model.RunAlertDelivery{
				RunID:     outcome.Payload.Run.ID,
				Target:    result.Target,
				Status:    model.AlertDeliveryStatus(result.Status),
				Error:     result.Error,
				UpdatedAt: now,
			})
		}
		_ = st.RecordRunAlertOutcome(context.Background(), outcome.Payload.Run.ID, outcome.Reason, deliveries)
		outcomes <- outcome
	})

	disabledTask := runnerTask(t, "true", 1, 5)
	disabledTask.AlertEnabled = false
	if err := st.CreateTask(ctx, disabledTask); err != nil {
		t.Fatal(err)
	}
	disabledRun := claimNewRun(t, st, disabledTask, clk.T)
	r.maybeAlert(disabledRun, model.RunFailed, executor.Result{}, store.RunFinish{DurationMS: 1}, "")

	if calls := webhookCalls.Load(); calls != 0 {
		t.Fatalf("webhook calls for disabled task = %d, want 0", calls)
	}
	got, err := st.GetRun(ctx, disabledRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AlertStatus != model.AlertStatusDisabled {
		t.Fatalf("disabled task AlertStatus = %q, want %q", got.AlertStatus, model.AlertStatusDisabled)
	}
	select {
	case outcome := <-outcomes:
		t.Fatalf("unexpected alert outcome for disabled task: %+v", outcome)
	default:
	}

	enabledTask := runnerTask(t, "true", 1, 5)
	if err := st.CreateTask(ctx, enabledTask); err != nil {
		t.Fatal(err)
	}
	enabledRun := claimNewRun(t, st, enabledTask, clk.T)
	r.maybeAlert(enabledRun, model.RunFailed, executor.Result{}, store.RunFinish{DurationMS: 1}, "")

	select {
	case outcome := <-outcomes:
		if outcome.Payload.Event != "run_failed" {
			t.Fatalf("outcome event = %q, want run_failed", outcome.Payload.Event)
		}
		if len(outcome.Results) != 1 || outcome.Results[0].Target != "webhook" ||
			outcome.Results[0].Status != string(model.AlertDeliverySuccess) {
			t.Fatalf("outcome results = %+v, want one webhook success", outcome.Results)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for alert outcome")
	}
	if calls := webhookCalls.Load(); calls != 1 {
		t.Fatalf("webhook calls for enabled task = %d, want 1", calls)
	}
	got, err = st.GetRun(ctx, enabledRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AlertStatus != model.AlertStatusSent {
		t.Fatalf("enabled task AlertStatus = %q, want %q", got.AlertStatus, model.AlertStatusSent)
	}
}

func TestRunnerSendsSuccessAlertOnlyWhenConfigured(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var webhookCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		webhookCalls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	r, st, clk := newRunnerTest(t)
	d := alert.New(config.Config{
		AlertWebhookURL: server.URL,
		AlertTimeout:    2 * time.Second,
	}, r.logger, nil)
	d.Start(ctx)
	r.alerts = d

	outcomes := make(chan alert.Outcome, 4)
	d.SetResultHandler(func(outcome alert.Outcome) {
		now := r.clock.Now().UTC()
		deliveries := make([]model.RunAlertDelivery, 0, len(outcome.Results))
		for _, result := range outcome.Results {
			deliveries = append(deliveries, model.RunAlertDelivery{
				RunID:     outcome.Payload.Run.ID,
				Target:    result.Target,
				Status:    model.AlertDeliveryStatus(result.Status),
				Error:     result.Error,
				UpdatedAt: now,
			})
		}
		_ = st.RecordRunAlertOutcome(context.Background(), outcome.Payload.Run.ID, outcome.Reason, deliveries)
		outcomes <- outcome
	})

	successTask := runnerTask(t, "true", 1, 5)
	successTask.AlertOnSuccess = true
	if err := st.CreateTask(ctx, successTask); err != nil {
		t.Fatal(err)
	}
	successRun := claimNewRun(t, st, successTask, clk.T)
	r.execute(successRun)

	select {
	case outcome := <-outcomes:
		if outcome.Payload.Event != "run_succeeded" {
			t.Fatalf("outcome event = %q, want run_succeeded", outcome.Payload.Event)
		}
		if outcome.Payload.Run.ID != successRun.ID || outcome.Payload.Run.Status != string(model.RunSucceeded) {
			t.Fatalf("outcome run = %+v, want succeeded run %s", outcome.Payload.Run, successRun.ID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for success alert outcome")
	}
	if calls := webhookCalls.Load(); calls != 1 {
		t.Fatalf("webhook calls for success alert task = %d, want 1", calls)
	}
	got, err := st.GetRun(ctx, successRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.RunSucceeded || got.AlertStatus != model.AlertStatusSent {
		t.Fatalf("success run = status %q alert %q, want succeeded/sent", got.Status, got.AlertStatus)
	}

	// Default tasks do not notify on success.
	defaultTask := runnerTask(t, "true", 1, 5)
	if err := st.CreateTask(ctx, defaultTask); err != nil {
		t.Fatal(err)
	}
	defaultRun := claimNewRun(t, st, defaultTask, clk.T)
	r.maybeAlert(defaultRun, model.RunSucceeded, executor.Result{}, store.RunFinish{DurationMS: 1}, "")
	if got, err := st.GetRun(ctx, defaultRun.ID); err != nil || got.AlertStatus != model.AlertStatusNone {
		t.Fatalf("default success run alert = %q err=%v, want empty", got.AlertStatus, err)
	}
	if calls := webhookCalls.Load(); calls != 1 {
		t.Fatalf("webhook calls after default success = %d, want 1", calls)
	}

	// Legacy snapshots without alert_on_success do not notify on success.
	legacyTask := runnerTask(t, "true", 1, 5)
	if err := st.CreateTask(ctx, legacyTask); err != nil {
		t.Fatal(err)
	}
	legacyRun := claimNewRun(t, st, legacyTask, clk.T)
	legacyRun.ConfigSnapshot = []byte(`{"task_id":"` + legacyTask.ID + `","task_name":"legacy","task_type":"shell","alert_enabled":true}`)
	r.maybeAlert(legacyRun, model.RunSucceeded, executor.Result{}, store.RunFinish{DurationMS: 1}, "")
	if got, err := st.GetRun(ctx, legacyRun.ID); err != nil || got.AlertStatus != model.AlertStatusNone {
		t.Fatalf("legacy success run alert = %q err=%v, want empty", got.AlertStatus, err)
	}

	// Success alerts still honor the master alert_enabled switch.
	masterOffTask := runnerTask(t, "true", 1, 5)
	masterOffTask.AlertEnabled = false
	masterOffTask.AlertOnSuccess = true
	if err := st.CreateTask(ctx, masterOffTask); err != nil {
		t.Fatal(err)
	}
	masterOffRun := claimNewRun(t, st, masterOffTask, clk.T)
	r.maybeAlert(masterOffRun, model.RunSucceeded, executor.Result{}, store.RunFinish{DurationMS: 1}, "")
	got, err = st.GetRun(ctx, masterOffRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AlertStatus != model.AlertStatusDisabled {
		t.Fatalf("master-off success run alert = %q, want disabled", got.AlertStatus)
	}
	if calls := webhookCalls.Load(); calls != 1 {
		t.Fatalf("webhook calls after master-off success = %d, want 1", calls)
	}
}

func TestRunnerAlertsOnlyAfterRetriesExhausted(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var webhookCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		webhookCalls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	r, st, clk := newRunnerTest(t)
	d := alert.New(config.Config{
		AlertWebhookURL: server.URL,
		AlertTimeout:    2 * time.Second,
	}, r.logger, nil)
	d.Start(ctx)
	r.alerts = d

	outcomes := make(chan alert.Outcome, 2)
	d.SetResultHandler(func(outcome alert.Outcome) {
		now := r.clock.Now().UTC()
		deliveries := make([]model.RunAlertDelivery, 0, len(outcome.Results))
		for _, result := range outcome.Results {
			deliveries = append(deliveries, model.RunAlertDelivery{
				RunID:     outcome.Payload.Run.ID,
				Target:    result.Target,
				Status:    model.AlertDeliveryStatus(result.Status),
				Error:     result.Error,
				UpdatedAt: now,
			})
		}
		_ = st.RecordRunAlertOutcome(context.Background(), outcome.Payload.Run.ID, outcome.Reason, deliveries)
		outcomes <- outcome
	})

	task := runnerTask(t, "exit 1", 2, 5)
	task.RetryBackoffSeconds = 0
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	firstRun := claimNewRun(t, st, task, clk.T)
	r.execute(firstRun)

	first, err := st.GetRun(ctx, firstRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if first.Status != model.RunFailed {
		t.Fatalf("first attempt status = %q, want failed", first.Status)
	}
	if first.AlertStatus != model.AlertStatusNone {
		t.Fatalf("first attempt AlertStatus = %q, want empty while retry queued", first.AlertStatus)
	}
	if calls := webhookCalls.Load(); calls != 0 {
		t.Fatalf("webhook calls after first attempt = %d, want 0", calls)
	}
	select {
	case outcome := <-outcomes:
		t.Fatalf("unexpected alert outcome before retries exhausted: %+v", outcome)
	default:
	}

	page, err := st.ListRuns(ctx, store.RunFilter{TaskID: task.ID, Page: 1, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 2 {
		t.Fatalf("runs = %d, want 2 (original + retry)", page.Total)
	}
	retryRun, err := st.ClaimNextRun(ctx, clk.T)
	if err != nil || retryRun == nil {
		t.Fatalf("claim retry: run=%+v err=%v", retryRun, err)
	}
	if retryRun.Attempt != 2 || retryRun.Trigger != model.TriggerRetry {
		t.Fatalf("claimed retry = %+v, want attempt 2 retry", retryRun)
	}
	r.execute(retryRun)

	select {
	case outcome := <-outcomes:
		if outcome.Payload.Event != "run_failed" {
			t.Fatalf("outcome event = %q, want run_failed", outcome.Payload.Event)
		}
		if outcome.Payload.Run.ID != retryRun.ID || outcome.Payload.Run.Attempt != 2 {
			t.Fatalf("outcome run = %+v, want final attempt %s", outcome.Payload.Run, retryRun.ID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for final alert outcome")
	}
	if calls := webhookCalls.Load(); calls != 1 {
		t.Fatalf("webhook calls after final attempt = %d, want 1", calls)
	}
	final, err := st.GetRun(ctx, retryRun.ID)
	if err != nil {
		t.Fatal(err)
	}
	if final.AlertStatus != model.AlertStatusSent {
		t.Fatalf("final attempt AlertStatus = %q, want %q", final.AlertStatus, model.AlertStatusSent)
	}
}
