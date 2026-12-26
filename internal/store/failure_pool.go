package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"

	"tickd/internal/model"
)

// FailurePoolFilter selects failure pool items for a paginated listing.
// GroupID selects all groups when empty, ungrouped tasks when "none", or the
// exact group ID.
type FailurePoolFilter struct {
	States   []string
	TaskID   string
	GroupID  string
	Query    string
	Page     int
	PageSize int
}

// FailurePoolActionInput describes a user or system state transition.
type FailurePoolActionInput struct {
	ID                 string
	Action             model.FailurePoolAction
	ExpectedRunID      string
	CheckExpectedRunID bool
	Source             string
	Actor              string
	ClientIP           string
	UserAgent          string
	RequestID          string
	Now                time.Time
}

// FailurePoolActionResult reports whether an action changed state or was
// rejected due to an idempotent/stale/resolved condition.
type FailurePoolActionResult string

const (
	FailurePoolActionApplied  FailurePoolActionResult = "applied"
	FailurePoolActionAlready  FailurePoolActionResult = "already"
	FailurePoolActionStaleRun FailurePoolActionResult = "stale_run"
	FailurePoolActionResolved FailurePoolActionResult = "resolved"
)

const failurePoolSelect = `SELECT
		fp.id, fp.task_id, fp.task_name, fp.task_type, t.group_id,
		COALESCE(tg.name, ''), fp.latest_run_id, fp.status, fp.error_summary,
		fp.failure_count, fp.first_failed_at, fp.last_failed_at, fp.state,
		fp.state_changed_at, fp.created_at, fp.updated_at
	FROM failure_pool fp
	JOIN tasks t ON t.id = fp.task_id AND t.deleted_at IS NULL
	LEFT JOIN task_groups tg ON tg.id = t.group_id`

type failurePoolScanner interface {
	Scan(dest ...any) error
}

func scanFailurePoolItem(scanner failurePoolScanner) (*model.FailurePoolItem, error) {
	var (
		item                                        model.FailurePoolItem
		groupID, latestRunID                        sql.NullString
		taskType, status, state                     string
		firstFailedAt, lastFailedAt, stateChangedAt int64
		createdAt, updatedAt                        int64
	)
	if err := scanner.Scan(
		&item.ID, &item.TaskID, &item.TaskName, &taskType, &groupID,
		&item.GroupName, &latestRunID, &status, &item.ErrorSummary,
		&item.FailureCount, &firstFailedAt, &lastFailedAt, &state,
		&stateChangedAt, &createdAt, &updatedAt,
	); err != nil {
		return nil, err
	}
	item.TaskType = model.TaskType(taskType)
	item.GroupID = nullStringPtr(groupID)
	item.LatestRunID = nullStringPtr(latestRunID)
	item.Status = model.RunStatus(status)
	item.State = model.FailurePoolState(state)
	item.FirstFailedAt = timeFromMillis(firstFailedAt)
	item.LastFailedAt = timeFromMillis(lastFailedAt)
	item.StateChangedAt = timeFromMillis(stateChangedAt)
	item.CreatedAt = timeFromMillis(createdAt)
	item.UpdatedAt = timeFromMillis(updatedAt)
	return &item, nil
}

func queryFailurePoolItem(ctx context.Context, q rowQueryer, where string, args ...any) (*model.FailurePoolItem, error) {
	row := q.QueryRowContext(ctx, failurePoolSelect+` WHERE `+where, args...)
	item, err := scanFailurePoolItem(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load failure pool item: %w", err)
	}
	return item, nil
}

func (s *SQLiteStore) GetFailurePoolItem(ctx context.Context, id string) (*model.FailurePoolItem, error) {
	return queryFailurePoolItem(ctx, s.db, "fp.id = ?", id)
}

func (s *SQLiteStore) GetFailurePoolItemByTask(ctx context.Context, taskID string) (*model.FailurePoolItem, error) {
	return queryFailurePoolItem(ctx, s.db, "fp.task_id = ?", taskID)
}

