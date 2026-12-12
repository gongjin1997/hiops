package iam

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"math/big"
	"net/http"
	"time"

	"hiops/internal/httpx"
	iampassword "hiops/internal/iam/password"
)

// TempPasswordSchema (migration v172) replaces account activation codes with
// temporary passwords (DESIGN.md 7.9、7.17, 决策 D22, 开发清单 P5-20 第 2 条):
// an administrator creating a user or resetting a password gets a platform-generated
// temporary password, shown once and valid for 24 hours; the first login with it can
// only change the password or sign out. Accounts still waiting for activation from
// before the upgrade have no usable password: they become "须改密" and are listed as
// upgrade leftovers so an administrator issues them a temporary password.
const TempPasswordSchema = `
ALTER TABLE iam_users ADD COLUMN IF NOT EXISTS temp_password_expires_at timestamptz;
UPDATE iam_users SET must_change_password = true
 WHERE password_hash IN ('pending-activation','pending-reset');
INSERT INTO upgrade_leftovers(migration, source, item_key, reason, category, payload)
SELECT 172, 'iam_users', u.id,
       '账号在升级前还没有激活或正在重设密码，请在“系统管理 › 用户管理”为其重设临时密码',
       'pending_account',
       jsonb_build_object('username', u.username, 'name', u.name)
  FROM iam_users u
 WHERE u.password_hash IN ('pending-activation','pending-reset')
   AND u.account_status <> 'disabled'
   AND u.id <> 'demo-user'
   AND NOT EXISTS (SELECT 1 FROM upgrade_leftovers l
                    WHERE l.category = 'pending_account' AND l.item_key = u.id AND l.resolved_at IS NULL);
DELETE FROM iam_account_credentials;
`

// TemporaryPasswordValidity is how long an issued temporary password can be used to sign in.
const TemporaryPasswordValidity = 24 * time.Hour

const (
	tempUpper  = "ABCDEFGHJKLMNPQRSTUVWXYZ"
	tempLower  = "abcdefghijkmnpqrstuvwxyz"
	tempDigit  = "23456789"
	tempSymbol = "!#%+=?@^_-"
)

func randomFrom(set string) (byte, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(int64(len(set))))
	if err != nil {
		return 0, err
	}
	return set[n.Int64()], nil
}

// GenerateTemporaryPassword returns a 16-character password that satisfies the
// password policy (all four character classes) and avoids look-alike characters.
func GenerateTemporaryPassword() (string, error) {
	all := tempUpper + tempLower + tempDigit + tempSymbol
	buf := make([]byte, 0, 16)
	for _, set := range []string{tempUpper, tempLower, tempDigit, tempSymbol} {
		c, err := randomFrom(set)
		if err != nil {
			return "", err
		}
		buf = append(buf, c)
	}
	for len(buf) < 16 {
		c, err := randomFrom(all)
		if err != nil {
			return "", err
		}
		buf = append(buf, c)
	}
	// Fisher–Yates shuffle so the class-guaranteed characters are not always first.
	for i := len(buf) - 1; i > 0; i-- {
		j, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return "", err
		}
		buf[i], buf[j.Int64()] = buf[j.Int64()], buf[i]
	}
	pw := string(buf)
	if !iampassword.ValidPolicy(pw) {
		return "", errors.New("generated temporary password does not satisfy the policy")
	}
	return pw, nil
}

