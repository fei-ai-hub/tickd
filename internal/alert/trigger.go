package alert

import (
	"context"
	"log/slog"

	"tickd/internal/model"
)

const (
	// ReasonQueueFull marks an alert outcome dropped because the queue was full.
	ReasonQueueFull = "queue_full"
	// ReasonDisabled marks an alert outcome skipped because alerts are disabled.
	ReasonDisabled = "disabled"
)

// RunAlertStore persists the aggregate alert status for a run.
type RunAlertStore interface {
	SetRunAlertStatus(ctx context.Context, runID string, status model.AlertStatus) error
}

// Trigger records the trigger-time alert status for a run and enqueues the
// payload when a configured target is available.
func Trigger(ctx context.Context, store RunAlertStore, d *Dispatcher, payload Payload, taskAlertEnabled bool, logger *slog.Logger) {
	setStatus := func(status model.AlertStatus) {
		if store == nil {
			return
		}
		if err := store.SetRunAlertStatus(ctx, payload.Run.ID, status); err != nil && logger != nil {
			logger.Warn("set run alert status failed", "run_id", payload.Run.ID, "status", string(status), "error", err)
		}
	}

	if !taskAlertEnabled {
		setStatus(model.AlertStatusDisabled)
		return
	}
	if len(d.Targets()) == 0 {
		setStatus(model.AlertStatusUnconfigured)
		return
	}
	setStatus(model.AlertStatusPending)
	if !d.Enqueue(payload) {
		if len(d.Targets()) == 0 {
			setStatus(model.AlertStatusUnconfigured)
		} else {
			setStatus(model.AlertStatusDropped)
		}
	}
}
