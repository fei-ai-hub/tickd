package store

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"tickd/internal/model"
	"tickd/internal/secure"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// SQLiteStore persists tasks, runs and schedule state in SQLite.
type SQLiteStore struct {
	db     *sql.DB
	cipher *secure.Cipher
}

// Open opens, configures and migrates a SQLite database.
func Open(ctx context.Context, path string, secretKey []byte) (*SQLiteStore, error) {
	secretCipher, err := secure.NewCipher(secretKey)
	if err != nil {
		return nil, fmt.Errorf("initialize data encryption: %w", err)
	}
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("database path is required")
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve database path: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(absPath), 0o750); err != nil {
		return nil, fmt.Errorf("create database directory: %w", err)
	}

	u := url.URL{Scheme: "file", Path: absPath}
	q := u.Query()
	q.Add("_txlock", "immediate")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "secure_delete(1)")
	u.RawQuery = q.Encode()

	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(4)
	db.SetConnMaxLifetime(time.Hour)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	if err := chmodDatabaseFiles(absPath); err != nil {
		db.Close()
		return nil, err
	}

	s := &SQLiteStore{db: db, cipher: secretCipher}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate database: %w", err)
	}
	if _, err := s.GetAlertSettings(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("validate alert settings: %w", err)
	}
	if err := chmodDatabaseFiles(absPath); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func chmodDatabaseFiles(path string) error {
	for _, suffix := range []string{"", "-wal", "-shm"} {
		err := os.Chmod(path+suffix, 0o600)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("restrict permissions on %s: %w", path+suffix, err)
		}
	}
	return nil
}

func (s *SQLiteStore) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version    INTEGER PRIMARY KEY,
			applied_at INTEGER NOT NULL
		)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	entries, err := fs.ReadDir(migrationFS, "migrations")
	if err != nil {
		return fmt.Errorf("read migrations: %w", err)
	}
	type migrationFile struct {
		name    string
		version int
	}
	seen := make(map[int]string, len(entries))
	migrations := make([]migrationFile, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		version, err := migrationVersion(entry.Name())
		if err != nil {
			return err
		}
		if previous, exists := seen[version]; exists {
			return fmt.Errorf("duplicate migration version %d: %s and %s", version, previous, entry.Name())
		}
		seen[version] = entry.Name()
		migrations = append(migrations, migrationFile{name: entry.Name(), version: version})
	}
	sort.Slice(migrations, func(i, j int) bool { return migrations[i].version < migrations[j].version })

	for _, migration := range migrations {
		script, err := migrationFS.ReadFile("migrations/" + migration.name)
		if err != nil {
			return fmt.Errorf("read migration %s: %w", migration.name, err)
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin migration %s: %w", migration.name, err)
		}
		var applied int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM schema_migrations WHERE version = ?`, migration.version).Scan(&applied); err != nil {
			tx.Rollback()
			return fmt.Errorf("check migration %s: %w", migration.name, err)
		}
		if applied > 0 {
			tx.Rollback()
			continue
		}
		if _, err := tx.ExecContext(ctx, string(script)); err != nil {
			tx.Rollback()
			return fmt.Errorf("apply migration %s: %w", migration.name, err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`,
			migration.version, time.Now().UTC().UnixMilli()); err != nil {
			tx.Rollback()
			return fmt.Errorf("record migration %s: %w", migration.name, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %s: %w", migration.name, err)
		}
	}
	return nil
}

func migrationVersion(name string) (int, error) {
	prefix, _, ok := strings.Cut(name, "_")
	if !ok {
		return 0, fmt.Errorf("migration %q must start with a numeric version", name)
	}
	version, err := strconv.Atoi(prefix)
	if err != nil {
		return 0, fmt.Errorf("invalid migration version %q: %w", name, err)
	}
	return version, nil
}

// Close closes the underlying database.
func (s *SQLiteStore) Close() error { return s.db.Close() }

