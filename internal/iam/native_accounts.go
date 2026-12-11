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

type accountUpdate struct {
	Name    *string `json:"name"`
	IsAdmin *bool   `json:"isAdmin"`
	Enabled *bool   `json:"enabled"`
}
type accountCredential struct {
	Account   nativeAccount `json:"account"`
	Code      string        `json:"code"`
	ExpiresAt time.Time     `json:"expiresAt"`
}

func readAccount(row interface{ Scan(...any) error }) (v nativeAccount, err error) {
	v.CredentialType = "local"
	err = row.Scan(&v.ID, &v.Username, &v.Name, &v.IsAdmin, &v.Status)
	return
}
func (s *Service) RegisterNativeAccounts(m *http.ServeMux) {
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/accounts", Permission: perm.PermSystemUserRead, Scope: httpx.ScopePlatform}, s.listNativeAccounts)
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: "/accounts", Permission: perm.PermSystemUserWrite, Scope: httpx.ScopePlatform}, s.createNativeAccount)
	s.registerDeclared(m, httpx.RouteSpec{Method: "PATCH", Pattern: "/accounts/{account}", Permission: perm.PermSystemUserWrite, Scope: httpx.ScopePlatform}, s.patchNativeAccount)
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: "/accounts/{account}/credential", Permission: perm.PermSystemUserWrite, Scope: httpx.ScopePlatform}, s.resetNativeAccount)
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: "/account/activate", Scope: httpx.ScopePublic}, s.activateNativeAccount)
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
	rows, err := s.DB.QueryContext(r.Context(), "SELECT "+accountColumns+" FROM iam_users WHERE id<>'demo-user' ORDER BY username")
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	out := []nativeAccount{}
	for rows.Next() {
		a, e := readAccount(rows)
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
func IssueAccountCode(ctx context.Context, tx *sql.Tx, a nativeAccount, purpose string) (accountCredential, error) {
	code := store.UID() + store.UID()
	validity := "24 hours"
	if purpose == "reset" {
		validity = "1 hour"
	}
	result := accountCredential{Account: a, Code: code}
	err := tx.QueryRowContext(ctx, `INSERT INTO iam_account_credentials(user_id,digest,purpose,expires_at) VALUES($1,$2,$3,clock_timestamp()+$4::interval)
	ON CONFLICT(user_id) DO UPDATE SET digest=EXCLUDED.digest,purpose=EXCLUDED.purpose,expires_at=EXCLUDED.expires_at RETURNING expires_at`, a.ID, store.TokenDigest(code), purpose, validity).Scan(&result.ExpiresAt)
	return result, err
}
func (s *Service) createNativeAccount(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.AccountAdmin(w, r)
	if !ok {
		return
	}
	var in struct {
		Username           string `json:"username"`
		Name               string `json:"name"`
		Email              string `json:"email"`
		IsAdmin            bool   `json:"isAdmin"`
		InitialPassword    string `json:"initialPassword"`
		MustChangePassword *bool  `json:"mustChangePassword"`
	}
	if !httpx.Decode(w, r, &in) {
		return
	}
	if in.InitialPassword != "" && !iampassword.ValidPolicy(in.InitialPassword) {
		httpx.Fail(w, 422, "初始密码须至少 12 位且包含至少三类字符")
		return
	}
	tx, err := s.AccountTransaction(r, actor)
	if err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	defer tx.Rollback()
	ctx := r.Context()
	var result any
	if in.InitialPassword != "" {
		mustChange := true
		if in.MustChangePassword != nil {
			mustChange = *in.MustChangePassword
		}
		result, err = provisionLocalAccountWithPassword(ctx, tx, actor.ID, in.Username, in.Name, in.Email, in.InitialPassword, in.IsAdmin, mustChange)
	} else {
		result, err = ProvisionLocalAccount(ctx, tx, actor.ID, in.Username, in.Name, in.IsAdmin)
	}
	if err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 201, result)
}
func ProvisionLocalAccount(ctx context.Context, tx *sql.Tx, actor, username, name string, isAdmin bool) (accountCredential, error) {
	username = strings.ToLower(strings.TrimSpace(username))
	name = strings.TrimSpace(name)
	if !usernamePattern.MatchString(username) || !validLabel(name) || username == "demo" {
		return accountCredential{}, &httpx.ReleaseError{Status: 422, Message: "请输入有效的本地账号和姓名"}
	}
	a, err := readAccount(tx.QueryRowContext(ctx, `INSERT INTO iam_users(id,username,name,password_hash,is_admin,account_status) VALUES ($1,$2,$3,'pending-activation',$4,'pending') ON CONFLICT(username) DO NOTHING RETURNING `+accountColumns, store.UID(), username, name, isAdmin))
	if errors.Is(err, sql.ErrNoRows) {
		return accountCredential{}, &httpx.ReleaseError{Status: 409, Message: "登录名已存在"}
	}
	if err != nil {
		return accountCredential{}, err
	}
	issued, err := IssueAccountCode(ctx, tx, a, "activate")
	if err == nil && isAdmin {
		err = SyncLegacyPlatformAdminBindingTx(ctx, tx, a.ID, true, actor)
	}
	if err == nil {
		err = AccountEvent(ctx, tx, actor, a.ID, "account.create")
	}
	return issued, err
}

