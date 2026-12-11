package iam

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"strings"

	auditpkg "hiops/internal/audit"
	"hiops/internal/iam/password"
	"hiops/internal/store"
)

// GenerateStrongInitialPassword creates a 24-character random password containing
// uppercase, lowercase, digits, and safe symbols, satisfying the platform password policy.
func GenerateStrongInitialPassword() (string, error) {
	const (
		upper  = "ABCDEFGHJKLMNPQRSTUVWXYZ"
		lower  = "abcdefghijkmnopqrstuvwxyz"
		digits = "23456789"
		symbol = "!@#%^&*-_+="
		all    = upper + lower + digits + symbol
	)
	pick := func(set string) (byte, error) {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(set))))
		if err != nil {
			return 0, err
		}
		return set[n.Int64()], nil
	}
	buf := make([]byte, 24)
	sets := []string{upper, lower, digits, symbol}
	for i, s := range sets {
		c, err := pick(s)
		if err != nil {
			return "", err
		}
		buf[i] = c
	}
	for i := len(sets); i < len(buf); i++ {
		c, err := pick(all)
		if err != nil {
			return "", err
		}
		buf[i] = c
	}
	// Fisher-Yates shuffle with crypto/rand.
	for i := len(buf) - 1; i > 0; i-- {
		jBig, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return "", err
		}
		j := int(jBig.Int64())
		buf[i], buf[j] = buf[j], buf[i]
	}
	return string(buf), nil
}

// AdminInitResult describes the initialized platform administrator account.
type AdminInitResult struct {
	UserID   string
	Username string
	Password string
}