// Ping verifies that the database is reachable.
func (s *SQLiteStore) Ping(ctx context.Context) error {
	var one int
	return s.db.QueryRowContext(ctx, `SELECT 1`).Scan(&one)
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func insertTaskTx(ctx context.Context, ex execer, task *model.Task) error {
	if task.Revision < 1 {
		task.Revision = 1
	}
	_, err := ex.ExecContext(ctx, `
		INSERT INTO tasks (
			id, name, description, type, config_json, schedule_kind, cron_expr,
			interval_seconds, run_at, timezone, enabled, alert_enabled, alert_on_success, next_run_at,
			misfire_policy, concurrency_policy, timeout_seconds, max_attempts,
			retry_backoff_seconds, jitter_seconds, idempotent, revision, paused,
			group_id, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		task.ID, task.Name, task.Description, string(task.Type), string(task.Config),
		string(task.ScheduleKind), nullString(task.CronExpr), nullInt(task.IntervalSeconds),
		nullTimeMillis(task.RunAt), task.Timezone, boolToInt(task.Enabled), boolToInt(task.AlertEnabled),
		boolToInt(task.AlertOnSuccess), nullTimeMillis(task.NextRunAt),
		string(task.MisfirePolicy), string(task.ConcurrencyPolicy), task.TimeoutSeconds, task.MaxAttempts,
		task.RetryBackoffSeconds, task.JitterSeconds, boolToInt(task.Idempotent),
		task.Revision, boolToInt(task.Paused), nullStringPointer(task.GroupID),
		timeToMillis(task.CreatedAt), timeToMillis(task.UpdatedAt),
	)
	return mapConstraintError(err)
}

func (s *SQLiteStore) CreateTask(ctx context.Context, task *model.Task) error {
	return insertTaskTx(ctx, s.db, task)
}

// CreateTaskWithCheckinSite inserts a task and its check-in mapping atomically.
func (s *SQLiteStore) CreateTaskWithCheckinSite(ctx context.Context, task *model.Task, site *model.CheckinSite) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin create checkin task: %w", err)
	}
	defer tx.Rollback()
	if err := insertTaskTx(ctx, tx, task); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO checkin_sites (plugin_id, task_id, created_at, updated_at)
		VALUES (?, ?, ?, ?)`,
		site.PluginID, site.TaskID, timeToMillis(site.CreatedAt), timeToMillis(site.UpdatedAt),
	); err != nil {
		return mapConstraintError(err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit create checkin task: %w", err)
	}
	return nil
}

func (s *SQLiteStore) GetTask(ctx context.Context, id string) (*model.Task, error) {
	row := s.db.QueryRowContext(ctx, taskSelect+` WHERE id = ? AND deleted_at IS NULL`, id)
	task, err := scanTask(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return task, err
}

func (s *SQLiteStore) ListTasks(ctx context.Context, filter TaskFilter) (Page[model.Task], error) {
	filter.Page, filter.PageSize = normalizePage(filter.Page, filter.PageSize)
	where := []string{"deleted_at IS NULL"}
	args := make([]any, 0, 4)
	if filter.Enabled != nil {
		where = append(where, "enabled = ?")
		args = append(args, boolToInt(*filter.Enabled))
	}
	if filter.Type != "" {
		where = append(where, "type = ?")
		args = append(args, filter.Type)
	}
	if filter.Query != "" {
		where = append(where, `name LIKE ? ESCAPE '\'`)
		args = append(args, "%"+escapeLike(filter.Query)+"%")
	}
	if filter.GroupID != "" {
		if filter.GroupID == "none" {
			where = append(where, "group_id IS NULL")
		} else {
			where = append(where, "group_id = ?")
			args = append(args, filter.GroupID)
		}
	}
	clause := strings.Join(where, " AND ")

	var total int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE `+clause, args...).Scan(&total); err != nil {
		return Page[model.Task]{}, fmt.Errorf("count tasks: %w", err)
	}

	query := taskSummarySelect + ` WHERE ` + clause + ` ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?`
	rows, err := s.db.QueryContext(ctx, query, append(args, filter.PageSize, (filter.Page-1)*filter.PageSize)...)
	if err != nil {
		return Page[model.Task]{}, fmt.Errorf("list tasks: %w", err)
	}
	defer rows.Close()

	items := make([]model.Task, 0, filter.PageSize)
	for rows.Next() {
		task, err := scanTaskSummary(rows)
		if err != nil {
			return Page[model.Task]{}, fmt.Errorf("scan task: %w", err)
		}
		items = append(items, *task)
	}
	if err := rows.Err(); err != nil {
		return Page[model.Task]{}, fmt.Errorf("list tasks: %w", err)
	}
	return Page[model.Task]{Items: items, Total: total, Page: filter.Page, PageSize: filter.PageSize}, nil
}

// ListAllTasks returns all active task summaries, optionally filtered to one
// task group or "none" for ungrouped tasks.
func (s *SQLiteStore) ListAllTasks(ctx context.Context, groupID string) ([]model.Task, error) {
	query := taskSummarySelect + ` WHERE deleted_at IS NULL`
	args := make([]any, 0, 1)
	switch groupID {
	case "":
	case "none":
		query += ` AND group_id IS NULL`
	default:
		query += ` AND group_id = ?`
		args = append(args, groupID)
	}
	query += ` ORDER BY created_at DESC, id DESC`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list all tasks: %w", err)
	}
	defer rows.Close()
	items := make([]model.Task, 0)
	for rows.Next() {
		task, err := scanTaskSummary(rows)
		if err != nil {
			return nil, fmt.Errorf("scan task: %w", err)
		}
		items = append(items, *task)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list all tasks: %w", err)
	}
	return items, nil
}

// UpdateTask updates a task only if its revision and next_run_at still match.
// If skipQueuedReason is non-empty, queued runs are skipped in the same
// transaction so pausing/disabling cannot race a dispatcher claim.
func (s *SQLiteStore) UpdateTask(ctx context.Context, task *model.Task, expectedRevision int64, expectedNext *time.Time, skipQueuedReason string, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin update task: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `
		UPDATE tasks SET
			name = ?, description = ?, type = ?, config_json = ?, schedule_kind = ?,
			cron_expr = ?, interval_seconds = ?, run_at = ?, timezone = ?,
			enabled = ?, alert_enabled = ?, alert_on_success = ?, next_run_at = ?, misfire_policy = ?, concurrency_policy = ?,
			timeout_seconds = ?, max_attempts = ?, retry_backoff_seconds = ?,
			jitter_seconds = ?, idempotent = ?, paused = ?, group_id = ?,
			revision = revision + 1, updated_at = ?
		WHERE id = ? AND deleted_at IS NULL AND revision = ? AND next_run_at IS ?`,
		task.Name, task.Description, string(task.Type), string(task.Config), string(task.ScheduleKind),
		nullString(task.CronExpr), nullInt(task.IntervalSeconds), nullTimeMillis(task.RunAt), task.Timezone,
		boolToInt(task.Enabled), boolToInt(task.AlertEnabled), boolToInt(task.AlertOnSuccess),
		nullTimeMillis(task.NextRunAt),
		string(task.MisfirePolicy),
		string(task.ConcurrencyPolicy), task.TimeoutSeconds, task.MaxAttempts,
		task.RetryBackoffSeconds, task.JitterSeconds, boolToInt(task.Idempotent),
		boolToInt(task.Paused), nullStringPointer(task.GroupID), timeToMillis(task.UpdatedAt),
		task.ID, expectedRevision, nullTimeMillis(expectedNext),
	)
	if err != nil {
		tx.Rollback()
		return mapConstraintError(err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		tx.Rollback()
		return fmt.Errorf("update task: %w", err)
	}
	if affected == 0 {
		tx.Rollback()
		return ErrConflict
	}
	if skipQueuedReason != "" {
		if _, err := tx.ExecContext(ctx, `
			UPDATE task_runs
			SET status = 'skipped', reason = ?, finished_at = ?, duration_ms = 0
			WHERE task_id = ? AND status = 'queued'`,
			skipQueuedReason, timeToMillis(now), task.ID); err != nil {
			tx.Rollback()
			return fmt.Errorf("skip queued runs: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit update task: %w", err)
	}
	task.Revision = expectedRevision + 1
	return nil
}

// SoftDeleteTask marks a task deleted and removes all of its runs. Tasks with
// a running run are rejected with ErrConflict. It returns the log paths of the
// deleted runs so the caller can remove their log files after commit.
func (s *SQLiteStore) SoftDeleteTask(ctx context.Context, id string, now time.Time) ([]string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin delete task: %w", err)
	}
	defer tx.Rollback()

	var deletedAt sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT deleted_at FROM tasks WHERE id = ?`, id).Scan(&deletedAt)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && deletedAt.Valid) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load task for delete: %w", err)
	}
	var running int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM task_runs WHERE task_id = ? AND status = 'running'`, id).Scan(&running); err != nil {
		return nil, fmt.Errorf("count running runs: %w", err)
	}
	if running > 0 {
		return nil, ErrConflict
	}

	res, err := tx.ExecContext(ctx,
		`UPDATE tasks SET deleted_at = ?, updated_at = ?, enabled = 0, revision = revision + 1
		 WHERE id = ? AND deleted_at IS NULL`,
		timeToMillis(now), timeToMillis(now), id)
	if err != nil {
		return nil, fmt.Errorf("delete task: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("delete task: %w", err)
	}
	if affected == 0 {
		return nil, ErrNotFound
	}

	rows, err := tx.QueryContext(ctx, `
		SELECT log_path FROM task_runs
		WHERE task_id = ? AND log_path <> ''
		ORDER BY created_at ASC, id ASC`, id)
	if err != nil {
		return nil, fmt.Errorf("list run log paths: %w", err)
	}
	var paths []string
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan run log path: %w", err)
		}
		paths = append(paths, path)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close run log paths: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate run log paths: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM failure_pool WHERE task_id = ?`, id); err != nil {
		return nil, fmt.Errorf("delete failure pool item: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM task_runs WHERE task_id = ?`, id); err != nil {
		return nil, fmt.Errorf("delete task runs: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM checkin_sites WHERE task_id = ?`, id); err != nil {
		return nil, fmt.Errorf("delete checkin mapping: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit delete task: %w", err)
	}
	return paths, nil
}

func (s *SQLiteStore) ListDueTasks(ctx context.Context, now time.Time, limit int) ([]model.Task, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, taskSelect+`
		WHERE enabled = 1 AND deleted_at IS NULL
		  AND next_run_at IS NOT NULL AND next_run_at <= ?
		ORDER BY next_run_at ASC, id ASC LIMIT ?`, timeToMillis(now), limit)
	if err != nil {
		return nil, fmt.Errorf("list due tasks: %w", err)
	}
	defer rows.Close()
	tasks := make([]model.Task, 0)
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return nil, fmt.Errorf("scan due task: %w", err)
		}
		tasks = append(tasks, *task)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list due tasks: %w", err)
	}
	return tasks, nil
}

