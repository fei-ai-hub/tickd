// Package auth owns Web UI credential persistence and password policy.
//
// Environment-provided passwords are bootstrap/reset secrets. The password a
// user actually logs in with is stored in SQLite as a bcrypt hash, and a
// bootstrap fingerprint lets a later environment change deliberately reset the
// stored password (for example after the user forgot it) without overwriting
// the user's own password on every restart.
package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"

	"golang.org/x/crypto/bcrypt"

	"tickd/internal/clock"
	"tickd/internal/config"
	"tickd/internal/model"
	"tickd/internal/store"
)

const (
	// RoleAdmin can manage tasks.
	RoleAdmin = "admin"
	// RoleOperator can read and trigger tasks but cannot change definitions.
	RoleOperator = "operator"
)

// ErrInvalidCredentials indicates an unknown username, wrong password or a
// missing account. Callers must not distinguish these cases to clients.
var ErrInvalidCredentials = errors.New("invalid credentials")

// ValidationError is a user-facing password validation failure.
type ValidationError struct {
	Field   string
	Message string
	Code    string
}

func (e *ValidationError) Error() string { return e.Message }

// SyncResult reports which credentials were initialized, reset or disabled
// from the environment at startup.
type SyncResult struct {
	Seeded          []string
	Reset           []string
	UsernameUpdated []string
	Disabled        []string
}

// Manager reads and updates Web UI credentials.
type Manager struct {
	store     *store.SQLiteStore
	clock     clock.Clock
	dummyHash []byte
	cost      int
}

// NewManager creates a credential manager.
func NewManager(st *store.SQLiteStore, clk clock.Clock) *Manager {
	return newManager(st, clk, bcrypt.DefaultCost)
}

func newManager(st *store.SQLiteStore, clk clock.Clock, cost int) *Manager {
	if clk == nil {
		clk = clock.System{}
	}
	// Unknown usernames still run bcrypt so the response time does not reveal
	// whether an account exists.
	dummy, _ := bcrypt.GenerateFromPassword([]byte("tickd-invalid-credential-placeholder"), cost)
	return &Manager{store: st, clock: clk, dummyHash: dummy, cost: cost}
}

// Sync seeds new accounts from the environment and resets an account when its
// environment password changed since the last seed. A reset marks the account
// as requiring a password change. Unchanged environment passwords never
// overwrite a password the user changed in the Web UI.
func (m *Manager) Sync(ctx context.Context, cfg config.Config) (SyncResult, error) {
	var result SyncResult
	seeds := []struct {
		role     string
		username string
		hash     []byte
		password string
	}{
		{RoleAdmin, cfg.AdminUsername, cfg.AdminPasswordHash, cfg.AdminBootstrapPassword},
		{RoleOperator, cfg.OperatorUsername, cfg.OperatorPasswordHash, cfg.OperatorBootstrapPassword},
	}
	for _, seed := range seeds {
		if len(seed.hash) == 0 {
			// An unset environment password disables that role's password
			// login. Remove a previously initialized credential so the old
			// password cannot be used after the operator disabled it.
			removed, err := m.store.DeleteUserByRole(ctx, seed.role)
			if err != nil {
				return result, fmt.Errorf("disable %s credentials: %w", seed.role, err)
			}
			if removed {
				result.Disabled = append(result.Disabled, seed.role)
			}
			continue
		}
		bootstrapHash := string(seed.hash)
		existing, err := m.store.GetUserByRole(ctx, seed.role)
		if errors.Is(err, store.ErrNotFound) {
			now := m.clock.Now().UTC()
			if err := m.store.SaveUser(ctx, &model.User{
				Role:               seed.role,
				Username:           seed.username,
				PasswordHash:       seed.hash,
				MustChangePassword: true,
				BootstrapHash:      bootstrapHash,
				PasswordUpdatedAt:  now,
				CreatedAt:          now,
				UpdatedAt:          now,
			}); err != nil {
				return result, fmt.Errorf("seed %s credentials: %w", seed.role, err)
			}
			result.Seeded = append(result.Seeded, seed.role)
			continue
		}
		if err != nil {
			return result, fmt.Errorf("load %s credentials: %w", seed.role, err)
		}

		now := m.clock.Now().UTC()
		matches, legacy := bootstrapMatches(existing.BootstrapHash, seed.password)
		if matches {
			changed := false
			if legacy {
				// Upgrade a legacy SHA-256 fingerprint to a slow bcrypt hash
				// without resetting the user's password.
				existing.BootstrapHash = bootstrapHash
				changed = true
			}
			if existing.Username != seed.username {
				existing.Username = seed.username
				changed = true
				result.UsernameUpdated = append(result.UsernameUpdated, seed.role)
			}
			if !changed {
				continue
			}
			existing.UpdatedAt = now
			if err := m.store.SaveUser(ctx, existing); err != nil {
				return result, fmt.Errorf("update %s credentials: %w", seed.role, err)
			}
			continue
		}

		// The environment password changed: treat it as an explicit reset.
		// Only the hash is replaced; a later restart with the same environment
		// password leaves a user-chosen password untouched.
		existing.Username = seed.username
		existing.PasswordHash = seed.hash
		existing.MustChangePassword = true
		existing.BootstrapHash = bootstrapHash
		existing.PasswordUpdatedAt = now
		existing.UpdatedAt = now
		if err := m.store.SaveUser(ctx, existing); err != nil {
			return result, fmt.Errorf("reset %s credentials: %w", seed.role, err)
		}
		result.Reset = append(result.Reset, seed.role)
	}
	return result, nil
}