// issueTemporaryPassword sets a fresh temporary password on the account, forces a
// change at next login, ends every session of the account and resolves an open
// "pending activation" upgrade leftover. The plaintext is returned exactly once.
func issueTemporaryPassword(ctx context.Context, tx *sql.Tx, actor string, a nativeAccount) (accountCredential, error) {
	temp, err := GenerateTemporaryPassword()
	if err != nil {
		return accountCredential{}, err
	}
	hash, err := iampassword.Hash(temp)
	if err != nil {
		return accountCredential{}, err
	}
	var previous string
	if err = tx.QueryRowContext(ctx, `SELECT password_hash FROM iam_users WHERE id=$1`, a.ID).Scan(&previous); err != nil {
		return accountCredential{}, err
	}
	if isRealPasswordHash(previous) {
		if err = recordPasswordHistoryTx(ctx, tx, a.ID, previous); err != nil {
			return accountCredential{}, err
		}
	}
	var expires time.Time
	err = tx.QueryRowContext(ctx, `
UPDATE iam_users
   SET password_hash = $2,
       must_change_password = true,
       temp_password_expires_at = clock_timestamp() + make_interval(secs => $3),
       password_updated_at = clock_timestamp(),
       account_status = CASE WHEN account_status = 'disabled' THEN 'disabled' ELSE 'active' END,
       locked_until = NULL
 WHERE id = $1
RETURNING temp_password_expires_at`, a.ID, hash, TemporaryPasswordValidity.Seconds()).Scan(&expires)
	if err != nil {
		return accountCredential{}, err
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM iam_sessions WHERE user_id=$1`, a.ID); err != nil {
		return accountCredential{}, err
	}
	if _, err = tx.ExecContext(ctx, `
UPDATE upgrade_leftovers SET resolved_at = clock_timestamp(), resolved_by = $2, resolution_note = '已重设临时密码'
 WHERE category = 'pending_account' AND item_key = $1 AND resolved_at IS NULL`, a.ID, actor); err != nil {
		return accountCredential{}, err
	}
	if a.Status != "disabled" {
		a.Status = "active"
	}
	return accountCredential{Account: a, TemporaryPassword: temp, ExpiresAt: expires}, nil
}

func isRealPasswordHash(h string) bool {
	switch h {
	case "", "pending-activation", "pending-reset", "disabled", "sso-managed", "external-only":
		return false
	}
	return true
}

// errTemporaryPasswordExpired is returned at login when a forced-change account
// still carries a temporary password whose 24-hour validity has passed.
var errTemporaryPasswordExpired = &httpx.ReleaseError{Status: http.StatusUnauthorized, Code: "temporary_password_expired", Message: "临时密码已过期，请联系平台管理员重设"}

// checkTemporaryPassword rejects sign-in with an expired temporary password.
func (s *Service) checkTemporaryPassword(ctx context.Context, userID string) error {
	var mustChange bool
	var expires sql.NullTime
	err := s.DB.QueryRowContext(ctx, `SELECT must_change_password, temp_password_expires_at FROM iam_users WHERE id=$1`, userID).Scan(&mustChange, &expires)
	if err != nil {
		return err
	}
	if mustChange && expires.Valid && time.Now().After(expires.Time) {
		return errTemporaryPasswordExpired
	}
	return nil
}

// accountListView is the user-management row (DESIGN.md 7.17): the base account plus
// the states the list shows — 须改密（临时密码未改或密码已过期）、已锁定、已停用.
type accountListView struct {
	nativeAccount
	Email                 string     `json:"email"`
	MustChangePassword    bool       `json:"mustChangePassword"`
	TempPasswordExpiresAt *time.Time `json:"tempPasswordExpiresAt,omitempty"`
	LockedUntil           *time.Time `json:"lockedUntil,omitempty"`
	LastLoginAt           *time.Time `json:"lastLoginAt,omitempty"`
	CreatedAt             *time.Time `json:"createdAt,omitempty"`
}

const accountListQuery = `
SELECT u.id, u.username, u.name, u.is_admin, u.account_status,
       coalesce(u.email, ''), u.must_change_password, u.temp_password_expires_at,
       CASE WHEN u.locked_until > clock_timestamp() THEN u.locked_until END,
       (SELECT max(s.created_at) FROM iam_sessions s WHERE s.user_id = u.id),
       u.created_at
  FROM iam_users u
 WHERE u.id <> 'demo-user'
 ORDER BY u.username`

func scanAccountListView(rows *sql.Rows) (accountListView, error) {
	var v accountListView
	v.CredentialType = "local"
	var temp, locked, last, created sql.NullTime
	err := rows.Scan(&v.ID, &v.Username, &v.Name, &v.IsAdmin, &v.Status, &v.Email, &v.MustChangePassword, &temp, &locked, &last, &created)
	if temp.Valid {
		v.TempPasswordExpiresAt = &temp.Time
	}
	if locked.Valid {
		v.LockedUntil = &locked.Time
	}
	if last.Valid {
		v.LastLoginAt = &last.Time
	}
	if created.Valid {
		v.CreatedAt = &created.Time
	}
	return v, err
}
