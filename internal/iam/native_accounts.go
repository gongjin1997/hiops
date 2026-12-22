package iam

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	iampassword "hiops/internal/iam/password"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

const nativeAccountsSchema = `
ALTER TABLE users ADD COLUMN account_status text NOT NULL DEFAULT 'active' CHECK (account_status IN ('active','pending','disabled'));
CREATE TABLE account_credentials (
  user_id text PRIMARY KEY REFERENCES users(id), digest text NOT NULL UNIQUE,
  purpose text NOT NULL CHECK(purpose IN ('activate','reset')), expires_at timestamptz NOT NULL
);
CREATE TABLE account_events (
  id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, actor text NOT NULL REFERENCES users(id),
  subject text NOT NULL REFERENCES users(id), action text NOT NULL, at timestamptz NOT NULL DEFAULT now()
);
`

// Historical migration 9 remains part of the installed schema history.
const ssoSchema = `
CREATE TABLE IF NOT EXISTS oidc_pending(state_hash text PRIMARY KEY,nonce text NOT NULL,verifier text NOT NULL,browser_hash text NOT NULL,expires_at timestamptz NOT NULL);
CREATE INDEX IF NOT EXISTS oidc_pending_expiry ON oidc_pending(expires_at);
CREATE TABLE IF NOT EXISTS external_identities(issuer text NOT NULL,subject text NOT NULL,user_id text NOT NULL REFERENCES users(id),PRIMARY KEY(issuer,subject),UNIQUE(issuer,user_id));
`

const identityDirectorySchema = `
DELETE FROM sessions;
DELETE FROM oidc_pending;
DELETE FROM legacy_portal_identity_key;
DELETE FROM account_credentials;
UPDATE users SET password_hash='pending-reset',
 account_status=CASE WHEN account_status='disabled' THEN 'disabled' ELSE 'pending' END
 WHERE password_hash='external-only';
UPDATE users SET password_hash='disabled',account_status='disabled',is_admin=false WHERE id='demo-user';
DELETE FROM memberships WHERE user_id='demo-user';
`

type nativeAccount struct {
	ID             string `json:"id"`
	Username       string `json:"username"`
	Name           string `json:"name"`
	IsAdmin        bool   `json:"isAdmin"`
	Status         string `json:"status"`
	CredentialType string `json:"credentialType"`
}

const accountColumns = `id,username,name,is_admin,account_status`

// IAMAccountCreateRequest is the request payload for POST /api/v1/accounts.
type IAMAccountCreateRequest struct {
	Username string `json:"username" label:"登录名" required:"true" minLength:"2" maxLength:"48" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_.-]{1,47}$"`
	Name     string `json:"name" label:"姓名" required:"true" minLength:"1" maxLength:"150"`
	Email    string `json:"email,omitempty" label:"邮箱" maxLength:"254"`
	IsAdmin  bool   `json:"isAdmin" label:"平台管理员"`
}

// IAMAccountUpdateRequest is the request payload for PATCH /api/v1/accounts/{account}.
type IAMAccountUpdateRequest struct {
	Name    *string `json:"name,omitempty" label:"姓名" minLength:"1" maxLength:"150"`
	IsAdmin *bool   `json:"isAdmin,omitempty" label:"平台管理员"`
	Enabled *bool   `json:"enabled,omitempty" label:"是否启用"`
}

// IAMPasswordChangeRequest is the request payload for POST /api/v1/me/password.
type IAMPasswordChangeRequest struct {
	Current string `json:"current" label:"当前密码" required:"true" writeOnly:"true"`
	New     string `json:"new" label:"新密码" required:"true" minLength:"12" maxLength:"128" writeOnly:"true"`
}

// accountCredential is returned once when a temporary password is issued (DESIGN.md 5.21、7.17).
type accountCredential struct {
	Account           nativeAccount `json:"account"`
	TemporaryPassword string        `json:"temporaryPassword" readOnly:"true"`
	ExpiresAt         time.Time     `json:"expiresAt"`
}

