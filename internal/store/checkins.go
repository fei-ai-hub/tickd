package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"tickd/internal/model"
)

// GetCheckinSite returns the task mapping for a check-in plugin.
func (s *SQLiteStore) GetCheckinSite(ctx context.Context, pluginID string) (*model.CheckinSite, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT plugin_id, task_id, created_at, updated_at
		FROM checkin_sites WHERE plugin_id = ?`, pluginID)
	var (
		site      model.CheckinSite
		createdAt int64
		updatedAt int64
	)
	if err := row.Scan(&site.PluginID, &site.TaskID, &createdAt, &updatedAt); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("get checkin site: %w", err)
	}
	site.CreatedAt = timeFromMillis(createdAt)
	site.UpdatedAt = timeFromMillis(updatedAt)
	return &site, nil
}

// SaveCheckinSite inserts or updates the task mapping for a check-in plugin.
func (s *SQLiteStore) SaveCheckinSite(ctx context.Context, site *model.CheckinSite) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO checkin_sites (plugin_id, task_id, created_at, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(plugin_id) DO UPDATE SET
			task_id = excluded.task_id,
			updated_at = excluded.updated_at`,
		site.PluginID, site.TaskID, timeToMillis(site.CreatedAt), timeToMillis(site.UpdatedAt),
	)
	return mapConstraintError(err)
}

// DeleteCheckinSite removes the mapping for a plugin.
func (s *SQLiteStore) DeleteCheckinSite(ctx context.Context, pluginID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM checkin_sites WHERE plugin_id = ?`, pluginID); err != nil {
		return fmt.Errorf("delete checkin site: %w", err)
	}
	return nil
}

// DeleteCheckinSiteIfTask removes a plugin mapping only when it still points
// at the task that was observed. This avoids deleting a mapping that a
// concurrent SaveCheckin has just replaced.
func (s *SQLiteStore) DeleteCheckinSiteIfTask(ctx context.Context, pluginID, taskID string) error {
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM checkin_sites WHERE plugin_id = ? AND task_id = ?`, pluginID, taskID); err != nil {
		return fmt.Errorf("delete checkin site if task: %w", err)
	}
	return nil
}

// DeleteCheckinSiteByTaskID removes a mapping when its generated task is
// deleted through the generic task API.
func (s *SQLiteStore) DeleteCheckinSiteByTaskID(ctx context.Context, taskID string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM checkin_sites WHERE task_id = ?`, taskID); err != nil {
		return fmt.Errorf("delete checkin site by task: %w", err)
	}
	return nil
}
