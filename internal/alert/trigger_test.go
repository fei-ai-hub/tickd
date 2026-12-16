package alert

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"tickd/internal/config"
	"tickd/internal/model"
)

type recordingAlertStore struct {
	statuses []model.AlertStatus
	err      error
}

func (s *recordingAlertStore) SetRunAlertStatus(ctx context.Context, runID string, status model.AlertStatus) error {
	s.statuses = append(s.statuses, status)
	return s.err
}

func TestTriggerStatusTransitions(t *testing.T) {
	payload := Payload{
		Event: "run_failed",
		Task:  TaskInfo{ID: "task-1", Name: "backup", Type: "shell"},
		Run:   RunInfo{ID: "run-1", Status: "failed", Attempt: 1},
	}

	t.Run("task alert disabled", func(t *testing.T) {
		store := &recordingAlertStore{}
		d := New(config.Config{
			AlertWebhookURL: "http://example.invalid/",
			AlertTimeout:    time.Second,
		}, nil, nil)
		outcomes := make(chan Outcome, 1)
		d.SetResultHandler(func(o Outcome) { outcomes <- o })

		Trigger(context.Background(), store, d, payload, false, nil)

		if want := []model.AlertStatus{model.AlertStatusDisabled}; !reflect.DeepEqual(store.statuses, want) {
			t.Fatalf("statuses = %v, want %v", store.statuses, want)
		}
		if len(d.queue) != 0 {
			t.Fatalf("queue len = %d, want 0", len(d.queue))
		}
		select {
		case outcome := <-outcomes:
			t.Fatalf("unexpected outcome for disabled task: %+v", outcome)
		default:
		}
	})

	t.Run("enabled without targets", func(t *testing.T) {
		store := &recordingAlertStore{}
		d := New(config.Config{}, nil, nil)

		Trigger(context.Background(), store, d, payload, true, nil)

		if want := []model.AlertStatus{model.AlertStatusUnconfigured}; !reflect.DeepEqual(store.statuses, want) {
			t.Fatalf("statuses = %v, want %v", store.statuses, want)
		}
		if len(d.queue) != 0 {
			t.Fatalf("queue len = %d, want 0", len(d.queue))
		}
	})

	t.Run("enabled with webhook target", func(t *testing.T) {
		store := &recordingAlertStore{}
		d := New(config.Config{
			AlertWebhookURL: "http://example.invalid/",
			AlertTimeout:    time.Second,
		}, nil, nil)

		Trigger(context.Background(), store, d, payload, true, nil)

		if want := []model.AlertStatus{model.AlertStatusPending}; !reflect.DeepEqual(store.statuses, want) {
			t.Fatalf("statuses = %v, want %v", store.statuses, want)
		}
		if len(d.queue) != 1 {
			t.Fatalf("queue len = %d, want 1", len(d.queue))
		}
	})

	t.Run("store error does not prevent enqueue", func(t *testing.T) {
		store := &recordingAlertStore{err: errors.New("store down")}
		d := New(config.Config{
			AlertWebhookURL: "http://example.invalid/",
			AlertTimeout:    time.Second,
		}, nil, nil)
		var logs bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&logs, nil))

		Trigger(context.Background(), store, d, payload, true, logger)

		if want := []model.AlertStatus{model.AlertStatusPending}; !reflect.DeepEqual(store.statuses, want) {
			t.Fatalf("statuses = %v, want %v", store.statuses, want)
		}
		if len(d.queue) != 1 {
			t.Fatalf("queue len = %d, want 1", len(d.queue))
		}
		if !strings.Contains(logs.String(), "set run alert status failed") {
			t.Fatalf("logs = %q, want warning about failed status write", logs.String())
		}
	})

	t.Run("nil dispatcher records unconfigured", func(t *testing.T) {
		store := &recordingAlertStore{}

		Trigger(context.Background(), store, nil, payload, true, nil)

		if want := []model.AlertStatus{model.AlertStatusUnconfigured}; !reflect.DeepEqual(store.statuses, want) {
			t.Fatalf("statuses = %v, want %v", store.statuses, want)
		}
	})
}
