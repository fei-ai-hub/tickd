package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"tickd/internal/model"
)

// CreateTaskGroup inserts a new task group.
func (s *SQLiteStore) CreateTaskGroup(ctx context.Context, group *model.TaskGroup) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO task_groups (id, name, description, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?)`,
		group.ID, group.Name, group.Description,
		timeToMillis(group.CreatedAt), timeToMillis(group.UpdatedAt),
	)
	return mapConstraintError(err)
}

// GetTaskGroup returns one task group with its active task count.
func (s *SQLiteStore) GetTaskGroup(ctx context.Context, id string) (*model.TaskGroup, error) {
	row := s.db.QueryRowContext(ctx, taskGroupSelect+` WHERE tg.id = ?`, id)
	group, err := scanTaskGroup(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get task group: %w", err)
	}
	return group, nil
}

// ListTaskGroups returns all task groups ordered by creation time and ID.
func (s *SQLiteStore) ListTaskGroups(ctx context.Context) ([]model.TaskGroup, error) {
	rows, err := s.db.QueryContext(ctx, taskGroupSelect+` ORDER BY tg.created_at ASC, tg.id ASC`)
	if err != nil {
		return nil, fmt.Errorf("list task groups: %w", err)
	}
	defer rows.Close()

	groups := make([]model.TaskGroup, 0)
	for rows.Next() {
		group, err := scanTaskGroup(rows)
		if err != nil {
			return nil, fmt.Errorf("scan task group: %w", err)
		}
		groups = append(groups, *group)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list task groups: %w", err)
	}
	return groups, nil
}

// UpdateTaskGroup updates a task group's name, description and updated time.
func (s *SQLiteStore) UpdateTaskGroup(ctx context.Context, group *model.TaskGroup) error {
	res, err := s.db.ExecContext(ctx, `
		UPDATE task_groups
		SET name = ?, description = ?, updated_at = ?
		WHERE id = ?`,
		group.Name, group.Description, timeToMillis(group.UpdatedAt), group.ID,
	)
	if err != nil {
		return mapConstraintError(err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("update task group: %w", err)
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteTaskGroup unassigns all tasks in the group and deletes the group. It
// returns the number of active tasks that were unassigned.
func (s *SQLiteStore) DeleteTaskGroup(ctx context.Context, id string) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin delete task group: %w", err)
	}
	defer tx.Rollback()

	var activeCount int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM tasks WHERE group_id = ? AND deleted_at IS NULL`, id).Scan(&activeCount); err != nil {
		return 0, fmt.Errorf("count task group tasks: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE tasks SET group_id = NULL WHERE group_id = ?`, id); err != nil {
		return 0, fmt.Errorf("unassign task group tasks: %w", err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM task_groups WHERE id = ?`, id)
	if err != nil {
		return 0, fmt.Errorf("delete task group: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("delete task group: %w", err)
	}
	if affected == 0 {
		return 0, ErrNotFound
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit delete task group: %w", err)
	}
	return activeCount, nil
}

const taskGroupSelect = `SELECT
		tg.id, tg.name, tg.description,
		(SELECT COUNT(*) FROM tasks t WHERE t.group_id = tg.id AND t.deleted_at IS NULL) AS task_count,
		tg.created_at, tg.updated_at
		FROM task_groups tg`

func scanTaskGroup(scanner rowScanner) (*model.TaskGroup, error) {
	var (
		group     model.TaskGroup
		createdAt int64
		updatedAt int64
	)
	if err := scanner.Scan(
		&group.ID, &group.Name, &group.Description, &group.TaskCount,
		&createdAt, &updatedAt,
	); err != nil {
		return nil, err
	}
	group.CreatedAt = timeFromMillis(createdAt)
	group.UpdatedAt = timeFromMillis(updatedAt)
	return &group, nil
}