func readAccount(row interface{ Scan(...any) error }) (v nativeAccount, err error) {
	v.CredentialType = "local"
	err = row.Scan(&v.ID, &v.Username, &v.Name, &v.IsAdmin, &v.Status)
	return
}
func (s *Service) RegisterNativeAccounts(m *http.ServeMux) {
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/accounts", Response: []accountListView{}, Permission: perm.PermSystemUserRead, Scope: httpx.ScopePlatform, Summary: "查询平台本地用户账号列表"}, s.listNativeAccounts)
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: "/accounts", Response: accountCredential{}, Permission: perm.PermSystemUserWrite, Scope: httpx.ScopePlatform, Summary: "创建平台本地用户账号并签发临时密码", Request: IAMAccountCreateRequest{}}, s.createNativeAccount)
	s.registerDeclared(m, httpx.RouteSpec{Method: "PATCH", Pattern: "/accounts/{account}", Response: nativeAccount{}, Permission: perm.PermSystemUserWrite, Scope: httpx.ScopePlatform, Summary: "更新平台本地用户账号信息或启停状态", Request: IAMAccountUpdateRequest{}}, s.patchNativeAccount)
	s.registerDeclared(m, httpx.RouteSpec{NoRequestBody: true, Method: "POST", Pattern: "/accounts/{account}/credential", Response: accountCredential{}, Permission: perm.PermSystemUserWrite, Scope: httpx.ScopePlatform, Summary: "重设平台本地用户临时密码"}, s.resetNativeAccount)
}
func (s *Service) AccountAdmin(w http.ResponseWriter, r *http.Request) (httpx.Actor, bool) {
	if ac, ok := authorizedFromContext(r.Context()); ok && ac.decision.Allowed && ac.scope == httpx.ScopePlatform {
		return ac.actor, true
	}
	a, ok := s.Actor(w, r)
	if ok && !a.IsAdmin {
		httpx.Fail(w, 403, "需要平台管理员权限")
		return a, false
	}
	return a, ok
}
func (s *Service) listNativeAccounts(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.AccountAdmin(w, r); !ok {
		return
	}
	rows, err := s.DB.QueryContext(r.Context(), accountListQuery)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	out := []accountListView{}
	for rows.Next() {
		a, e := scanAccountListView(rows)
		if e != nil {
			httpx.InternalError(w, e)
			return
		}
		out = append(out, a)
	}
	if err = rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, out)
}

// Serialize changes to the set of usable local administrators. Re-read the
// caller's session under the same lock so a concurrent demotion takes effect.
func (s *Service) AccountTransaction(r *http.Request, actor httpx.Actor) (*sql.Tx, error) {
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(785821901650)")
	if err == nil {
		var admin bool
		_, admin, err = LockLocalSession(r, tx, actor.ID, false)
		if err == nil && !admin {
			dec, dErr := Evaluate(ctx, tx, AuthzRequest{
				SubjectType: perm.SubjectUser,
				SubjectID:   actor.ID,
				AnyOf:       []string{perm.PermSystemUserWrite, perm.PermSystemEnvironmentWrite},
				ScopeType:   perm.ScopePlatform,
			})
			if dErr != nil {
				err = dErr
			} else if !dec.Allowed {
				err = &httpx.ReleaseError{Status: 403, Message: "管理权限已失效"}
			}
		}
	}
	if err != nil {
		tx.Rollback()
		return nil, err
	}
	return tx, nil
}
func AccountEvent(ctx context.Context, tx *sql.Tx, actor, subject, action string) error {
	return auditpkg.RecordAccountEvent(ctx, tx, actor, subject, action)
}

// createNativeAccount creates a local user with a platform-generated temporary password
// (shown once, valid 24 hours, must be changed at first login; docs/design/页面设计.md 7.17, 决策 D22).
func (s *Service) createNativeAccount(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.AccountAdmin(w, r)
	if !ok {
		return
	}
	var in IAMAccountCreateRequest
	if !httpx.Decode(w, r, &in) {
		return
	}
	var fe httpx.FieldErrors
	normUser := strings.ToLower(strings.TrimSpace(in.Username))
	if !usernamePattern.MatchString(normUser) || normUser == "demo" {
		fe.Add("username", "请输入有效的本地账号（2 至 48 位字母、数字或 _.-）")
	}
	if !validLabel(strings.TrimSpace(in.Name)) {
		fe.Add("name", "请输入有效的姓名")
	}
	if len(strings.TrimSpace(in.Email)) > 254 {
		fe.Add("email", "邮箱过长")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	tx, err := s.AccountTransaction(r, actor)
	if err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	defer tx.Rollback()
	result, err := ProvisionLocalAccount(r.Context(), tx, actor.ID, in.Username, in.Name, in.IsAdmin)
	if err == nil && strings.TrimSpace(in.Email) != "" {
		_, err = tx.ExecContext(r.Context(), `UPDATE iam_users SET email=$2 WHERE id=$1`, result.Account.ID, strings.TrimSpace(in.Email))
	}
	if err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	if err = tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 201, result)
}

