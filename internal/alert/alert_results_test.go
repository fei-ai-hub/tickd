package alert

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"tickd/internal/config"
	"tickd/internal/metrics"
)

func TestDispatcherTargetsOrder(t *testing.T) {
	t.Run("none configured", func(t *testing.T) {
		d := New(config.Config{}, nil, nil)
		if got := d.Targets(); len(got) != 0 {
			t.Fatalf("Targets() = %v, want empty", got)
		}
	})

	t.Run("webhook only", func(t *testing.T) {
		d := New(config.Config{AlertWebhookURL: "http://example.invalid/"}, nil, nil)
		if got, want := d.Targets(), []string{"webhook"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("Targets() = %v, want %v", got, want)
		}
	})

	t.Run("webhook and notify hub", func(t *testing.T) {
		d := New(config.Config{AlertWebhookURL: "http://example.invalid/"}, nil, nil)
		d.ConfigureNotifyHub(&NotifyHubConfig{
			BaseURL: "http://example.invalid",
			SendKey: "nh_send_test",
		})
		if got, want := d.Targets(), []string{"webhook", "notify_hub"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("Targets() = %v, want %v", got, want)
		}
	})

	t.Run("notify hub only", func(t *testing.T) {
		d := New(config.Config{}, nil, nil)
		d.ConfigureNotifyHub(&NotifyHubConfig{
			BaseURL: "http://example.invalid",
			SendKey: "nh_send_test",
		})
		if got, want := d.Targets(), []string{"notify_hub"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("Targets() = %v, want %v", got, want)
		}
	})

	t.Run("nil dispatcher", func(t *testing.T) {
		var d *Dispatcher
		if got := d.Targets(); got != nil {
			t.Fatalf("nil Dispatcher.Targets() = %v, want nil", got)
		}
	})
}

func TestDispatcherWaitStopsAfterContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	d := New(config.Config{}, nil, nil)
	d.Start(ctx)
	d.Start(ctx)
	cancel()
	waitCtx, cancelWait := context.WithTimeout(context.Background(), time.Second)
	defer cancelWait()
	if !d.Wait(waitCtx) {
		t.Fatal("dispatcher did not stop after context cancellation")
	}
	var nilDispatcher *Dispatcher
	if !nilDispatcher.Wait(waitCtx) {
		t.Fatal("nil dispatcher should report stopped")
	}
}

