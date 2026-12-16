package auth

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"tickd/internal/clock"
	"tickd/internal/config"
	"tickd/internal/model"
	"tickd/internal/store"
)

const (
	bootstrapAdmin    = "bootstrap-admin-password"
	bootstrapOperator = "bootstrap-operator-password"
)

func testManager(t *testing.T) (*Manager, config.Config, context.Context) {
	t.Helper()
	st, err := store.Open(context.Background(), t.TempDir()+"/auth.db", []byte("01234567890123456789012345678901"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	clk := &clock.Fake{T: time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)}
	cfg := config.Config{
		AdminUsername:             "admin",
		AdminPasswordHash:         hashPassword(t, bootstrapAdmin),
		AdminBootstrapPassword:    bootstrapAdmin,
		OperatorUsername:          "operator",
		OperatorPasswordHash:      hashPassword(t, bootstrapOperator),
		OperatorBootstrapPassword: bootstrapOperator,
	}
	return newManager(st, clk, bcrypt.MinCost), cfg, context.Background()
}

func hashPassword(t *testing.T, password string) []byte {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	return hash
}

func TestSyncSeedsAccountsThatMustChangePassword(t *testing.T) {
	manager, cfg, ctx := testManager(t)

	result, err := manager.Sync(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Seeded) != 2 {
		t.Fatalf("seeded = %v", result.Seeded)
	}
	if ok, err := manager.HasUsers(ctx); err != nil || !ok {
		t.Fatalf("has users = %v err=%v", ok, err)
	}

	admin, err := manager.Authenticate(ctx, "admin", bootstrapAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if !admin.MustChangePassword {
		t.Fatal("seeded account must require a password change")
	}
	if _, err := manager.Authenticate(ctx, "admin", "wrong-password"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong password error = %v", err)
	}
	if _, err := manager.Authenticate(ctx, "nobody", bootstrapAdmin); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("unknown user error = %v", err)
	}

	// Re-running startup syncing with the same environment password must not
	// clear the forced-change flag or replace the stored hash.
	if _, err := manager.Sync(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	admin, err = manager.Authenticate(ctx, "admin", bootstrapAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if !admin.MustChangePassword {
		t.Fatal("repeated sync must keep the forced-change flag")
	}
}

func TestChangePasswordAndEnvironmentReset(t *testing.T) {
	manager, cfg, ctx := testManager(t)
	if _, err := manager.Sync(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	firstUserPassword := "first-user-password-123"
	user, err := manager.ChangePassword(ctx, RoleAdmin, bootstrapAdmin, firstUserPassword)
	if err != nil {
		t.Fatal(err)
	}
	if user.MustChangePassword {
		t.Fatal("password change must clear the forced-change flag")
	}
	if _, err := manager.Authenticate(ctx, "admin", firstUserPassword); err != nil {
		t.Fatalf("new password should work: %v", err)
	}
	if _, err := manager.Authenticate(ctx, "admin", bootstrapAdmin); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("old password should fail: %v", err)
	}

	// A restart with the same environment password must keep the user's
	// chosen password.
	result, err := manager.Sync(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Seeded) != 0 || len(result.Reset) != 0 {
		t.Fatalf("unexpected sync result = %+v", result)
	}
	if _, err := manager.Authenticate(ctx, "admin", firstUserPassword); err != nil {
		t.Fatalf("user password was overwritten by sync: %v", err)
	}

	// Changing the environment password is an explicit reset. The temporary
	// password works once, requires another change, and the old password is
	// invalidated.
	resetPassword := "environment-reset-password"
	resetCfg := cfg
	resetCfg.AdminPasswordHash = hashPassword(t, resetPassword)
	resetCfg.AdminBootstrapPassword = resetPassword
	result, err = manager.Sync(ctx, resetCfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Reset) != 1 || result.Reset[0] != RoleAdmin {
		t.Fatalf("reset result = %+v", result)
	}
	user, err = manager.Authenticate(ctx, "admin", resetPassword)
	if err != nil {
		t.Fatal(err)
	}
	if !user.MustChangePassword {
		t.Fatal("environment reset must require a password change")
	}
	if _, err := manager.Authenticate(ctx, "admin", firstUserPassword); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("old password should fail after reset: %v", err)
	}

	finalPassword := "final-admin-password-456"
	if _, err := manager.ChangePassword(ctx, RoleAdmin, resetPassword, finalPassword); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Sync(ctx, resetCfg); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Authenticate(ctx, "admin", finalPassword); err != nil {
		t.Fatalf("password should survive restart after reset: %v", err)
	}

	// The operator account was never touched.
	if _, err := manager.Authenticate(ctx, "operator", bootstrapOperator); err != nil {
		t.Fatalf("operator password should be unchanged: %v", err)
	}
}

func TestSyncUpgradesLegacySHA256BootstrapFingerprint(t *testing.T) {
	manager, cfg, ctx := testManager(t)
	now := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	userPassword := "user-chosen-password"
	legacyFingerprint := sha256.Sum256([]byte(bootstrapAdmin))
	if err := manager.store.SaveUser(ctx, &model.User{
		Role:              RoleAdmin,
		Username:          "admin",
		PasswordHash:      hashPassword(t, userPassword),
		BootstrapHash:     fmt.Sprintf("%x", legacyFingerprint),
		PasswordUpdatedAt: now,
		CreatedAt:         now,
		UpdatedAt:         now,
	}); err != nil {
		t.Fatal(err)
	}
	result, err := manager.Sync(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Reset) != 0 {
		t.Fatalf("legacy fingerprint must not trigger reset: %+v", result)
	}
	if len(result.Seeded) != 1 || result.Seeded[0] != RoleOperator {
		t.Fatalf("only the missing operator account should be seeded: %+v", result)
	}
	if _, err := manager.Authenticate(ctx, "admin", userPassword); err != nil {
		t.Fatalf("user password must survive legacy upgrade: %v", err)
	}
	stored, err := manager.store.GetUserByRole(ctx, RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if stored.BootstrapHash == fmt.Sprintf("%x", legacyFingerprint) {
		t.Fatal("legacy bootstrap fingerprint should be upgraded")
	}
	if err := bcrypt.CompareHashAndPassword([]byte(stored.BootstrapHash), []byte(bootstrapAdmin)); err != nil {
		t.Fatalf("upgraded bootstrap hash does not verify: %v", err)
	}
}

func TestSyncDisablesAccountWhenPasswordUnset(t *testing.T) {
	manager, cfg, ctx := testManager(t)
	if _, err := manager.Sync(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	adminOnly := cfg
	adminOnly.OperatorPasswordHash = nil
	adminOnly.OperatorBootstrapPassword = ""
	result, err := manager.Sync(ctx, adminOnly)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Disabled) != 1 || result.Disabled[0] != RoleOperator {
		t.Fatalf("disabled result = %+v", result)
	}
	if _, err := manager.Authenticate(ctx, "operator", bootstrapOperator); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("disabled operator password should fail: %v", err)
	}
	if _, err := manager.Authenticate(ctx, "admin", bootstrapAdmin); err != nil {
		t.Fatalf("admin should remain enabled: %v", err)
	}
}

func TestSyncUpdatesUsernameWithoutResettingPassword(t *testing.T) {
	manager, cfg, ctx := testManager(t)
	if _, err := manager.Sync(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	password := "renamed-admin-password"
	if _, err := manager.ChangePassword(ctx, RoleAdmin, bootstrapAdmin, password); err != nil {
		t.Fatal(err)
	}

	renamed := cfg
	renamed.AdminUsername = "root"
	result, err := manager.Sync(ctx, renamed)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.UsernameUpdated) != 1 || result.UsernameUpdated[0] != RoleAdmin {
		t.Fatalf("username update result = %+v", result)
	}
	if _, err := manager.Authenticate(ctx, "root", password); err != nil {
		t.Fatalf("renamed user password should still work: %v", err)
	}
	if _, err := manager.Authenticate(ctx, "admin", password); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("old username should fail: %v", err)
	}
}

func TestChangePasswordValidation(t *testing.T) {
	manager, cfg, ctx := testManager(t)
	if _, err := manager.Sync(ctx, cfg); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name       string
		role       string
		current    string
		next       string
		validation bool
	}{
		{name: "empty current", role: RoleAdmin, current: "", next: "valid-new-password", validation: true},
		{name: "wrong current", role: RoleAdmin, current: "wrong-password", next: "valid-new-password"},
		{name: "short new", role: RoleAdmin, current: bootstrapAdmin, next: "short", validation: true},
		{name: "same password", role: RoleAdmin, current: bootstrapAdmin, next: bootstrapAdmin, validation: true},
		{name: "unknown role", role: "nobody", current: bootstrapAdmin, next: "valid-new-password"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := manager.ChangePassword(ctx, tc.role, tc.current, tc.next)
			var validation *ValidationError
			switch {
			case tc.validation && errors.As(err, &validation):
			case !tc.validation && errors.Is(err, ErrInvalidCredentials):
			default:
				t.Fatalf("error = %v", err)
			}
		})
	}

	if err := ValidatePassword("new_password", "short"); err == nil {
		t.Fatal("short password must be rejected")
	}
	long := make([]byte, config.MaxPasswordLength+1)
	for i := range long {
		long[i] = 'a'
	}
	if err := ValidatePassword("new_password", string(long)); err == nil {
		t.Fatal("over-long password must be rejected")
	}
}
