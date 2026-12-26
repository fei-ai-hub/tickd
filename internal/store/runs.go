package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"tickd/internal/model"
)

const runSelect = `SELECT
		id, task_id, task_name, task_type, trigger, status, attempt, retry_of_run_id,
		scheduled_at, started_at, finished_at, duration_ms, exit_code, http_status,
		error, reason, misfire, dispatch_when_disabled, config_snapshot_json, log_path,
		log_size, log_truncated, alert_status, cancel_requested, created_at
		FROM task_runs`

// runSummarySelect omits the potentially large config snapshot for listings.
const runSummarySelect = `SELECT
		id, task_id, task_name, task_type, trigger, status, attempt, retry_of_run_id,
		scheduled_at, started_at, finished_at, duration_ms, exit_code, http_status,
		error, reason, misfire, dispatch_when_disabled, log_path, log_size,
		log_truncated, alert_status, cancel_requested, created_at
		FROM task_runs`

// GetRun fetches a run by ID.
func (s *SQLiteStore) GetRun(ctx context.Context, id string) (*model.TaskRun, error) {
	row := s.db.QueryRowContext(ctx, runSelect+` WHERE id = ?`, id)
	run, err := scanRun(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return run, err
}

// LatestRunForTask returns the newest run for a task, or nil when none exists.
func (s *SQLiteStore) LatestRunForTask(ctx context.Context, taskID string) (*model.TaskRun, error) {
	row := s.db.QueryRowContext(ctx, runSummarySelect+`
		WHERE task_id = ? ORDER BY created_at DESC, id DESC LIMIT 1`, taskID)
	run, err := scanRunSummary(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("latest run for task: %w", err)
	}
	return run, nil
}

// BuildRunWhere builds shared run list/summary filters. Placeholder order
// follows the returned args.
func buildRunWhere(filter RunFilter) (string, []any) {
	where := []string{"1 = 1"}
	args := make([]any, 0, 10)
	if filter.TaskID != "" {
		where = append(where, "task_id = ?")
		args = append(args, filter.TaskID)
	}
	if len(filter.Statuses) > 0 {
		where = append(where, "status IN ("+placeholders(len(filter.Statuses))+")")
		for _, value := range filter.Statuses {
			args = append(args, value)
		}
	}
	if len(filter.AlertStatuses) > 0 {
		where = append(where, "alert_status IN ("+placeholders(len(filter.AlertStatuses))+")")
		for _, value := range filter.AlertStatuses {
			args = append(args, value)
		}
	}
	if filter.Trigger != "" {
		where = append(where, "trigger = ?")
		args = append(args, filter.Trigger)
	}
	if filter.RetryOfRunID != "" {
		where = append(where, "retry_of_run_id = ?")
		args = append(args, filter.RetryOfRunID)
	}
	if filter.From != nil {
		where = append(where, "created_at >= ?")
		args = append(args, timeToMillis(*filter.From))
	}
	if filter.To != nil {
		where = append(where, "created_at <= ?")
		args = append(args, timeToMillis(*filter.To))
	}
	return strings.Join(where, " AND "), args
}

func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// ListRuns returns a paginated run listing.
func (s *SQLiteStore) ListRuns(ctx context.Context, filter RunFilter) (Page[model.TaskRun], error) {
	filter.Page, filter.PageSize = normalizePage(filter.Page, filter.PageSize)
	clause, args := buildRunWhere(filter)

	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_runs WHERE `+clause, args...).Scan(&total); err != nil {
		return Page[model.TaskRun]{}, fmt.Errorf("count runs: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, runSummarySelect+` WHERE `+clause+` ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`,
		append(args, filter.PageSize, (filter.Page-1)*filter.PageSize)...)
	if err != nil {
		return Page[model.TaskRun]{}, fmt.Errorf("list runs: %w", err)
	}
	defer rows.Close()
	items := make([]model.TaskRun, 0, filter.PageSize)
	for rows.Next() {
		run, err := scanRunSummary(rows)
		if err != nil {
			return Page[model.TaskRun]{}, fmt.Errorf("scan run: %w", err)
		}
		items = append(items, *run)
	}
	if err := rows.Err(); err != nil {
		return Page[model.TaskRun]{}, fmt.Errorf("list runs: %w", err)
	}
	return Page[model.TaskRun]{Items: items, Total: total, Page: filter.Page, PageSize: filter.PageSize}, nil
}

// RunSummary aggregates run counts and duration for the scope filters.
func (s *SQLiteStore) RunSummary(ctx context.Context, filter RunFilter) (RunSummary, error) {
	clause, args := buildRunWhere(filter)
	var summary RunSummary
	err := s.db.QueryRowContext(ctx, `SELECT
		COUNT(*),
		COALESCE(SUM(CASE WHEN status IN ('queued', 'running') THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN status = 'succeeded' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN status IN ('failed', 'timed_out') THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN alert_status IN ('failed', 'partial', 'dropped') THEN 1 ELSE 0 END), 0),
		COALESCE(CAST(AVG(CASE WHEN finished_at IS NOT NULL THEN duration_ms END) AS INTEGER), 0)
		FROM task_runs WHERE `+clause, args...).Scan(
		&summary.Total,
		&summary.Running,
		&summary.Succeeded,
		&summary.Failed,
		&summary.AlertAbnormal,
		&summary.AvgDurationMS,
	)
	if err != nil {
		return RunSummary{}, fmt.Errorf("summarize runs: %w", err)
	}
	return summary, nil
}

// EnqueueScheduledRun atomically advances a task schedule and records its run.
func (s *SQLiteStore) EnqueueScheduledRun(ctx context.Context, taskID string, expectedNext time.Time, expectedRevision int64, next *time.Time, enabled bool, run *model.TaskRun, maxQueue int) (bool, model.RunStatus, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, "", fmt.Errorf("begin schedule run: %w", err)
	}
	res, err := tx.ExecContext(ctx, `
		UPDATE tasks SET next_run_at = ?, enabled = ?, revision = revision + 1
		WHERE id = ? AND enabled = 1 AND deleted_at IS NULL AND next_run_at = ? AND revision = ?`,
		nullTimeMillis(next), boolToInt(enabled), taskID, timeToMillis(expectedNext), expectedRevision)
	if err != nil {
		tx.Rollback()
		return false, "", fmt.Errorf("advance task schedule: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		tx.Rollback()
		return false, "", fmt.Errorf("advance task schedule: %w", err)
	}
	if affected == 0 {
		tx.Rollback()
		return false, "", nil
	}

	queued, err := countQueuedTx(ctx, tx)
	if err != nil {
		tx.Rollback()
		return false, "", err
	}
	if queued >= maxQueue {
		run.Status = model.RunSkipped
		run.Reason = "queue_full"
		run.FinishedAt = timePtr(run.CreatedAt)
		run.DurationMS = 0
	} else {
		run.Status = model.RunQueued
	}
	if err := insertRunTx(ctx, tx, run); err != nil {
		tx.Rollback()
		return false, "", err
	}
	if err := tx.Commit(); err != nil {
		return false, "", fmt.Errorf("commit scheduled run: %w", err)
	}
	return true, run.Status, nil
}

// SkipScheduledRun atomically advances a task schedule and records a skipped
// run. It is used when a schedule has no further occurrence (a once task that
// was missed), so the skipped occurrence stays visible instead of disappearing
// without a trace.
func (s *SQLiteStore) SkipScheduledRun(ctx context.Context, taskID string, expectedNext time.Time,
	expectedRevision int64, next *time.Time, enabled bool, run *model.TaskRun, reason string) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin skipped run: %w", err)
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `
		UPDATE tasks SET next_run_at = ?, enabled = ?, revision = revision + 1
		WHERE id = ? AND enabled = 1 AND deleted_at IS NULL AND next_run_at = ? AND revision = ?`,
		nullTimeMillis(next), boolToInt(enabled), taskID, timeToMillis(expectedNext), expectedRevision)
	if err != nil {
		return false, fmt.Errorf("advance task schedule: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("advance task schedule: %w", err)
	}
	if affected == 0 {
		return false, nil
	}

	run.Status = model.RunSkipped
	run.Reason = reason
	run.FinishedAt = timePtr(run.CreatedAt)
	run.DurationMS = 0
	if err := insertRunTx(ctx, tx, run); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit skipped run: %w", err)
	}
	return true, nil
}

// CreateManualRun queues an explicit run, enforcing overlap and queue limits.
func (s *SQLiteStore) CreateManualRun(ctx context.Context, run *model.TaskRun, expectedRevision int64, maxQueue int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin manual run: %w", err)
	}
	var (
		deletedAt   sql.NullInt64
		concurrency string
		revision    int64
	)
	err = tx.QueryRowContext(ctx,
		`SELECT deleted_at, concurrency_policy, revision FROM tasks WHERE id = ?`, run.TaskID).Scan(&deletedAt, &concurrency, &revision)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && deletedAt.Valid) {
		tx.Rollback()
		return ErrNotFound
	}
	if err != nil {
		tx.Rollback()
		return fmt.Errorf("load task for manual run: %w", err)
	}
	if expectedRevision > 0 && revision != expectedRevision {
		tx.Rollback()
		return ErrConflict
	}
	if model.ConcurrencyPolicy(concurrency) == model.ConcurrencyForbid {
		var running int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM task_runs WHERE task_id = ? AND status = 'running'`, run.TaskID).Scan(&running); err != nil {
			tx.Rollback()
			return fmt.Errorf("count running runs: %w", err)
		}
		if running > 0 {
			tx.Rollback()
			return ErrOverlap
		}
	}
	queued, err := countQueuedTx(ctx, tx)
	if err != nil {
		tx.Rollback()
		return err
	}
	if queued >= maxQueue {
		tx.Rollback()
		return ErrQueueFull
	}
	run.Status = model.RunQueued
	if err := insertRunTx(ctx, tx, run); err != nil {
		tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit manual run: %w", err)
	}
	return nil
}