func provisionLocalAccountWithPassword(ctx context.Context, tx *sql.Tx, actor, username, name, email, password string, isAdmin, mustChange bool) (accountCredential, error) {
	username = strings.ToLower(strings.TrimSpace(username))
	name = strings.TrimSpace(name)
	email = strings.TrimSpace(email)
	if !usernamePattern.MatchString(username) || !validLabel(name) || username == "demo" {
		return accountCredential{}, &httpx.ReleaseError{Status: 422, Message: "请输入有效的本地账号和姓名"}
	}
	hash, err := iampassword.Hash(password)
	if err != nil {
		return accountCredential{}, err
	}
	a, err := readAccount(tx.QueryRowContext(ctx, `
INSERT INTO iam_users(id,username,name,email,password_hash,is_admin,account_status,password_updated_at,must_change_password)
VALUES ($1,$2,$3,$4,$5,$6,'active',clock_timestamp(),$7)
ON CONFLICT(username) DO NOTHING RETURNING `+accountColumns, store.UID(), username, name, email, hash, isAdmin, mustChange))
	if errors.Is(err, sql.ErrNoRows) {
		return accountCredential{}, &httpx.ReleaseError{Status: 409, Message: "登录名已存在"}
	}
	if err != nil {
		return accountCredential{}, err
	}
	if isAdmin {
		if err = SyncLegacyPlatformAdminBindingTx(ctx, tx, a.ID, true, actor); err != nil {
			return accountCredential{}, err
		}
	}
	if err = AccountEvent(ctx, tx, actor, a.ID, "account.create"); err != nil {
		return accountCredential{}, err
	}
	return accountCredential{Account: a}, nil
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
func (s *Service) modifyNativeAccount(w http.ResponseWriter, r *http.Request, update *accountUpdate) {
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
		var current string
		err = tx.QueryRowContext(ctx, "SELECT password_hash FROM iam_users WHERE id=$1", a.ID).Scan(&current)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		purpose, marker := "reset", "pending-reset"
		if current == "pending-activation" {
			purpose, marker = "activate", "pending-activation"
		} else {
			if err = recordPasswordHistoryTx(ctx, tx, a.ID, current); err != nil {
				httpx.InternalError(w, err)
				return
			}
		}
		a.Status = "pending"
		_, err = tx.ExecContext(ctx, "UPDATE iam_users SET password_hash=$2,account_status='pending',must_change_password=false,locked_until=NULL WHERE id=$1", a.ID, marker)
		if err == nil {
			_, err = tx.ExecContext(ctx, "DELETE FROM iam_sessions WHERE user_id=$1", a.ID)
		}
		if err == nil {
			result, err = IssueAccountCode(ctx, tx, a, purpose)
		}
		action = "credential." + purpose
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
func updateLocalAccount(ctx context.Context, tx *sql.Tx, actor string, a nativeAccount, update *accountUpdate) (nativeAccount, string, error) {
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
		if err == nil {
			_, err = tx.ExecContext(ctx, "DELETE FROM iam_account_credentials WHERE user_id=$1", a.ID)
		}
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
	var in accountUpdate
	if !httpx.Decode(w, r, &in) {
		return
	}
	if in.Name == nil && in.IsAdmin == nil && in.Enabled == nil {
		httpx.Fail(w, 422, "缺少变更字段")
		return
	}
	s.modifyNativeAccount(w, r, &in)
}
func (s *Service) resetNativeAccount(w http.ResponseWriter, r *http.Request) {
	s.modifyNativeAccount(w, r, nil)
}
func (s *Service) activateNativeAccount(w http.ResponseWriter, r *http.Request) {
	var in struct{ Code, Password string }
	if !httpx.DecodeLimit(w, r, &in, 16<<10) {
		return
	}
	if !s.allowPasswordAttempt(r) {
		httpx.Fail(w, 429, "请求过多，请稍后再试")
		return
	}
	if !iampassword.ValidPolicy(in.Password) {
		httpx.Fail(w, 422, "密码须至少 12 位且包含至少三类字符")
		return
	}
	invalid := func() { httpx.Fail(w, 422, "激活码无效或已过期") }
	if len(in.Code) != 64 {
		invalid()
		return
	}
	ctx := r.Context()
	digest := store.TokenDigest(in.Code)
	var id string
	err := s.DB.QueryRowContext(ctx, "SELECT user_id FROM iam_account_credentials WHERE digest=$1 AND expires_at>now()", digest).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		invalid()
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	hash, err := iampassword.Hash(in.Password)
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
	var status string
	err = tx.QueryRowContext(ctx, "SELECT account_status FROM iam_users WHERE id=$1 FOR NO KEY UPDATE", id).Scan(&status)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if status != "pending" {
		invalid()
		return
	}
	var purpose string
	err = tx.QueryRowContext(ctx, "DELETE FROM iam_account_credentials WHERE user_id=$1 AND digest=$2 AND expires_at>clock_timestamp() RETURNING purpose", id, digest).Scan(&purpose)
	if errors.Is(err, sql.ErrNoRows) {
		invalid()
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err = checkPasswordHistoryTx(ctx, tx, id, "", in.Password); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	_, err = tx.ExecContext(ctx, "UPDATE iam_users SET password_hash=$2,account_status='active',password_updated_at=clock_timestamp(),must_change_password=false,locked_until=NULL WHERE id=$1", id, hash)
	if err == nil {
		err = AccountEvent(ctx, tx, id, id, "credential.consume."+purpose)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, map[string]bool{"ok": true})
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
	var in struct{ Current, New string }
	if !httpx.DecodeLimit(w, r, &in, 16<<10) {
		return
	}
	if !iampassword.ValidPolicy(in.New) || in.Current == in.New {
		httpx.Fail(w, 422, "新密码须至少 12 位、包含至少三类字符，且不能与当前密码相同")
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
	_, err = tx.ExecContext(ctx, "UPDATE iam_users SET password_hash=$2, password_updated_at=clock_timestamp(), must_change_password=false WHERE id=$1", actor.ID, next)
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