func buildFailurePoolWhere(filter FailurePoolFilter) (string, []any) {
	where := []string{"1 = 1"}
	args := make([]any, 0, 12)
	if len(filter.States) > 0 {
		where = append(where, "fp.state IN ("+placeholders(len(filter.States))+")")
		for _, state := range filter.States {
			args = append(args, state)
		}
	}
	if filter.TaskID != "" {
		where = append(where, "fp.task_id = ?")
		args = append(args, filter.TaskID)
	}
	switch filter.GroupID {
	case "":
	case "none":
		where = append(where, "t.group_id IS NULL")
	default:
		where = append(where, "t.group_id = ?")
		args = append(args, filter.GroupID)
	}
	if filter.Query != "" {
		like := "%" + strings.ToLower(filter.Query) + "%"
		where = append(where, "(LOWER(fp.task_name) LIKE ? OR LOWER(fp.error_summary) LIKE ?)")
		args = append(args, like, like)
	}
	return strings.Join(where, " AND "), args
}

func (s *SQLiteStore) ListFailurePool(ctx context.Context, filter FailurePoolFilter) (Page[model.FailurePoolItem], error) {
	filter.Page, filter.PageSize = normalizePage(filter.Page, filter.PageSize)
	clause, args := buildFailurePoolWhere(filter)
	from := ` FROM failure_pool fp
		JOIN tasks t ON t.id = fp.task_id AND t.deleted_at IS NULL
		LEFT JOIN task_groups tg ON tg.id = t.group_id WHERE ` + clause

	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*)`+from, args...).Scan(&total); err != nil {
		return Page[model.FailurePoolItem]{}, fmt.Errorf("count failure pool: %w", err)
	}
	query := failurePoolSelect + ` WHERE ` + clause + ` ORDER BY fp.last_failed_at DESC, fp.id DESC LIMIT ? OFFSET ?`
	rows, err := s.db.QueryContext(ctx, query, append(args, filter.PageSize, (filter.Page-1)*filter.PageSize)...)
	if err != nil {
		return Page[model.FailurePoolItem]{}, fmt.Errorf("list failure pool: %w", err)
	}
	defer rows.Close()
	items := make([]model.FailurePoolItem, 0, filter.PageSize)
	for rows.Next() {
		item, err := scanFailurePoolItem(rows)
		if err != nil {
			return Page[model.FailurePoolItem]{}, fmt.Errorf("scan failure pool: %w", err)
		}
		items = append(items, *item)
	}
	if err := rows.Err(); err != nil {
		return Page[model.FailurePoolItem]{}, fmt.Errorf("list failure pool: %w", err)
	}
	return Page[model.FailurePoolItem]{
		Items: items, Total: total, Page: filter.Page, PageSize: filter.PageSize,
	}, nil
}

func (s *SQLiteStore) ListOpenFailurePool(ctx context.Context) ([]model.FailurePoolItem, error) {
	rows, err := s.db.QueryContext(ctx, failurePoolSelect+`
		WHERE fp.state = ? ORDER BY fp.last_failed_at DESC, fp.id DESC`,
		string(model.FailurePoolOpen))
	if err != nil {
		return nil, fmt.Errorf("list open failure pool: %w", err)
	}
	defer rows.Close()
	items := make([]model.FailurePoolItem, 0)
	for rows.Next() {
		item, err := scanFailurePoolItem(rows)
		if err != nil {
			return nil, fmt.Errorf("scan open failure pool: %w", err)
		}
		items = append(items, *item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list open failure pool: %w", err)
	}
	return items, nil
}

func (s *SQLiteStore) CountOpenFailurePool(ctx context.Context) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM failure_pool fp
		JOIN tasks t ON t.id = fp.task_id AND t.deleted_at IS NULL
		WHERE fp.state = ?`, string(model.FailurePoolOpen)).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("count open failure pool: %w", err)
	}
	return count, nil
}