// bootstrapMatches compares the environment password with the stored
// bootstrap verifier. The legacy form was an unsalted SHA-256 fingerprint;
// accept it once so existing installations upgrade without a password reset.
func bootstrapMatches(stored, password string) (matches bool, legacy bool) {
	if stored == "" || password == "" {
		return false, false
	}
	if bcrypt.CompareHashAndPassword([]byte(stored), []byte(password)) == nil {
		return true, false
	}
	if len(stored) == 64 {
		decoded, err := hex.DecodeString(stored)
		if err == nil {
			sum := sha256.Sum256([]byte(password))
			if subtle.ConstantTimeCompare(decoded, sum[:]) == 1 {
				return true, true
			}
		}
	}
	return false, false
}

// HasUsers reports whether password login is configured at all.
func (m *Manager) HasUsers(ctx context.Context) (bool, error) {
	count, err := m.store.CountUsers(ctx)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

// Authenticate verifies a username/password pair and returns the stored user.
func (m *Manager) Authenticate(ctx context.Context, username, password string) (*model.User, error) {
	user, err := m.store.GetUserByUsername(ctx, username)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	hash := m.dummyHash
	if user != nil {
		hash = user.PasswordHash
	}
	if len(hash) == 0 || bcrypt.CompareHashAndPassword(hash, []byte(password)) != nil || user == nil {
		return nil, ErrInvalidCredentials
	}
	return user, nil
}

// ChangePassword verifies the current password and stores a new one. The
// returned user no longer requires a password change.
func (m *Manager) ChangePassword(ctx context.Context, role, currentPassword, newPassword string) (*model.User, error) {
	if currentPassword == "" {
		return nil, &ValidationError{
			Field: "current_password", Message: "current password is required", Code: "invalid_password",
		}
	}
	if len(currentPassword) > config.MaxPasswordLength {
		return nil, ErrInvalidCredentials
	}
	if err := ValidatePassword("new_password", newPassword); err != nil {
		return nil, err
	}
	if subtle.ConstantTimeCompare([]byte(currentPassword), []byte(newPassword)) == 1 {
		return nil, &ValidationError{
			Field: "new_password", Message: "new password must differ from the current password", Code: "invalid_password",
		}
	}

	user, err := m.store.GetUserByRole(ctx, role)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrInvalidCredentials
	}
	if err != nil {
		return nil, err
	}
	if bcrypt.CompareHashAndPassword(user.PasswordHash, []byte(currentPassword)) != nil {
		return nil, ErrInvalidCredentials
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(newPassword), m.cost)
	if err != nil {
		return nil, fmt.Errorf("hash new password: %w", err)
	}
	now := m.clock.Now().UTC()
	user.PasswordHash = hash
	user.MustChangePassword = false
	user.PasswordUpdatedAt = now
	user.UpdatedAt = now
	if err := m.store.SaveUser(ctx, user); err != nil {
		return nil, fmt.Errorf("save new password: %w", err)
	}
	return user, nil
}

// ValidatePassword enforces the shared Web UI password policy.
func ValidatePassword(field, password string) error {
	if password == "" {
		return &ValidationError{Field: field, Message: "password is required", Code: "invalid_password"}
	}
	if len(password) < config.MinPasswordLength {
		return &ValidationError{
			Field:   field,
			Message: fmt.Sprintf("password must be at least %d characters", config.MinPasswordLength),
			Code:    "invalid_password",
		}
	}
	if len(password) > config.MaxPasswordLength {
		return &ValidationError{
			Field:   field,
			Message: fmt.Sprintf("password must not exceed %d bytes", config.MaxPasswordLength),
			Code:    "invalid_password",
		}
	}
	return nil
}