// CreateRetryRun queues a retry if the task is still active. The caller owns
// retry policy; this method only enforces deletion/disable and queue limits.
func (s *SQLiteStore) CreateRetryRun(ctx context.Context, run *model.TaskRun, maxQueue int) (bool, model.RunStatus, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, "", fmt.Errorf("begin retry run: %w", err)
	}
	created, status, err := queueRetryTx(ctx, tx, run, maxQueue)
	if err != nil {
		tx.Rollback()
		return false, "", err
	}
	if !created {
		tx.Rollback()
		return false, "", nil
	}
	if err := tx.Commit(); err != nil {
		return false, "", fmt.Errorf("commit retry run: %w", err)
	}
	return true, status, nil
}

// queueRetryTx inserts a retry run into an existing transaction. It returns
// created=false when the task is deleted, paused or disabled.
func queueRetryTx(ctx context.Context, tx *sql.Tx, run *model.TaskRun, maxQueue int) (bool, model.RunStatus, error) {
	var enabled, paused int
	var deletedAt sql.NullInt64
	err := tx.QueryRowContext(ctx,
		`SELECT enabled, paused, deleted_at FROM tasks WHERE id = ?`, run.TaskID).Scan(&enabled, &paused, &deletedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", nil
	}
	if err != nil {
		return false, "", fmt.Errorf("load task for retry: %w", err)
	}
	if deletedAt.Valid || paused == 1 {
		return false, "", nil
	}
	if enabled == 0 && !run.DispatchWhenDisabled {
		return false, "", nil
	}
	queued, err := countQueuedTx(ctx, tx)
	if err != nil {
		return false, "", err
	}
	if queued >= maxQueue {
		run.Status = model.RunSkipped
		run.Reason = "queue_full"
		run.FinishedAt = timePtr(run.CreatedAt)
		run.DurationMS = 0
	} else {
		run.Status = model.RunQueued
	}
	if err := insertRunTx(ctx, tx, run); err != nil {
		return false, "", err
	}
	return true, run.Status, nil
}

