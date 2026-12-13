package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"tickd/internal/model"
)

// GetUserByRole returns the Web UI credential for a role.
func (s *SQLiteStore) GetUserByRole(ctx context.Context, role string) (*model.User, error) {
	row := s.db.QueryRowContext(ctx, userSelect+` WHERE role = ?`, role)
	user, err := scanUser(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return user, err
}

// GetUserByUsername returns the Web UI credential for a username.
func (s *SQLiteStore) GetUserByUsername(ctx context.Context, username string) (*model.User, error) {
	row := s.db.QueryRowContext(ctx, userSelect+` WHERE username = ?`, username)
	user, err := scanUser(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return user, err
}

// SaveUser inserts or replaces the credential for a role.
func (s *SQLiteStore) SaveUser(ctx context.Context, user *model.User) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO users (
			role, username, password_hash, must_change_password, bootstrap_hash,
			password_updated_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(role) DO UPDATE SET
			username = excluded.username,
			password_hash = excluded.password_hash,
			must_change_password = excluded.must_change_password,
			bootstrap_hash = excluded.bootstrap_hash,
			password_updated_at = excluded.password_updated_at,
			updated_at = excluded.updated_at`,
		user.Role, user.Username, string(user.PasswordHash), boolToInt(user.MustChangePassword),
		user.BootstrapHash, timeToMillis(user.PasswordUpdatedAt), timeToMillis(user.CreatedAt),
		timeToMillis(user.UpdatedAt),
	)
	return mapConstraintError(err)
}

// DeleteUserByRole removes the credential for a role and reports whether a
// row existed.
func (s *SQLiteStore) DeleteUserByRole(ctx context.Context, role string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM users WHERE role = ?`, role)
	if err != nil {
		return false, fmt.Errorf("delete user: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("delete user: %w", err)
	}
	return affected > 0, nil
}

// CountUsers returns the number of configured Web UI credentials.
func (s *SQLiteStore) CountUsers(ctx context.Context) (int, error) {
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&count); err != nil {
		return 0, fmt.Errorf("count users: %w", err)
	}
	return count, nil
}

const userSelect = `SELECT
		role, username, password_hash, must_change_password, bootstrap_hash,
		password_updated_at, created_at, updated_at
		FROM users`

func scanUser(scanner rowScanner) (*model.User, error) {
	var (
		user         model.User
		passwordHash string
		mustChange   int
		updatedAt    int64
		createdAt    int64
		changedAt    int64
	)
	if err := scanner.Scan(
		&user.Role, &user.Username, &passwordHash, &mustChange, &user.BootstrapHash,
		&changedAt, &createdAt, &updatedAt,
	); err != nil {
		return nil, err
	}
	user.PasswordHash = []byte(passwordHash)
	user.MustChangePassword = mustChange != 0
	user.PasswordUpdatedAt = timeFromMillis(changedAt)
	user.CreatedAt = timeFromMillis(createdAt)
	user.UpdatedAt = timeFromMillis(updatedAt)
	return &user, nil
}