// AdvanceTaskSchedule advances next_run_at with a compare-and-swap.
func (s *SQLiteStore) AdvanceTaskSchedule(ctx context.Context, taskID string, expectedNext time.Time, expectedRevision int64, next *time.Time, enabled bool) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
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
	return affected == 1, nil
}

const taskSelect = `SELECT
		id, name, description, type, config_json, schedule_kind, cron_expr,
		interval_seconds, run_at, timezone, enabled, alert_enabled, alert_on_success, next_run_at,
		misfire_policy, concurrency_policy, timeout_seconds, max_attempts,
		retry_backoff_seconds, jitter_seconds, idempotent, revision, paused,
		group_id,
		(SELECT name FROM task_groups WHERE task_groups.id = tasks.group_id) AS group_name,
		created_at, updated_at, deleted_at
		FROM tasks`

const taskSummarySelect = `SELECT
		id, name, description, type, schedule_kind, cron_expr,
		interval_seconds, run_at, timezone, enabled, alert_enabled, alert_on_success, next_run_at,
		misfire_policy, concurrency_policy, timeout_seconds, max_attempts,
		retry_backoff_seconds, jitter_seconds, idempotent, revision, paused,
		group_id,
		(SELECT name FROM task_groups WHERE task_groups.id = tasks.group_id) AS group_name,
		created_at, updated_at, deleted_at
		FROM tasks`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanTask(scanner rowScanner) (*model.Task, error) {
	var (
		task           model.Task
		taskType       string
		config         string
		scheduleKind   string
		cronExpr       sql.NullString
		interval       sql.NullInt64
		runAt          sql.NullInt64
		enabled        int
		alertEnabled   int
		alertOnSuccess int
		nextRunAt      sql.NullInt64
		misfire        string
		concurrency    string
		idempotent     int
		revision       int64
		paused         int
		groupID        sql.NullString
		groupName      sql.NullString
		createdAt      int64
		updatedAt      int64
		deletedAt      sql.NullInt64
	)
	err := scanner.Scan(
		&task.ID, &task.Name, &task.Description, &taskType, &config, &scheduleKind, &cronExpr,
		&interval, &runAt, &task.Timezone, &enabled, &alertEnabled, &alertOnSuccess, &nextRunAt,
		&misfire, &concurrency, &task.TimeoutSeconds, &task.MaxAttempts,
		&task.RetryBackoffSeconds, &task.JitterSeconds, &idempotent, &revision, &paused,
		&groupID, &groupName, &createdAt, &updatedAt, &deletedAt,
	)
	if err != nil {
		return nil, err
	}
	task.Type = model.TaskType(taskType)
	task.Config = json.RawMessage(config)
	task.ScheduleKind = model.ScheduleKind(scheduleKind)
	task.CronExpr = cronExpr.String
	task.IntervalSeconds = int(interval.Int64)
	task.RunAt = timePtrFromNull(runAt)
	task.Enabled = enabled != 0
	task.AlertEnabled = alertEnabled != 0
	task.AlertOnSuccess = alertOnSuccess != 0
	task.NextRunAt = timePtrFromNull(nextRunAt)
	task.MisfirePolicy = model.MisfirePolicy(misfire)
	task.ConcurrencyPolicy = model.ConcurrencyPolicy(concurrency)
	task.Idempotent = idempotent != 0
	task.Revision = revision
	task.Paused = paused != 0
	if groupID.Valid {
		id := groupID.String
		task.GroupID = &id
	}
	task.GroupName = groupName.String
	task.CreatedAt = timeFromMillis(createdAt)
	task.UpdatedAt = timeFromMillis(updatedAt)
	task.DeletedAt = timePtrFromNull(deletedAt)
	return &task, nil
}