// ClaimNextRun claims the oldest due queued run for execution. Runs belonging
// to deleted tasks or overlapping forbidden runs are marked skipped inline.
func (s *SQLiteStore) ClaimNextRun(ctx context.Context, now time.Time) (*model.TaskRun, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin claim run: %w", err)
	}
	defer tx.Rollback()

	for attempts := 0; attempts < 100; attempts++ {
		row := tx.QueryRowContext(ctx, `
			SELECT r.id, r.task_id, r.task_name, r.task_type, r.trigger, r.status,
			       r.attempt, r.retry_of_run_id, r.scheduled_at, r.started_at,
			       r.finished_at, r.duration_ms, r.exit_code, r.http_status,
			       r.error, r.reason, r.misfire, r.dispatch_when_disabled,
			       r.config_snapshot_json, r.log_path, r.log_size, r.log_truncated,
			       r.cancel_requested, r.created_at, t.deleted_at, t.enabled, t.paused
			FROM task_runs r JOIN tasks t ON t.id = r.task_id
			WHERE r.status = 'queued' AND r.scheduled_at <= ?
			ORDER BY r.scheduled_at ASC, r.created_at ASC
			LIMIT 1`, timeToMillis(now))
		run, deletedAt, enabled, paused, err := scanClaimedRun(row)
		if errors.Is(err, sql.ErrNoRows) {
			if err := tx.Commit(); err != nil {
				return nil, fmt.Errorf("commit claim run: %w", err)
			}
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("claim run: %w", err)
		}

		if deletedAt.Valid {
			if err := markSkippedTx(ctx, tx, run.ID, "task_deleted", now); err != nil {
				return nil, err
			}
			continue
		}
		if enabled == 0 && run.Trigger != model.TriggerManual && !run.DispatchWhenDisabled {
			if err := markSkippedTx(ctx, tx, run.ID, "task_disabled", now); err != nil {
				return nil, err
			}
			continue
		}
		if paused == 1 && run.Trigger != model.TriggerManual {
			if err := markSkippedTx(ctx, tx, run.ID, "task_paused", now); err != nil {
				return nil, err
			}
			continue
		}
		if run.CancelRequested {
			if err := markCanceledTx(ctx, tx, run.ID, "manual_cancel", now); err != nil {
				return nil, err
			}
			continue
		}
		var snapshot model.RunSnapshot
		if err := json.Unmarshal(run.ConfigSnapshot, &snapshot); err != nil {
			if err := markSkippedTx(ctx, tx, run.ID, "invalid_snapshot", now); err != nil {
				return nil, err
			}
			continue
		}
		if snapshot.ConcurrencyPolicy == "" {
			snapshot.ConcurrencyPolicy = model.ConcurrencyForbid
		}
		if snapshot.ConcurrencyPolicy == model.ConcurrencyForbid {
			var running int
			if err := tx.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM task_runs WHERE task_id = ? AND status = 'running'`, run.TaskID).Scan(&running); err != nil {
				return nil, fmt.Errorf("count running runs: %w", err)
			}
			if running > 0 {
				if run.Trigger == model.TriggerRetry {
					// Retries carry the only attempt to finish a failed chain; defer
					// them until the overlapping run finishes instead of dropping
					// their deferred failure alert.
					if _, err := tx.ExecContext(ctx, `
						UPDATE task_runs SET scheduled_at = ?
						WHERE id = ? AND status = 'queued'`,
						timeToMillis(now.Add(time.Second)), run.ID); err != nil {
						return nil, fmt.Errorf("defer overlapping retry: %w", err)
					}
					continue
				}
				if err := markSkippedTx(ctx, tx, run.ID, "overlap", now); err != nil {
					return nil, err
				}
				continue
			}
		}
		res, err := tx.ExecContext(ctx, `
			UPDATE task_runs SET status = 'running', started_at = ?
			WHERE id = ? AND status = 'queued'`, timeToMillis(now), run.ID)
		if err != nil {
			return nil, fmt.Errorf("mark run running: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return nil, fmt.Errorf("mark run running: %w", err)
		}
		if affected != 1 {
			continue
		}
		if err := tx.Commit(); err != nil {
			return nil, fmt.Errorf("commit claim run: %w", err)
		}
		run.Status = model.RunRunning
		run.StartedAt = timePtr(now)
		return run, nil
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit claim run: %w", err)
	}
	return nil, nil
}

// SetRunLogPath records the log file path as soon as the runner creates it.
// This preserves logs for runs that are killed before FinishRun.
func (s *SQLiteStore) SetRunLogPath(ctx context.Context, runID, path string) error {
	if _, err := s.db.ExecContext(ctx,
		`UPDATE task_runs SET log_path = ? WHERE id = ? AND status = 'running'`, path, runID); err != nil {
		return fmt.Errorf("set run log path: %w", err)
	}
	return nil
}

type rowQueryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

type finishedRun struct {
	ID         string
	TaskID     string
	TaskName   string
	TaskType   model.TaskType
	Status     model.RunStatus
	Error      string
	Reason     string
	FinishedAt time.Time
}

func finishRunTx(ctx context.Context, q rowQueryer, runID string, finish RunFinish) (*finishedRun, error) {
	row := q.QueryRowContext(ctx, `
		UPDATE task_runs SET
			status = CASE WHEN cancel_requested = 1 THEN 'canceled' ELSE ? END,
			reason = CASE WHEN cancel_requested = 1 THEN 'manual_cancel' ELSE ? END,
			error = CASE WHEN cancel_requested = 1 THEN 'canceled by user' ELSE ? END,
			finished_at = ?, duration_ms = ?, exit_code = ?, http_status = ?,
			log_path = ?, log_size = ?, log_truncated = ?
		WHERE id = ? AND status = 'running'
		RETURNING status, task_id, task_name, task_type, error, reason`,
		string(finish.Status), finish.Reason, finish.Error,
		timeToMillis(finish.FinishedAt), finish.DurationMS,
		nullIntPtr(finish.ExitCode), nullIntPtr(finish.HTTPStatus),
		finish.LogPath, finish.LogSize, boolToInt(finish.LogTruncated), runID)
	var (
		actual   string
		taskID   string
		taskName string
		taskType string
		errText  string
		reason   string
	)
	if err := row.Scan(&actual, &taskID, &taskName, &taskType, &errText, &reason); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrConflict
		}
		return nil, fmt.Errorf("finish run: %w", err)
	}
	return &finishedRun{
		ID: runID, TaskID: taskID, TaskName: taskName,
		TaskType: model.TaskType(taskType), Status: model.RunStatus(actual),
		Error: errText, Reason: reason, FinishedAt: finish.FinishedAt,
	}, nil
}

// FinishRun writes the terminal state of a running attempt. A pending cancel
// request wins over the executor result.
func (s *SQLiteStore) FinishRun(ctx context.Context, runID string, finish RunFinish) (model.RunStatus, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("begin finish run: %w", err)
	}
	defer tx.Rollback()
	finished, err := finishRunTx(ctx, tx, runID, finish)
	if err != nil {
		return "", err
	}
	if err := applyFailurePoolFinishTx(ctx, tx, finished); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("commit finish run: %w", err)
	}
	return finished.Status, nil
}

// FinishRunWithRetry writes the terminal state and optionally inserts the
// retry run in the same transaction. retryQueued reports whether the retry was
// actually queued (a skipped retry still gets a run row when the queue is full).
func (s *SQLiteStore) FinishRunWithRetry(ctx context.Context, runID string, finish RunFinish,
	retry *model.TaskRun, maxQueue int) (model.RunStatus, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false, fmt.Errorf("begin finish run: %w", err)
	}
	finished, err := finishRunTx(ctx, tx, runID, finish)
	if err != nil {
		tx.Rollback()
		return "", false, err
	}
	retryQueued := false
	if retry != nil && (finished.Status == model.RunFailed || finished.Status == model.RunTimedOut) {
		created, retryStatus, err := queueRetryTx(ctx, tx, retry, maxQueue)
		if err != nil {
			tx.Rollback()
			return "", false, err
		}
		retryQueued = created && retryStatus == model.RunQueued
	}
	if !retryQueued {
		if err := applyFailurePoolFinishTx(ctx, tx, finished); err != nil {
			tx.Rollback()
			return "", false, err
		}
	}
	if err := tx.Commit(); err != nil {
		return "", false, fmt.Errorf("commit finish run: %w", err)
	}
	return finished.Status, retryQueued, nil
}

// RequestCancel cancels a queued run or requests cancellation of a running one.
func (s *SQLiteStore) RequestCancel(ctx context.Context, runID string, now time.Time) (model.RunStatus, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("begin cancel run: %w", err)
	}
	defer tx.Rollback()

	var status string
	err = tx.QueryRowContext(ctx, `SELECT status FROM task_runs WHERE id = ?`, runID).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("load run for cancel: %w", err)
	}
	switch model.RunStatus(status) {
	case model.RunQueued:
		if err := markCanceledTx(ctx, tx, runID, "manual_cancel", now); err != nil {
			return "", err
		}
		if err := tx.Commit(); err != nil {
			return "", fmt.Errorf("commit cancel run: %w", err)
		}
		return model.RunCanceled, nil
	case model.RunRunning:
		if _, err := tx.ExecContext(ctx,
			`UPDATE task_runs SET cancel_requested = 1 WHERE id = ?`, runID); err != nil {
			return "", fmt.Errorf("request run cancellation: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return "", fmt.Errorf("commit cancel request: %w", err)
		}
		return model.RunRunning, nil
	default:
		return "", ErrConflict
	}
}

// RecoveredRun describes a run recovered from the running state and whether an
// automatic retry was queued for it.
type RecoveredRun struct {
	Run         model.TaskRun
	RetryQueued bool
}

// RecoverRunning marks runs left running by a previous process as interrupted.
func (s *SQLiteStore) RecoverRunning(ctx context.Context, now time.Time) ([]model.TaskRun, error) {
	recovered, _, err := s.RecoverRunningWithRetries(ctx, now, 0, nil)
	if err != nil {
		return nil, err
	}
	runs := make([]model.TaskRun, len(recovered))
	for i := range recovered {
		runs[i] = recovered[i].Run
	}
	return runs, nil
}

// RecoverRunningWithRetries marks interrupted runs and, when retryFor is
// provided, creates eligible retry runs in the same transaction.
func (s *SQLiteStore) RecoverRunningWithRetries(ctx context.Context, now time.Time, maxQueue int,
	retryFor func(*model.TaskRun, time.Time) *model.TaskRun) ([]RecoveredRun, int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("begin recovery: %w", err)
	}
	defer tx.Rollback()

	rows, err := tx.QueryContext(ctx, runSelect+` WHERE status = 'running'`)
	if err != nil {
		return nil, 0, fmt.Errorf("list running runs: %w", err)
	}
	var runs []model.TaskRun
	for rows.Next() {
		run, err := scanRun(rows)
		if err != nil {
			rows.Close()
			return nil, 0, fmt.Errorf("scan running run: %w", err)
		}
		runs = append(runs, *run)
	}
	if err := rows.Close(); err != nil {
		return nil, 0, fmt.Errorf("close running runs: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("list running runs: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE task_runs
		SET status = CASE WHEN cancel_requested = 1 THEN 'canceled' ELSE 'interrupted' END,
		    reason = CASE WHEN cancel_requested = 1 THEN 'manual_cancel' ELSE 'process_restart' END,
		    error = CASE WHEN cancel_requested = 1 THEN 'canceled by user' ELSE error END,
		    finished_at = ?,
		    duration_ms = CASE WHEN started_at IS NULL THEN 0 ELSE ? - started_at END
		WHERE status = 'running'`, timeToMillis(now), timeToMillis(now)); err != nil {
		return nil, 0, fmt.Errorf("mark interrupted runs: %w", err)
	}
	finishedAt := now
	for i := range runs {
		runs[i].FinishedAt = &finishedAt
		if runs[i].StartedAt != nil {
			runs[i].DurationMS = now.Sub(*runs[i].StartedAt).Milliseconds()
			if runs[i].DurationMS < 0 {
				runs[i].DurationMS = 0
			}
		} else {
			runs[i].DurationMS = 0
		}
		if runs[i].CancelRequested {
			runs[i].Status = model.RunCanceled
			runs[i].Reason = "manual_cancel"
			runs[i].Error = "canceled by user"
		} else {
			runs[i].Status = model.RunInterrupted
			runs[i].Reason = "process_restart"
		}
	}
	recovered := make([]RecoveredRun, len(runs))
	for i := range runs {
		recovered[i].Run = runs[i]
	}
	queuedRetries := 0
	if retryFor != nil {
		for i := range runs {
			if runs[i].CancelRequested {
				continue
			}
			retry := retryFor(&runs[i], now)
			if retry == nil {
				continue
			}
			created, status, err := queueRetryTx(ctx, tx, retry, maxQueue)
			if err != nil {
				return nil, 0, fmt.Errorf("schedule recovery retry: %w", err)
			}
			if created && status == model.RunQueued {
				queuedRetries++
				recovered[i].RetryQueued = true
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, 0, fmt.Errorf("commit recovery: %w", err)
	}
	return recovered, queuedRetries, nil
}

// MarkRunningInterrupted records runs still running at shutdown as interrupted.
func (s *SQLiteStore) MarkRunningInterrupted(ctx context.Context, reason string, now time.Time) (int, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE task_runs
		SET status = CASE WHEN cancel_requested = 1 THEN 'canceled' ELSE 'interrupted' END,
		    reason = CASE WHEN cancel_requested = 1 THEN 'manual_cancel' ELSE ? END,
		    error = CASE WHEN cancel_requested = 1 THEN 'canceled by user' ELSE error END,
		    finished_at = ?,
		    duration_ms = CASE WHEN started_at IS NULL THEN 0 ELSE ? - started_at END
		WHERE status = 'running'`, reason, timeToMillis(now), timeToMillis(now))
	if err != nil {
		return 0, fmt.Errorf("mark interrupted runs: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("mark interrupted runs: %w", err)
	}
	return int(affected), nil
}

// CountQueued returns the number of queued runs.
func (s *SQLiteStore) CountQueued(ctx context.Context) (int, error) {
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_runs WHERE status = 'queued'`).Scan(&count); err != nil {
		return 0, fmt.Errorf("count queued runs: %w", err)
	}
	return count, nil
}

// CountRunning returns the number of running runs.
func (s *SQLiteStore) CountRunning(ctx context.Context) (int, error) {
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_runs WHERE status = 'running'`).Scan(&count); err != nil {
		return 0, fmt.Errorf("count running runs: %w", err)
	}
	return count, nil
}

// CountTasks returns the number of active tasks, optionally filtered by
// enabled state.
func (s *SQLiteStore) CountTasks(ctx context.Context, enabled *bool) (int, error) {
	query := `SELECT COUNT(*) FROM tasks WHERE deleted_at IS NULL`
	args := []any{}
	if enabled != nil {
		query += ` AND enabled = ?`
		args = append(args, boolToInt(*enabled))
	}
	var count int
	if err := s.db.QueryRowContext(ctx, query, args...).Scan(&count); err != nil {
		return 0, fmt.Errorf("count tasks: %w", err)
	}
	return count, nil
}

// PurgeRuns deletes terminal runs older than cutoff or beyond maxPerTask and
// returns their relative log paths. A zero cutoff disables age-based deletion.
func (s *SQLiteStore) PurgeRuns(ctx context.Context, cutoff time.Time, maxPerTask, limit int) ([]string, error) {
	if limit <= 0 {
		limit = 500
	}
	if maxPerTask < 1 {
		maxPerTask = 1
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin purge runs: %w", err)
	}
	defer tx.Rollback()

	query := `
		SELECT id, log_path FROM task_runs
		WHERE status NOT IN ('queued', 'running') AND finished_at IS NOT NULL`
	args := []any{}
	if !cutoff.IsZero() {
		query += ` AND (finished_at < ? OR id IN (
			SELECT id FROM (
				SELECT id, ROW_NUMBER() OVER (
					PARTITION BY task_id ORDER BY created_at DESC, id DESC
				) AS rn
				FROM task_runs WHERE status NOT IN ('queued', 'running')
			) ranked WHERE ranked.rn > ?
		))`
		args = append(args, timeToMillis(cutoff), maxPerTask)
	} else {
		query += ` AND id IN (
			SELECT id FROM (
				SELECT id, ROW_NUMBER() OVER (
					PARTITION BY task_id ORDER BY created_at DESC, id DESC
				) AS rn
				FROM task_runs WHERE status NOT IN ('queued', 'running')
			) ranked WHERE ranked.rn > ?
		)`
		args = append(args, maxPerTask)
	}
	query += ` ORDER BY finished_at ASC LIMIT ?`
	args = append(args, limit)

	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("select purge runs: %w", err)
	}
	var ids []string
	var paths []string
	for rows.Next() {
		var id, path string
		if err := rows.Scan(&id, &path); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan purge run: %w", err)
		}
		ids = append(ids, id)
		paths = append(paths, path)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close purge runs: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("select purge runs: %w", err)
	}
	if len(ids) == 0 {
		if err := tx.Commit(); err != nil {
			return nil, fmt.Errorf("commit purge runs: %w", err)
		}
		return nil, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	deleteArgs := make([]any, len(ids))
	for i, id := range ids {
		deleteArgs[i] = id
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM task_runs WHERE id IN (`+placeholders+`)`, deleteArgs...); err != nil {
		return nil, fmt.Errorf("delete purge runs: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit purge runs: %w", err)
	}
	return paths, nil
}

