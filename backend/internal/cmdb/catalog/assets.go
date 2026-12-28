package catalog

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/envapi"
	"net/http"

	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/iam/token"
	"hiops/internal/store"
)

func CatalogLockKey(app string) string { return "cmdb-catalog:" + app }

func CatalogLock(ctx context.Context, tx *sql.Tx, app string) error {
	_, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext($1))", CatalogLockKey(app))
	return err
}

// LockCatalog 只锁资源目录。发布和主机写入如需锁环境，必须在此之前取得环境锁。
// 等锁后再查环境、成员和登录状态，避免使用排队前的权限。
func LockCatalog(scope envapi.Scope, r *http.Request, tx *sql.Tx, permission string) error {
	if scope.Env == "" || scope.Env == SystemApp {
		return &httpx.ReleaseError{Status: http.StatusNotFound, Message: "环境不可用"}
	}
	ctx, actor := r.Context(), scope.Actor
	if err := CatalogLock(ctx, tx, scope.Env); err != nil {
		return err
	}
	var admin bool
	err := tx.QueryRowContext(ctx, `SELECT u.is_admin FROM iam_users u JOIN env_environments e ON e.id=$1
 JOIN env_storages s ON s.environment_id=e.id AND s.namespace=current_schema()
 WHERE u.id=$2 AND u.account_status='active' AND e.deleted_at IS NULL
 FOR SHARE OF u,e,s`, scope.Env, actor.ID).Scan(&admin)
	if errors.Is(err, sql.ErrNoRows) {
		return &httpx.ReleaseError{Status: 403, Message: "当前环境或账号不可用"}
	}
	if err != nil {
		return err
	}
	if !admin {
		var level string
		err = tx.QueryRowContext(ctx, `SELECT level FROM iam_memberships WHERE environment_id=$1 AND user_id=$2 FOR SHARE`, scope.Env, actor.ID).Scan(&level)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		member, valid := perm.ParseMemberLevel(level)
		required, known := perm.LevelOf(permission)
		if !known || !perm.Decide(false, member, valid, required) {
			return &httpx.ReleaseError{Status: http.StatusForbidden, Message: "当前成员无权执行此操作"}
		}
	}
	var ok bool
	if raw, bearer := token.IsIAMBearerToken(r.Header.Get("Authorization")); bearer {
		err = tx.QueryRowContext(ctx, `SELECT true FROM iam_tokens WHERE owner_type='user' AND owner_id=$1 AND token_hash=$2
 AND revoked_at IS NULL AND expires_at>clock_timestamp() FOR SHARE`, actor.ID, store.TokenDigest(raw)).Scan(&ok)
	} else if cookie, e := r.Cookie(httpx.SessionCookieName); e == nil && actor.SubjectType != store.SubjectTypePersonalToken {
		err = tx.QueryRowContext(ctx, `SELECT true FROM iam_sessions WHERE user_id=$1 AND token_hash=$2
 AND expires_at>clock_timestamp() AND last_seen_at>clock_timestamp()-(coalesce(
 (SELECT idle_timeout_minutes FROM iam_auth_settings WHERE id='default'),30)*interval '1 minute') FOR SHARE`, actor.ID, store.TokenDigest(cookie.Value)).Scan(&ok)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if !ok {
		return &httpx.ReleaseError{Status: 401, Message: "认证已失效，请重新登录"}
	}
	return nil
}

func AssetChanges(d Doc, actor string, created bool) {
	d["last_updated_by"], d["last_updated_date"] = actor, Stamp()
	if created {
		d["created_by"], d["created_date"] = actor, d["last_updated_date"]
	}
}