// ProvisionLocalAccount inserts a local account and issues its first temporary password.
func ProvisionLocalAccount(ctx context.Context, tx *sql.Tx, actor, username, name string, isAdmin bool) (accountCredential, error) {
	username = strings.ToLower(strings.TrimSpace(username))
	name = strings.TrimSpace(name)
	if !usernamePattern.MatchString(username) || !validLabel(name) || username == "demo" {
		return accountCredential{}, &httpx.ReleaseError{Status: 422, Message: "请输入有效的本地账号和姓名"}
	}
	a, err := readAccount(tx.QueryRowContext(ctx, `INSERT INTO iam_users(id,username,name,password_hash,is_admin,account_status,must_change_password)
VALUES ($1,$2,$3,'pending-reset',$4,'active',true) ON CONFLICT(username) DO NOTHING RETURNING `+accountColumns, store.UID(), username, name, isAdmin))
	if errors.Is(err, sql.ErrNoRows) {
		return accountCredential{}, &httpx.ReleaseError{Status: 409, Message: "登录名已存在"}
	}
	if err != nil {
		return accountCredential{}, err
	}
	issued, err := issueTemporaryPassword(ctx, tx, actor, a)
	if err == nil && isAdmin {
		err = SyncLegacyPlatformAdminBindingTx(ctx, tx, a.ID, true, actor)
	}
	if err == nil {
		err = AccountEvent(ctx, tx, actor, a.ID, "account.create")
	}
	return issued, err
}