func TestSetResultHandlerReceivesDeliveryOutcomes(t *testing.T) {
	t.Run("all targets succeed", func(t *testing.T) {
		webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer webhook.Close()
		notify := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"status":"success"}`))
		}))
		defer notify.Close()

		d := New(config.Config{
			AlertWebhookURL: webhook.URL,
			AlertTimeout:    2 * time.Second,
		}, nil, nil)
		d.ConfigureNotifyHub(&NotifyHubConfig{
			BaseURL: notify.URL,
			SendKey: "nh_send_test",
			Timeout: 2 * time.Second,
		})
		outcomes := make(chan Outcome, 1)
		d.SetResultHandler(func(o Outcome) {
			outcomes <- o
		})

		payload := Payload{
			Event: "run_failed",
			Task:  TaskInfo{ID: "task-1", Name: "backup", Type: "shell"},
			Run:   RunInfo{ID: "run-1", Status: "failed", Attempt: 1},
		}
		d.deliver(context.Background(), payload)

		var outcome Outcome
		select {
		case outcome = <-outcomes:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for outcome")
		}
		if outcome.Reason != "" {
			t.Fatalf("Outcome.Reason = %q, want empty", outcome.Reason)
		}
		if outcome.Payload.Run.ID != "run-1" {
			t.Fatalf("Outcome.Payload.Run.ID = %q, want run-1", outcome.Payload.Run.ID)
		}
		want := []TargetResult{
			{Target: "webhook", Status: "success"},
			{Target: "notify_hub", Status: "success"},
		}
		if !reflect.DeepEqual(outcome.Results, want) {
			t.Fatalf("Outcome.Results = %+v, want %+v", outcome.Results, want)
		}
	})

	t.Run("partial failure does not leak secrets or response body", func(t *testing.T) {
		replaceWaitBeforeRetry(t, func(ctx context.Context, delay time.Duration) bool {
			return true
		})
		webhook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("response-secret-body"))
		}))
		defer webhook.Close()
		notify := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"status":"success"}`))
		}))
		defer notify.Close()

		d := New(config.Config{
			AlertWebhookURL: webhook.URL,
			AlertTimeout:    2 * time.Second,
		}, nil, nil)
		d.ConfigureNotifyHub(&NotifyHubConfig{
			BaseURL: notify.URL,
			SendKey: "nh_send_test",
			Timeout: 2 * time.Second,
		})
		outcomes := make(chan Outcome, 1)
		d.SetResultHandler(func(o Outcome) {
			outcomes <- o
		})

		payload := Payload{
			Event: "run_failed",
			Task:  TaskInfo{ID: "task-1", Name: "backup", Type: "shell"},
			Run:   RunInfo{ID: "run-2", Status: "failed", Attempt: 1},
		}
		d.deliver(context.Background(), payload)

		var outcome Outcome
		select {
		case outcome = <-outcomes:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for outcome")
		}
		if outcome.Reason != "" {
			t.Fatalf("Outcome.Reason = %q, want empty", outcome.Reason)
		}
		if len(outcome.Results) != 2 {
			t.Fatalf("len(Outcome.Results) = %d, want 2", len(outcome.Results))
		}
		if outcome.Results[0].Target != "webhook" || outcome.Results[0].Status != "failed" {
			t.Fatalf("webhook result = %+v, want failed", outcome.Results[0])
		}
		if outcome.Results[1].Target != "notify_hub" || outcome.Results[1].Status != "success" {
			t.Fatalf("notify_hub result = %+v, want success", outcome.Results[1])
		}
		if outcome.Results[1].Error != "" {
			t.Fatalf("notify_hub error = %q, want empty", outcome.Results[1].Error)
		}
		errText := outcome.Results[0].Error
		if errText == "" {
			t.Fatal("webhook error is empty, want failure reason")
		}
		if strings.Contains(errText, "nh_send_test") {
			t.Fatalf("webhook error leaks send key: %q", errText)
		}
		if strings.Contains(errText, "response-secret-body") {
			t.Fatalf("webhook error leaks response body: %q", errText)
		}
	})
}