func scanTaskSummary(scanner rowScanner) (*model.Task, error) {
	var (
		task           model.Task
		taskType       string
		scheduleKind   string
		cronExpr       sql.NullString
		interval       sql.NullInt64
		runAt          sql.NullInt64
		enabled        int
		alertEnabled   int
		alertOnSuccess int
		nextRunAt      sql.NullInt64
		misfire        string
		concurrency    string
		idempotent     int
		revision       int64
		paused         int
		groupID        sql.NullString
		groupName      sql.NullString
		createdAt      int64
		updatedAt      int64
		deletedAt      sql.NullInt64
	)
	err := scanner.Scan(
		&task.ID, &task.Name, &task.Description, &taskType, &scheduleKind, &cronExpr,
		&interval, &runAt, &task.Timezone, &enabled, &alertEnabled, &alertOnSuccess, &nextRunAt,
		&misfire, &concurrency, &task.TimeoutSeconds, &task.MaxAttempts,
		&task.RetryBackoffSeconds, &task.JitterSeconds, &idempotent, &revision, &paused,
		&groupID, &groupName, &createdAt, &updatedAt, &deletedAt,
	)
	if err != nil {
		return nil, err
	}
	task.Type = model.TaskType(taskType)
	task.ScheduleKind = model.ScheduleKind(scheduleKind)
	task.CronExpr = cronExpr.String
	task.IntervalSeconds = int(interval.Int64)
	task.RunAt = timePtrFromNull(runAt)
	task.Enabled = enabled != 0
	task.AlertEnabled = alertEnabled != 0
	task.AlertOnSuccess = alertOnSuccess != 0
	task.NextRunAt = timePtrFromNull(nextRunAt)
	task.MisfirePolicy = model.MisfirePolicy(misfire)
	task.ConcurrencyPolicy = model.ConcurrencyPolicy(concurrency)
	task.Idempotent = idempotent != 0
	task.Revision = revision
	task.Paused = paused != 0
	if groupID.Valid {
		id := groupID.String
		task.GroupID = &id
	}
	task.GroupName = groupName.String
	task.CreatedAt = timeFromMillis(createdAt)
	task.UpdatedAt = timeFromMillis(updatedAt)
	task.DeletedAt = timePtrFromNull(deletedAt)
	return &task, nil
}

func normalizePage(page, pageSize int) (int, int) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 20
	}
	if pageSize > 100 {
		pageSize = 100
	}
	return page, pageSize
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// escapeLike escapes user input for a LIKE pattern that uses ESCAPE '\'.
func escapeLike(value string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(value)
}

func nullString(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func nullStringPointer(v *string) any {
	if v == nil || strings.TrimSpace(*v) == "" {
		return nil
	}
	return *v
}

func nullInt(v int) any {
	if v == 0 {
		return nil
	}
	return v
}

func timeToMillis(t time.Time) int64 { return t.UTC().UnixMilli() }

func timeFromMillis(ms int64) time.Time { return time.UnixMilli(ms).UTC() }

func nullTimeMillis(t *time.Time) any {
	if t == nil {
		return nil
	}
	return timeToMillis(*t)
}

func timePtrFromNull(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := timeFromMillis(v.Int64)
	return &t
}

func mapConstraintError(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if strings.Contains(msg, "UNIQUE constraint failed") || strings.Contains(msg, "constraint failed") {
		return fmt.Errorf("%w: %v", ErrConflict, err)
	}
	return err
}