func (s *SQLiteStore) ApplyFailurePoolAction(ctx context.Context, input FailurePoolActionInput) (*model.FailurePoolItem, FailurePoolActionResult, error) {
	now := input.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	now = now.UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, "", fmt.Errorf("begin failure pool action: %w", err)
	}
	defer tx.Rollback()

	item, err := queryFailurePoolItem(ctx, tx, "fp.id = ?", input.ID)
	if err != nil {
		return nil, "", err
	}
	effectiveRunID := ""
	if item.LatestRunID != nil {
		effectiveRunID = *item.LatestRunID
	}
	if (input.CheckExpectedRunID || input.ExpectedRunID != "") && effectiveRunID != input.ExpectedRunID {
		return item, FailurePoolActionStaleRun, nil
	}
	if item.State == model.FailurePoolResolved {
		return item, FailurePoolActionResolved, nil
	}

	var target model.FailurePoolState
	switch input.Action {
	case model.FailurePoolActionIgnored:
		target = model.FailurePoolIgnored
	case model.FailurePoolActionHandled:
		target = model.FailurePoolHandled
	case model.FailurePoolActionRestored:
		target = model.FailurePoolOpen
	default:
		return nil, "", fmt.Errorf("unsupported failure pool action %q", input.Action)
	}
	if item.State == target {
		return item, FailurePoolActionAlready, nil
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE failure_pool SET state = ?, state_changed_at = ?, updated_at = ?
		WHERE id = ?`, string(target), timeToMillis(now), timeToMillis(now), item.ID); err != nil {
		return nil, "", fmt.Errorf("update failure pool state: %w", err)
	}
	if err := insertFailurePoolActionTx(ctx, tx, item.ID, item.TaskID, effectiveRunID,
		input.Action, input.Source, input.Actor, input.ClientIP, input.UserAgent, input.RequestID, now); err != nil {
		return nil, "", err
	}
	updated, err := queryFailurePoolItem(ctx, tx, "fp.id = ?", item.ID)
	if err != nil {
		return nil, "", err
	}
	if err := tx.Commit(); err != nil {
		return nil, "", fmt.Errorf("commit failure pool action: %w", err)
	}
	return updated, FailurePoolActionApplied, nil
}

func insertFailurePoolActionTx(ctx context.Context, tx *sql.Tx, poolID, taskID, runID string,
	action model.FailurePoolAction, source, actor, clientIP, userAgent, requestID string, now time.Time) error {
	if source == "" {
		source = "system"
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO failure_pool_actions (
			id, pool_id, task_id, run_id, action, source, actor,
			client_ip, user_agent, request_id, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		newStoreID(), poolID, taskID, runID, string(action), source, actor,
		clientIP, userAgent, requestID, timeToMillis(now)); err != nil {
		return fmt.Errorf("insert failure pool action: %w", err)
	}
	return nil
}

func newStoreID() string {
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.NewString()
	}
	return id.String()
}

func applyFailurePoolFinishTx(ctx context.Context, tx *sql.Tx, finished *finishedRun) error {
	if finished == nil {
		return nil
	}
	switch finished.Status {
	case model.RunSucceeded, model.RunFailed, model.RunTimedOut:
	default:
		return nil
	}
	var deletedAt sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT deleted_at FROM tasks WHERE id = ?`, finished.TaskID).Scan(&deletedAt)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && deletedAt.Valid) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load task for failure pool: %w", err)
	}
	now := finished.FinishedAt.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}

	var (
		poolID        string
		existingState model.FailurePoolState
	)
	err = tx.QueryRowContext(ctx, `SELECT id, state FROM failure_pool WHERE task_id = ?`, finished.TaskID).
		Scan(&poolID, &existingState)
	exists := true
	if errors.Is(err, sql.ErrNoRows) {
		exists = false
	} else if err != nil {
		return fmt.Errorf("load failure pool for finish: %w", err)
	}

	if finished.Status == model.RunSucceeded {
		if !exists || existingState == model.FailurePoolResolved {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE failure_pool SET state = ?, state_changed_at = ?, updated_at = ?
			WHERE id = ?`, string(model.FailurePoolResolved), timeToMillis(now), timeToMillis(now), poolID); err != nil {
			return fmt.Errorf("resolve failure pool item: %w", err)
		}
		return insertFailurePoolActionTx(ctx, tx, poolID, finished.TaskID, finished.ID,
			model.FailurePoolActionAutoResolved, "system", "system", "", "", "", now)
	}

	errorSummary := normalizeFailureErrorSummary(finished.Error, finished.Reason)
	if !exists {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO failure_pool (
				id, task_id, latest_run_id, task_name, task_type, status,
				error_summary, failure_count, first_failed_at, last_failed_at,
				state, state_changed_at, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?)`,
			newStoreID(), finished.TaskID, finished.ID, finished.TaskName, string(finished.TaskType),
			string(finished.Status), errorSummary, timeToMillis(now), timeToMillis(now),
			string(model.FailurePoolOpen), timeToMillis(now), timeToMillis(now), timeToMillis(now))
		if err != nil {
			return fmt.Errorf("insert failure pool item: %w", err)
		}
		return nil
	}

	switch existingState {
	case model.FailurePoolOpen, model.FailurePoolIgnored:
		if _, err := tx.ExecContext(ctx, `
			UPDATE failure_pool SET
				latest_run_id = ?, task_name = ?, task_type = ?, status = ?,
				error_summary = ?, failure_count = failure_count + 1,
				last_failed_at = ?, updated_at = ?
			WHERE id = ?`,
			finished.ID, finished.TaskName, string(finished.TaskType), string(finished.Status),
			errorSummary, timeToMillis(now), timeToMillis(now), poolID); err != nil {
			return fmt.Errorf("update failure pool item: %w", err)
		}
		return nil
	case model.FailurePoolHandled, model.FailurePoolResolved:
		if _, err := tx.ExecContext(ctx, `
			UPDATE failure_pool SET
				latest_run_id = ?, task_name = ?, task_type = ?, status = ?,
				error_summary = ?, failure_count = 1,
				first_failed_at = ?, last_failed_at = ?, state = ?,
				state_changed_at = ?, updated_at = ?
			WHERE id = ?`,
			finished.ID, finished.TaskName, string(finished.TaskType), string(finished.Status),
			errorSummary, timeToMillis(now), timeToMillis(now), string(model.FailurePoolOpen),
			timeToMillis(now), timeToMillis(now), poolID); err != nil {
			return fmt.Errorf("reopen failure pool item: %w", err)
		}
		return insertFailurePoolActionTx(ctx, tx, poolID, finished.TaskID, finished.ID,
			model.FailurePoolActionReopened, "system", "system", "", "", "", now)
	default:
		return fmt.Errorf("unsupported failure pool state %q", existingState)
	}
}