// RunExists reports whether a run ID is still present.
func (s *SQLiteStore) RunExists(ctx context.Context, id string) (bool, error) {
	var exists int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM task_runs WHERE id = ?`, id).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check run exists: %w", err)
	}
	return true, nil
}

func insertRunTx(ctx context.Context, tx *sql.Tx, run *model.TaskRun) error {
	_, err := tx.ExecContext(ctx, `
		INSERT INTO task_runs (
			id, task_id, task_name, task_type, trigger, status, attempt,
			retry_of_run_id, scheduled_at, started_at, finished_at, duration_ms,
			exit_code, http_status, error, reason, misfire, dispatch_when_disabled,
			config_snapshot_json, log_path, log_size, log_truncated, cancel_requested,
			created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		run.ID, run.TaskID, run.TaskName, string(run.TaskType), string(run.Trigger),
		string(run.Status), run.Attempt, run.RetryOfRunID, timeToMillis(run.ScheduledAt),
		nullTimeMillis(run.StartedAt), nullTimeMillis(run.FinishedAt), run.DurationMS,
		nullIntPtr(run.ExitCode), nullIntPtr(run.HTTPStatus), run.Error, run.Reason,
		boolToInt(run.Misfire), boolToInt(run.DispatchWhenDisabled),
		string(run.ConfigSnapshot), run.LogPath, run.LogSize,
		boolToInt(run.LogTruncated), boolToInt(run.CancelRequested), timeToMillis(run.CreatedAt),
	)
	return mapConstraintError(err)
}