func TestQueueDropOutcome(t *testing.T) {
	t.Run("oldest dropped when full", func(t *testing.T) {
		m := metrics.New(nil, nil)
		d := New(config.Config{
			AlertWebhookURL: "http://example.invalid/",
			AlertTimeout:    time.Second,
		}, nil, m)
		d.ConfigureNotifyHub(&NotifyHubConfig{
			BaseURL: "http://example.invalid",
			SendKey: "nh_send_test",
			Timeout: time.Second,
		})
		outcomes := make(chan Outcome, 4)
		d.SetResultHandler(func(o Outcome) {
			outcomes <- o
		})

		for i := 0; i < queueSize; i++ {
			if !d.Enqueue(Payload{Run: RunInfo{ID: strconv.Itoa(i)}}) {
				t.Fatalf("enqueue %d failed", i)
			}
		}
		if !d.Enqueue(Payload{Run: RunInfo{ID: "newest"}}) {
			t.Fatal("enqueue newest failed")
		}

		var outcome Outcome
		select {
		case outcome = <-outcomes:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for drop outcome")
		}
		if outcome.Reason != ReasonQueueFull {
			t.Fatalf("Outcome.Reason = %q, want %q", outcome.Reason, ReasonQueueFull)
		}
		if outcome.Payload.Run.ID != "0" {
			t.Fatalf("Outcome.Payload.Run.ID = %q, want 0", outcome.Payload.Run.ID)
		}
		want := []TargetResult{
			{Target: "webhook", Status: "dropped", Error: "alert queue full"},
			{Target: "notify_hub", Status: "dropped", Error: "alert queue full"},
		}
		if !reflect.DeepEqual(outcome.Results, want) {
			t.Fatalf("Outcome.Results = %+v, want %+v", outcome.Results, want)
		}
		if got := alertDeliveryCount(t, m, "webhook", "dropped"); got != 1 {
			t.Fatalf("webhook dropped metric = %v, want 1", got)
		}
		if got := alertDeliveryCount(t, m, "notify_hub", "dropped"); got != 1 {
			t.Fatalf("notify_hub dropped metric = %v, want 1", got)
		}
	})

	t.Run("evicted oldest emits outcome when retry fails", func(t *testing.T) {
		m := metrics.New(nil, nil)
		d := New(config.Config{
			AlertWebhookURL: "http://example.invalid/",
			AlertTimeout:    time.Second,
		}, nil, m)
		d.ConfigureNotifyHub(&NotifyHubConfig{
			BaseURL: "http://example.invalid",
			SendKey: "nh_send_test",
			Timeout: time.Second,
		})
		outcomes := make(chan Outcome, 4)
		d.SetResultHandler(func(o Outcome) {
			outcomes <- o
		})

		oldHook := afterQueueFullPop
		afterQueueFullPop = func(d *Dispatcher) {
			// Refill the slot freed by evicting the oldest payload so the
			// retry send below fails.
			d.queue <- Payload{Run: RunInfo{ID: "concurrent-producer"}}
		}
		t.Cleanup(func() { afterQueueFullPop = oldHook })

		for i := 0; i < queueSize; i++ {
			if !d.Enqueue(Payload{Run: RunInfo{ID: strconv.Itoa(i)}}) {
				t.Fatalf("enqueue %d failed", i)
			}
		}
		if d.Enqueue(Payload{Run: RunInfo{ID: "newest"}}) {
			t.Fatal("enqueue newest returned true when freed slot was refilled, want false")
		}

		var got []Outcome
		for {
			select {
			case outcome := <-outcomes:
				got = append(got, outcome)
				continue
			default:
			}
			break
		}

		wantIDs := []string{"0", "newest"}
		if len(got) != len(wantIDs) {
			t.Fatalf("got %d outcomes, want %d: %+v", len(got), len(wantIDs), got)
		}
		wantResults := []TargetResult{
			{Target: "webhook", Status: "dropped", Error: "alert queue full"},
			{Target: "notify_hub", Status: "dropped", Error: "alert queue full"},
		}
		for i, wantID := range wantIDs {
			if got[i].Reason != ReasonQueueFull {
				t.Fatalf("outcome[%d].Reason = %q, want %q", i, got[i].Reason, ReasonQueueFull)
			}
			if got[i].Payload.Run.ID != wantID {
				t.Fatalf("outcome[%d].Payload.Run.ID = %q, want %q", i, got[i].Payload.Run.ID, wantID)
			}
			if !reflect.DeepEqual(got[i].Results, wantResults) {
				t.Fatalf("outcome[%d].Results = %+v, want %+v", i, got[i].Results, wantResults)
			}
		}
		if got := alertDeliveryCount(t, m, "webhook", "dropped"); got != 1 {
			t.Fatalf("webhook dropped metric = %v, want 1", got)
		}
		if got := alertDeliveryCount(t, m, "notify_hub", "dropped"); got != 1 {
			t.Fatalf("notify_hub dropped metric = %v, want 1", got)
		}
	})

	t.Run("disabled dispatcher emits disabled outcome", func(t *testing.T) {
		d := New(config.Config{}, nil, nil)
		outcomes := make(chan Outcome, 1)
		d.SetResultHandler(func(o Outcome) {
			outcomes <- o
		})
		if d.Enqueue(Payload{Run: RunInfo{ID: "run-disabled"}}) {
			t.Fatal("disabled dispatcher Enqueue returned true, want false")
		}
		var outcome Outcome
		select {
		case outcome = <-outcomes:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for disabled outcome")
		}
		if outcome.Reason != ReasonDisabled {
			t.Fatalf("Outcome.Reason = %q, want %q", outcome.Reason, ReasonDisabled)
		}
		if len(outcome.Results) != 0 {
			t.Fatalf("Outcome.Results = %+v, want empty", outcome.Results)
		}
		if outcome.Payload.Run.ID != "run-disabled" {
			t.Fatalf("Outcome.Payload.Run.ID = %q, want run-disabled", outcome.Payload.Run.ID)
		}
	})
}