func normalizeFailureErrorSummary(errorText, reason string) string {
	text := errorText
	if strings.TrimSpace(text) == "" {
		text = reason
	}
	var builder strings.Builder
	lastSpace := false
	for _, r := range text {
		if r < 0x20 || r == 0x7f {
			r = ' '
		}
		if unicode.IsSpace(r) {
			if !lastSpace {
				builder.WriteByte(' ')
				lastSpace = true
			}
			continue
		}
		builder.WriteRune(r)
		lastSpace = false
	}
	summary := strings.TrimSpace(builder.String())
	runes := []rune(summary)
	if len(runes) > 512 {
		summary = string(runes[:512])
	}
	return summary
}

// GetFailureDigestRun returns the digest record for a local date.
func (s *SQLiteStore) GetFailureDigestRun(ctx context.Context, date string) (*model.FailureDigestRun, error) {
	var (
		run       model.FailureDigestRun
		status    string
		createdAt int64
		updatedAt int64
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT digest_date, status, task_count, error, created_at, updated_at
		FROM failure_digest_runs WHERE digest_date = ?`, date).
		Scan(&run.DigestDate, &status, &run.TaskCount, &run.Error, &createdAt, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get failure digest run: %w", err)
	}
	run.Status = model.FailureDigestStatus(status)
	run.CreatedAt = timeFromMillis(createdAt)
	run.UpdatedAt = timeFromMillis(updatedAt)
	return &run, nil
}

// SaveFailureDigestRun inserts or updates the digest record for a date.
func (s *SQLiteStore) SaveFailureDigestRun(ctx context.Context, run *model.FailureDigestRun) error {
	if run == nil {
		return errors.New("failure digest run is required")
	}
	createdAt := run.CreatedAt
	if createdAt.IsZero() {
		createdAt = run.UpdatedAt
	}
	updatedAt := run.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = createdAt
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO failure_digest_runs (
			digest_date, status, task_count, error, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(digest_date) DO UPDATE SET
			status = excluded.status,
			task_count = excluded.task_count,
			error = excluded.error,
			updated_at = excluded.updated_at`,
		run.DigestDate, string(run.Status), run.TaskCount, truncateAlertError(run.Error),
		timeToMillis(createdAt), timeToMillis(updatedAt)); err != nil {
		return fmt.Errorf("save failure digest run: %w", err)
	}
	return nil
}