// AdminInitAccount creates the first platform administrator for a fresh installation
// (方案 10.2 / P4-18) with a randomly generated password and must_change_password=true.
// It refuses to overwrite if any active local administrator already exists.
// Optional beforeCommit hooks run with the plaintext password right before committing
// so callers can persist the password file atomically and abort the DB transaction on I/O failure.
func AdminInitAccount(ctx context.Context, db *sql.DB, username, displayName, installedProject string, beforeCommit ...func(password string) error) (AdminInitResult, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		username = "admin"
	}
	displayName = strings.TrimSpace(displayName)
	if displayName == "" {
		displayName = "平台管理员"
	}
	installedProject = strings.TrimSpace(installedProject)
	if installedProject == "" {
		installedProject = "main"
	}
	rawPass, err := GenerateStrongInitialPassword()
	if err != nil {
		return AdminInitResult{}, err
	}
	hash, err := password.Hash(rawPass)
	if err != nil {
		return AdminInitResult{}, err
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return AdminInitResult{}, err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(785821901650)"); err != nil {
		return AdminInitResult{}, err
	}
	var existingAdmins int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM iam_users WHERE is_admin=true AND id<>'demo-user'`).Scan(&existingAdmins); err != nil {
		return AdminInitResult{}, err
	}
	if existingAdmins > 0 {
		return AdminInitResult{}, errors.New("平台管理员账号已存在，如需重置口令请使用 hiops admin reset-password")
	}
	var usernameTaken bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM iam_users WHERE lower(username)=lower($1))`, username).Scan(&usernameTaken); err != nil {
		return AdminInitResult{}, err
	}
	if usernameTaken {
		return AdminInitResult{}, fmt.Errorf("用户名 %q 已存在", username)
	}

	const adminID = "initial-admin"
	if _, err := tx.ExecContext(ctx, `
INSERT INTO iam_users(id, username, name, password_hash, is_admin, account_status, must_change_password, password_updated_at)
VALUES($1, $2, $3, $4, true, 'active', true, now())`, adminID, username, displayName, hash); err != nil {
		return AdminInitResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO env_environments(id, name) VALUES($1, '默认环境') ON CONFLICT(id) DO NOTHING`, installedProject); err != nil {
		return AdminInitResult{}, err
	}
	if err := SeedBuiltinRolesTx(ctx, tx); err != nil {
		return AdminInitResult{}, fmt.Errorf("seed builtin iam roles: %w", err)
	}
	if err := SyncLegacyPlatformAdminBindingTx(ctx, tx, adminID, true, "cli-admin"); err != nil {
		return AdminInitResult{}, fmt.Errorf("bind platform_admin role: %w", err)
	}
	if err := SyncLegacyMembershipBindingTx(ctx, tx, installedProject, adminID, "admin", "cli-admin"); err != nil {
		return AdminInitResult{}, fmt.Errorf("bind env_admin role: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO iam_password_history(id, user_id, password_hash) VALUES($1, $2, $3)`, store.UID(), adminID, hash); err != nil {
		return AdminInitResult{}, err
	}
	if err := auditpkg.RecordPlatform(ctx, tx, auditpkg.Event{
		ActorType:    "system",
		ActorID:      "cli-admin",
		ActorName:    "hiops admin init",
		Action:       "admin.init",
		ResourceType: "user",
		ResourceID:   adminID,
		Outcome:      "success",
		Detail:       map[string]any{"username": username, "mustChangePassword": true},
	}); err != nil {
		return AdminInitResult{}, err
	}
	for _, hook := range beforeCommit {
		if hook != nil {
			if err := hook(rawPass); err != nil {
				return AdminInitResult{}, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return AdminInitResult{}, err
	}
	return AdminInitResult{UserID: adminID, Username: username, Password: rawPass}, nil
}

// AdminResetPasswordResult describes a CLI-initiated account password reset.
type AdminResetPasswordResult struct {
	UserID          string
	Username        string
	Password        string
	RevokedSessions int64
}

// AdminResetPassword resets a local user's password to a strong random password,
// forces password change on next login, unlocks any lockout state, revokes all active
// sessions, and writes a signed platform audit record (方案 3.1 / P4-18).
// Optional beforeCommit hooks run with the plaintext password right before committing.
func AdminResetPassword(ctx context.Context, db *sql.DB, username string, beforeCommit ...func(password string) error) (AdminResetPasswordResult, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return AdminResetPasswordResult{}, errors.New("请指定 --username 参数")
	}
	rawPass, err := GenerateStrongInitialPassword()
	if err != nil {
		return AdminResetPasswordResult{}, err
	}
	hash, err := password.Hash(rawPass)
	if err != nil {
		return AdminResetPasswordResult{}, err
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return AdminResetPasswordResult{}, err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(785821901650)"); err != nil {
		return AdminResetPasswordResult{}, err
	}
	var userID, actualUsername, status string
	err = tx.QueryRowContext(ctx, `SELECT id, username, account_status FROM iam_users WHERE lower(username)=lower($1) AND id<>'demo-user' FOR UPDATE`, username).
		Scan(&userID, &actualUsername, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return AdminResetPasswordResult{}, fmt.Errorf("未找到账号 %q", username)
	}
	if err != nil {
		return AdminResetPasswordResult{}, err
	}
	if status == "disabled" {
		return AdminResetPasswordResult{}, fmt.Errorf("账号 %q 已停用，请先启用后再重置口令", actualUsername)
	}
	if _, err := tx.ExecContext(ctx, `
UPDATE iam_users
SET password_hash=$2,
    account_status='active',
    must_change_password=true,
    password_updated_at=now(),
    locked_until=NULL
WHERE id=$1`, userID, hash); err != nil {
		return AdminResetPasswordResult{}, err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM iam_sessions WHERE user_id=$1`, userID)
	if err != nil {
		return AdminResetPasswordResult{}, err
	}
	revoked, _ := res.RowsAffected()
	if _, err := tx.ExecContext(ctx, `DELETE FROM iam_account_credentials WHERE user_id=$1`, userID); err != nil {
		return AdminResetPasswordResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO iam_password_history(id, user_id, password_hash) VALUES($1, $2, $3)`, store.UID(), userID, hash); err != nil {
		return AdminResetPasswordResult{}, err
	}
	if err := auditpkg.RecordPlatform(ctx, tx, auditpkg.Event{
		ActorType:    "system",
		ActorID:      "cli-admin",
		ActorName:    "hiops admin reset-password",
		Action:       "admin.reset_password",
		ResourceType: "user",
		ResourceID:   userID,
		Outcome:      "success",
		Detail:       map[string]any{"username": actualUsername, "revokedSessions": revoked, "mustChangePassword": true},
	}); err != nil {
		return AdminResetPasswordResult{}, err
	}
	for _, hook := range beforeCommit {
		if hook != nil {
			if err := hook(rawPass); err != nil {
				return AdminResetPasswordResult{}, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return AdminResetPasswordResult{}, err
	}
	return AdminResetPasswordResult{
		UserID:          userID,
		Username:        actualUsername,
		Password:        rawPass,
		RevokedSessions: revoked,
	}, nil
}
