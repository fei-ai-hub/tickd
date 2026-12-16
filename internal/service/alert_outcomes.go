package service

import (
	"context"
	"time"

	"tickd/internal/alert"
	"tickd/internal/model"
)

// RecordAlertOutcome persists per-target delivery results and updates the run's
// aggregate alert status.
func (s *Service) RecordAlertOutcome(outcome alert.Outcome) {
	runID := outcome.Payload.Run.ID
	now := s.clock.Now().UTC()
	deliveries := make([]model.RunAlertDelivery, 0, len(outcome.Results))
	for _, result := range outcome.Results {
		deliveries = append(deliveries, model.RunAlertDelivery{
			RunID:     runID,
			Target:    result.Target,
			Status:    model.AlertDeliveryStatus(result.Status),
			Error:     result.Error,
			UpdatedAt: now,
		})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.store.RecordRunAlertOutcome(ctx, runID, outcome.Reason, deliveries); err != nil {
		s.logger.Error("record alert outcome", "run_id", runID, "event", outcome.Payload.Event, "error", err)
	}
}

// ListRunAlertDeliveries returns a run's per-target alert delivery results.
func (s *Service) ListRunAlertDeliveries(ctx context.Context, runID string) ([]model.RunAlertDelivery, error) {
	return s.store.ListRunAlertDeliveries(ctx, runID)
}
