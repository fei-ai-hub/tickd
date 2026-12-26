package store

import (
	"context"
	"fmt"
	"time"

	"tickd/internal/model"
)

// SetRunAlertStatus updates the aggregate alert status for a run. Missing runs
// are ignored so asynchronous callbacks after deletion succeed.
func (s *SQLiteStore) SetRunAlertStatus(ctx context.Context, runID string, status model.AlertStatus) error {
	if _, err := s.db.ExecContext(ctx,
		`UPDATE task_runs SET alert_status = ? WHERE id = ?`, string(status), runID); err != nil {
		return fmt.Errorf("set run alert status: %w", err)
	}
	return nil
}

// MarkPendingRunAlertsFailed fails runs whose alert delivery was still in
// progress when a process stopped. The alert queue is in-memory, so pending
// statuses cannot survive a restart.
func (s *SQLiteStore) MarkPendingRunAlertsFailed(ctx context.Context) (int, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE task_runs SET alert_status = ? WHERE alert_status = ?`,
		string(model.AlertStatusFailed), string(model.AlertStatusPending))
	if err != nil {
		return 0, fmt.Errorf("mark pending run alerts failed: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count pending run alerts: %w", err)
	}
	return int(affected), nil
}

// RecordRunAlertOutcome upserts per-target delivery outcomes for a run and
// recomputes the aggregate alert status from all persisted delivery rows.
func (s *SQLiteStore) RecordRunAlertOutcome(ctx context.Context, runID, reason string, deliveries []model.RunAlertDelivery) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin record alert outcome: %w", err)
	}
	defer tx.Rollback()

	var runCount int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_runs WHERE id = ?`, runID).Scan(&runCount); err != nil {
		return fmt.Errorf("check run for alert outcome: %w", err)
	}
	if runCount == 0 {
		return nil
	}

	now := time.Now().UTC()
	for _, delivery := range deliveries {
		updatedAt := delivery.UpdatedAt
		if updatedAt.IsZero() {
			updatedAt = now
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO run_alert_deliveries (run_id, target, status, error, updated_at)
			VALUES (?, ?, ?, ?, ?)
			ON CONFLICT(run_id, target) DO UPDATE SET
				status = excluded.status,
				error = excluded.error,
				updated_at = excluded.updated_at`,
			runID, delivery.Target, string(delivery.Status),
			truncateAlertError(delivery.Error), timeToMillis(updatedAt)); err != nil {
			return fmt.Errorf("upsert run alert delivery: %w", err)
		}
	}

	rows, err := tx.QueryContext(ctx, `SELECT status FROM run_alert_deliveries WHERE run_id = ?`, runID)
	if err != nil {
		return fmt.Errorf("list run alert delivery statuses: %w", err)
	}
	statuses := make([]model.AlertDeliveryStatus, 0, len(deliveries))
	for rows.Next() {
		var status string
		if err := rows.Scan(&status); err != nil {
			rows.Close()
			return fmt.Errorf("scan run alert delivery status: %w", err)
		}
		statuses = append(statuses, model.AlertDeliveryStatus(status))
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close run alert delivery statuses: %w", err)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("list run alert delivery statuses: %w", err)
	}

	alertStatus := aggregateAlertStatus(statuses, reason)
	if _, err := tx.ExecContext(ctx,
		`UPDATE task_runs SET alert_status = ? WHERE id = ?`, string(alertStatus), runID); err != nil {
		return fmt.Errorf("update run alert status from outcome: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit record alert outcome: %w", err)
	}
	return nil
}

// ListRunAlertDeliveries returns a run's per-target alert outcomes in fixed
// target order.
func (s *SQLiteStore) ListRunAlertDeliveries(ctx context.Context, runID string) ([]model.RunAlertDelivery, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT run_id, target, status, error, updated_at
		FROM run_alert_deliveries
		WHERE run_id = ?
		ORDER BY CASE target WHEN 'webhook' THEN 0 WHEN 'notify_hub' THEN 1 ELSE 2 END, target`, runID)
	if err != nil {
		return nil, fmt.Errorf("list run alert deliveries: %w", err)
	}
	defer rows.Close()

	deliveries := make([]model.RunAlertDelivery, 0)
	for rows.Next() {
		var (
			delivery  model.RunAlertDelivery
			status    string
			updatedAt int64
		)
		if err := rows.Scan(&delivery.RunID, &delivery.Target, &status, &delivery.Error, &updatedAt); err != nil {
			return nil, fmt.Errorf("scan run alert delivery: %w", err)
		}
		delivery.Status = model.AlertDeliveryStatus(status)
		delivery.UpdatedAt = timeFromMillis(updatedAt)
		deliveries = append(deliveries, delivery)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list run alert deliveries: %w", err)
	}
	return deliveries, nil
}

func aggregateAlertStatus(statuses []model.AlertDeliveryStatus, reason string) model.AlertStatus {
	if len(statuses) == 0 {
		switch reason {
		case "queue_full":
			return model.AlertStatusDropped
		case "disabled":
			return model.AlertStatusUnconfigured
		default:
			return model.AlertStatusFailed
		}
	}
	allSuccess := true
	hasSuccess := false
	allDropped := true
	for _, status := range statuses {
		if status == model.AlertDeliverySuccess {
			hasSuccess = true
		} else {
			allSuccess = false
		}
		if status != model.AlertDeliveryDropped {
			allDropped = false
		}
	}
	switch {
	case allSuccess:
		return model.AlertStatusSent
	case hasSuccess:
		return model.AlertStatusPartial
	case allDropped:
		return model.AlertStatusDropped
	default:
		return model.AlertStatusFailed
	}
}

func truncateAlertError(text string) string {
	const maxAlertErrorRunes = 1024
	runes := []rune(text)
	if len(runes) <= maxAlertErrorRunes {
		return text
	}
	return string(runes[:maxAlertErrorRunes])
}