func retainAccountAdmin(ctx context.Context, tx *sql.Tx, actor string, a nativeAccount) error {
	if actor == a.ID {
		return &httpx.ReleaseError{Status: 409, Message: "请由另一名平台管理员处理自己的管理资格或凭据"}
	}
	if !a.IsAdmin || a.Status != "active" {
		return nil
	}
	var another bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM iam_users u WHERE u.id<>$1 AND u.is_admin AND `+activeLocalAccount+`)`, a.ID).Scan(&another)
	if err == nil && !another {
		return &httpx.ReleaseError{Status: 409, Message: "需保留一名可登录的本地平台管理员"}
	}
	return err
}
func (s *Service) modifyNativeAccount(w http.ResponseWriter, r *http.Request, update *IAMAccountUpdateRequest) {
	actor, ok := s.AccountAdmin(w, r)
	if !ok {
		return
	}
	tx, err := s.AccountTransaction(r, actor)
	if err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	defer tx.Rollback()
	ctx := r.Context()
	a, err := readAccount(tx.QueryRowContext(ctx, "SELECT "+accountColumns+" FROM iam_users WHERE id=$1 AND id<>'demo-user' FOR NO KEY UPDATE", r.PathValue("account")))
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 404, "账号不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	var result any
	action := "account.update"
	if update == nil {
		if a.Status == "disabled" {
			httpx.Fail(w, 409, "当前账号状态无法签发本地凭据")
			return
		}
		if err = retainAccountAdmin(ctx, tx, actor.ID, a); err != nil {
			httpx.ChangeHTTP(w, err)
			return
		}
		result, err = issueTemporaryPassword(ctx, tx, actor.ID, a)
		action = "credential.reset"
	} else {
		a, action, err = updateLocalAccount(ctx, tx, actor.ID, a, update)
		if err != nil {
			httpx.ChangeHTTP(w, err)
			return
		}
		result = a
	}
	if err == nil {
		err = AccountEvent(ctx, tx, actor.ID, a.ID, action)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, result)
}
func updateLocalAccount(ctx context.Context, tx *sql.Tx, actor string, a nativeAccount, update *IAMAccountUpdateRequest) (nativeAccount, string, error) {
	action := "account.update"
	var err error
	if (update.Enabled != nil && !*update.Enabled) || (update.IsAdmin != nil && !(*update.IsAdmin) && a.IsAdmin) {
		if err = retainAccountAdmin(ctx, tx, actor, a); err != nil {
			return a, action, err
		}
	}
	if update.Name != nil {
		a.Name = strings.TrimSpace(*update.Name)
		if !validLabel(a.Name) {
			return a, action, &httpx.ReleaseError{Status: 422, Message: "姓名不能为空或过长"}
		}
	}
	isAdminChanged := update.IsAdmin != nil && *update.IsAdmin != a.IsAdmin
	if update.IsAdmin != nil {
		a.IsAdmin = *update.IsAdmin
	}
	if update.Enabled != nil && !*update.Enabled {
		a.Status = "disabled"
		action = "account.disable"
		_, err = tx.ExecContext(ctx, "DELETE FROM iam_sessions WHERE user_id=$1", a.ID)
	} else if update.Enabled != nil && *update.Enabled && a.Status == "disabled" {
		err = tx.QueryRowContext(ctx, "SELECT CASE WHEN password_hash IN ('pending-reset','pending-activation') THEN 'pending' ELSE 'active' END FROM iam_users WHERE id=$1", a.ID).Scan(&a.Status)
		action = "account.enable"
	}
	if err == nil {
		_, err = tx.ExecContext(ctx, "UPDATE iam_users SET name=$2,is_admin=$3,account_status=$4 WHERE id=$1", a.ID, a.Name, a.IsAdmin, a.Status)
	}
	if err == nil && update.IsAdmin != nil {
		err = SyncLegacyPlatformAdminBindingTx(ctx, tx, a.ID, a.IsAdmin, actor)
	}
	if err == nil && isAdminChanged {
		err = RevokeOtherSessionsTx(ctx, tx, a.ID, "")
	}
	return a, action, err
}
func (s *Service) patchNativeAccount(w http.ResponseWriter, r *http.Request) {
	var in IAMAccountUpdateRequest
	if !httpx.Decode(w, r, &in) {
		return
	}
	if in.Name == nil && in.IsAdmin == nil && in.Enabled == nil {
		httpx.Fail(w, 422, "缺少变更字段")
		return
	}
	if in.Name != nil && !validLabel(strings.TrimSpace(*in.Name)) {
		httpx.FailField(w, "name", "姓名不能为空或过长")
		return
	}
	s.modifyNativeAccount(w, r, &in)
}
func (s *Service) resetNativeAccount(w http.ResponseWriter, r *http.Request) {
	s.modifyNativeAccount(w, r, nil)
}
func (s *Service) revokeSessions(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.Actor(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if _, _, err = LockLocalSession(r, tx, actor.ID, true); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM iam_sessions WHERE user_id=$1", actor.ID)
	if err == nil {
		err = AccountEvent(ctx, tx, actor.ID, actor.ID, "session.revoke_all")
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	s.clearSessionCookies(w)
	httpx.WriteJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Service) changePassword(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.Actor(w, r)
	if !ok {
		return
	}
	var in IAMPasswordChangeRequest
	if !httpx.DecodeLimit(w, r, &in, 16<<10) {
		return
	}
	if !iampassword.ValidPolicy(in.New) || in.Current == in.New {
		httpx.FailField(w, "new", "新密码须至少 12 位、包含至少三类字符，且不能与当前密码相同")
		return
	}
	if !s.allowPasswordAttempt(r) {
		httpx.Fail(w, 429, "请求过多，请稍后再试")
		return
	}
	ctx := r.Context()
	var previous string
	err := s.DB.QueryRowContext(ctx, "SELECT u.password_hash FROM iam_users u WHERE u.id=$1 AND "+activeLocalAccount, actor.ID).Scan(&previous)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 401, "会话已结束，请重新登录")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if !iampassword.Matches(previous, in.Current) {
		httpx.Fail(w, 403, "当前密码不匹配")
		return
	}
	next, err := iampassword.Hash(in.New)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	current, _, err := LockLocalSession(r, tx, actor.ID, true)
	if err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	if current != previous {
		httpx.Fail(w, 401, "账号凭据已变更，请重新登录")
		return
	}
	if err = checkPasswordHistoryTx(ctx, tx, actor.ID, previous, in.New); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	if err = recordPasswordHistoryTx(ctx, tx, actor.ID, previous); err != nil {
		httpx.InternalError(w, err)
		return
	}
	_, err = tx.ExecContext(ctx, "UPDATE iam_users SET password_hash=$2, password_updated_at=clock_timestamp(), must_change_password=false, temp_password_expires_at=NULL WHERE id=$1", actor.ID, next)
	if err == nil {
		_, err = tx.ExecContext(ctx, "DELETE FROM iam_sessions WHERE user_id=$1", actor.ID)
	}
	if err == nil {
		err = AccountEvent(ctx, tx, actor.ID, actor.ID, "credential.change")
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	s.clearSessionCookies(w)
	httpx.WriteJSON(w, 200, map[string]bool{"ok": true})
}

// TemporaryPasswordValidity is how long an issued temporary password can be used to sign in.
const TemporaryPasswordValidity = 24 * time.Hour

// issueTemporaryPassword sets a fresh temporary password on the account, forces a
// change at next login, ends every session of the account and resolves an open
// "pending activation" upgrade leftover. The plaintext is returned exactly once.
func issueTemporaryPassword(ctx context.Context, tx *sql.Tx, actor string, a nativeAccount) (accountCredential, error) {
	temp, err := iampassword.Generate(16)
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

// accountListView is the user-management row (docs/design/页面设计.md 7.17): the base account plus
// the states the list shows — 须改密（临时密码未改或密码已过期）、已锁定、已停用.
type accountListView struct {
	nativeAccount
	Email                 string     `json:"email"`
	MustChangePassword    bool       `json:"mustChangePassword" readOnly:"true"`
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