func countQueuedTx(ctx context.Context, tx *sql.Tx) (int, error) {
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_runs WHERE status = 'queued'`).Scan(&count); err != nil {
		return 0, fmt.Errorf("count queued runs: %w", err)
	}
	return count, nil
}

func markSkippedTx(ctx context.Context, tx *sql.Tx, runID, reason string, now time.Time) error {
	_, err := tx.ExecContext(ctx, `
		UPDATE task_runs SET status = 'skipped', reason = ?, finished_at = ?, duration_ms = 0
		WHERE id = ? AND status = 'queued'`, reason, timeToMillis(now), runID)
	if err != nil {
		return fmt.Errorf("mark run skipped: %w", err)
	}
	return nil
}

func markCanceledTx(ctx context.Context, tx *sql.Tx, runID, reason string, now time.Time) error {
	_, err := tx.ExecContext(ctx, `
		UPDATE task_runs SET status = 'canceled', reason = ?, finished_at = ?, duration_ms = 0
		WHERE id = ? AND status = 'queued'`, reason, timeToMillis(now), runID)
	if err != nil {
		return fmt.Errorf("mark run canceled: %w", err)
	}
	return nil
}

func scanRun(scanner rowScanner) (*model.TaskRun, error) {
	var (
		run                  model.TaskRun
		taskType             string
		trigger              string
		status               string
		retryOf              sql.NullString
		scheduledAt          int64
		startedAt            sql.NullInt64
		finishedAt           sql.NullInt64
		exitCode             sql.NullInt64
		httpStatus           sql.NullInt64
		misfire              int
		dispatchWhenDisabled int
		snapshot             string
		logTruncated         int
		alertStatus          string
		cancelReq            int
		createdAt            int64
	)
	err := scanner.Scan(
		&run.ID, &run.TaskID, &run.TaskName, &taskType, &trigger, &status, &run.Attempt,
		&retryOf, &scheduledAt, &startedAt, &finishedAt, &run.DurationMS, &exitCode,
		&httpStatus, &run.Error, &run.Reason, &misfire, &dispatchWhenDisabled, &snapshot,
		&run.LogPath, &run.LogSize, &logTruncated, &alertStatus, &cancelReq, &createdAt,
	)
	if err != nil {
		return nil, err
	}
	run.TaskType = model.TaskType(taskType)
	run.Trigger = model.RunTrigger(trigger)
	run.Status = model.RunStatus(status)
	run.AlertStatus = model.AlertStatus(alertStatus)
	run.RetryOfRunID = nullStringPtr(retryOf)
	run.ScheduledAt = timeFromMillis(scheduledAt)
	run.StartedAt = timePtrFromNull(startedAt)
	run.FinishedAt = timePtrFromNull(finishedAt)
	run.ExitCode = intPtrFromNull(exitCode)
	run.HTTPStatus = intPtrFromNull(httpStatus)
	run.Misfire = misfire != 0
	run.DispatchWhenDisabled = dispatchWhenDisabled != 0
	run.ConfigSnapshot = json.RawMessage(snapshot)
	run.LogTruncated = logTruncated != 0
	run.CancelRequested = cancelReq != 0
	run.CreatedAt = timeFromMillis(createdAt)
	return &run, nil
}

func scanRunSummary(scanner rowScanner) (*model.TaskRun, error) {
	var (
		run                  model.TaskRun
		taskType             string
		trigger              string
		status               string
		retryOf              sql.NullString
		scheduledAt          int64
		startedAt            sql.NullInt64
		finishedAt           sql.NullInt64
		exitCode             sql.NullInt64
		httpStatus           sql.NullInt64
		misfire              int
		dispatchWhenDisabled int
		logTruncated         int
		alertStatus          string
		cancelReq            int
		createdAt            int64
	)
	err := scanner.Scan(
		&run.ID, &run.TaskID, &run.TaskName, &taskType, &trigger, &status, &run.Attempt,
		&retryOf, &scheduledAt, &startedAt, &finishedAt, &run.DurationMS, &exitCode,
		&httpStatus, &run.Error, &run.Reason, &misfire, &dispatchWhenDisabled,
		&run.LogPath, &run.LogSize, &logTruncated, &alertStatus, &cancelReq, &createdAt,
	)
	if err != nil {
		return nil, err
	}
	run.TaskType = model.TaskType(taskType)
	run.Trigger = model.RunTrigger(trigger)
	run.Status = model.RunStatus(status)
	run.AlertStatus = model.AlertStatus(alertStatus)
	run.RetryOfRunID = nullStringPtr(retryOf)
	run.ScheduledAt = timeFromMillis(scheduledAt)
	run.StartedAt = timePtrFromNull(startedAt)
	run.FinishedAt = timePtrFromNull(finishedAt)
	run.ExitCode = intPtrFromNull(exitCode)
	run.HTTPStatus = intPtrFromNull(httpStatus)
	run.Misfire = misfire != 0
	run.DispatchWhenDisabled = dispatchWhenDisabled != 0
	run.LogTruncated = logTruncated != 0
	run.CancelRequested = cancelReq != 0
	run.CreatedAt = timeFromMillis(createdAt)
	return &run, nil
}

func scanClaimedRun(scanner rowScanner) (*model.TaskRun, sql.NullInt64, int, int, error) {
	var (
		run                  model.TaskRun
		taskType             string
		trigger              string
		status               string
		retryOf              sql.NullString
		scheduledAt          int64
		startedAt            sql.NullInt64
		finishedAt           sql.NullInt64
		exitCode             sql.NullInt64
		httpStatus           sql.NullInt64
		misfire              int
		dispatchWhenDisabled int
		snapshot             string
		logTruncated         int
		cancelReq            int
		createdAt            int64
		deletedAt            sql.NullInt64
		enabled              int
		paused               int
	)
	err := scanner.Scan(
		&run.ID, &run.TaskID, &run.TaskName, &taskType, &trigger, &status, &run.Attempt,
		&retryOf, &scheduledAt, &startedAt, &finishedAt, &run.DurationMS, &exitCode,
		&httpStatus, &run.Error, &run.Reason, &misfire, &dispatchWhenDisabled, &snapshot,
		&run.LogPath, &run.LogSize, &logTruncated, &cancelReq, &createdAt,
		&deletedAt, &enabled, &paused,
	)
	if err != nil {
		return nil, sql.NullInt64{}, 0, 0, err
	}
	run.TaskType = model.TaskType(taskType)
	run.Trigger = model.RunTrigger(trigger)
	run.Status = model.RunStatus(status)
	run.RetryOfRunID = nullStringPtr(retryOf)
	run.ScheduledAt = timeFromMillis(scheduledAt)
	run.StartedAt = timePtrFromNull(startedAt)
	run.FinishedAt = timePtrFromNull(finishedAt)
	run.ExitCode = intPtrFromNull(exitCode)
	run.HTTPStatus = intPtrFromNull(httpStatus)
	run.Misfire = misfire != 0
	run.DispatchWhenDisabled = dispatchWhenDisabled != 0
	run.ConfigSnapshot = json.RawMessage(snapshot)
	run.LogTruncated = logTruncated != 0
	run.CancelRequested = cancelReq != 0
	run.CreatedAt = timeFromMillis(createdAt)
	return &run, deletedAt, enabled, paused, nil
}

func nullIntPtr(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}

func intPtrFromNull(v sql.NullInt64) *int {
	if !v.Valid {
		return nil
	}
	value := int(v.Int64)
	return &value
}

func nullStringPtr(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	return &v.String
}

func timePtr(t time.Time) *time.Time {
	return &t
}
