package token

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"

	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

type Actor = httpx.Actor

type Service struct {
	DB                   *sql.DB
	Routes               *httpx.RouteRegistry
	LegacyAPIV1Prefix    string
	ActiveLocalAccount   string
	LegacyProject        func() string
	ActorAuth            func(w http.ResponseWriter, r *http.Request) (httpx.Actor, bool)
	EffectivePermissions func(ctx context.Context, userID, envID string) ([]string, []string, error)
}

func (s Service) registerDeclared(m *http.ServeMux, spec httpx.RouteSpec, h http.HandlerFunc) {
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, spec, h)
}
func (s Service) actor(w http.ResponseWriter, r *http.Request) (Actor, bool) {
	return s.ActorAuth(w, r)
}
func uid() string                                      { return store.UID() }
func tokenDigest(raw string) string                    { return store.TokenDigest(raw) }
func writeJSON(w http.ResponseWriter, code int, v any) { httpx.WriteJSON(w, code, v) }
func fail(w http.ResponseWriter, code int, msg string) { httpx.Fail(w, code, msg) }
func internalError(w http.ResponseWriter, err error)   { httpx.InternalError(w, err) }
func decodeLimit(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	return httpx.DecodeLimit(w, r, v, limit)
}
func audit(ctx context.Context, tx *sql.Tx, project, actor, action, target string) error {
	return auditpkg.Record(ctx, tx, project, actor, action, target)
}
func validLabel(v string) bool { return strings.TrimSpace(v) != "" && len(v) <= 150 }
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err == nil && host != "" {
		return host
	}
	return strings.TrimSpace(r.RemoteAddr)
}

type TokenCreateInput = IAMTokenCreateRequest
type BearerTokenIdentity = bearerTokenIdentity

func ParseTokenExpiry(in TokenCreateInput, now time.Time) (time.Time, string) {
	return parseTokenExpiry(in, now)
}
func GenerateOpaqueToken(prefix string) (string, string, string, error) {
	return generateOpaqueToken(prefix)
}

const (
	PATTokenPrefix            = "hiops_pat_"
	ServiceAccountTokenPrefix = "hiops_sa_"
	maxTokenLifetimeDays      = 365
)

// TokensSchema defines service accounts and personal/service-account access tokens (Migration v107, 方案 7.4/7.7).
const TokensSchema = `
CREATE TABLE IF NOT EXISTS iam_service_accounts(
 id text PRIMARY KEY,
 name text NOT NULL UNIQUE,
 description text NOT NULL DEFAULT '',
 enabled boolean NOT NULL DEFAULT true,
 created_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS iam_tokens(
 id text PRIMARY KEY,
 name text NOT NULL,
 owner_type text NOT NULL CHECK (owner_type IN ('user','service_account')),
 owner_id text NOT NULL,
 token_prefix text NOT NULL,
 token_hash text NOT NULL UNIQUE,
 scope_envs jsonb NOT NULL DEFAULT '[]'::jsonb,
 scope_permissions jsonb NOT NULL DEFAULT '[]'::jsonb,
 expires_at timestamptz NOT NULL,
 last_used_at timestamptz,
 last_used_ip text NOT NULL DEFAULT '',
 revoked_at timestamptz,
 revoked_by text NOT NULL DEFAULT '',
 created_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS iam_tokens_owner ON iam_tokens(owner_type, owner_id, created_at DESC);
`

type ServiceAccountView struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Enabled     bool      `json:"enabled"`
	CreatedBy   string    `json:"createdBy,omitempty"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

type TokenView struct {
	ID               string     `json:"id"`
	Name             string     `json:"name"`
	OwnerType        string     `json:"ownerType"`
	OwnerID          string     `json:"ownerId"`
	TokenPrefix      string     `json:"tokenPrefix"`
	ScopeEnvs        []string   `json:"scopeEnvs"`
	ScopePermissions []string   `json:"scopePermissions"`
	ExpiresAt        time.Time  `json:"expiresAt"`
	LastUsedAt       *time.Time `json:"lastUsedAt,omitempty"`
	LastUsedIP       string     `json:"lastUsedIp,omitempty"`
	RevokedAt        *time.Time `json:"revokedAt,omitempty"`
	RevokedBy        string     `json:"revokedBy,omitempty"`
	CreatedBy        string     `json:"createdBy,omitempty"`
	CreatedAt        time.Time  `json:"createdAt"`
}

type TokenCreateResponse struct {
	Token string    `json:"token"`
	Item  TokenView `json:"item"`
}

type bearerTokenIdentity struct {
	TokenID    string
	OwnerType  string
	OwnerID    string
	ScopeEnvs  []string
	ScopePerms []string
	Actor      Actor
}

// IsIAMBearerToken reports whether the raw Authorization header carries a platform PAT or service-account token.
func IsIAMBearerToken(authHeader string) (string, bool) {
	trimmed := strings.TrimSpace(authHeader)
	if !strings.HasPrefix(trimmed, "Bearer ") {
		return "", false
	}
	raw := strings.TrimSpace(strings.TrimPrefix(trimmed, "Bearer "))
	if strings.HasPrefix(raw, PATTokenPrefix) || strings.HasPrefix(raw, ServiceAccountTokenPrefix) {
		return raw, true
	}
	return "", false
}

func generateOpaqueToken(prefix string) (raw string, shownPrefix string, digest string, err error) {
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", "", "", err
	}
	raw = prefix + hex.EncodeToString(b[:])
	shownPrefix = raw[:len(prefix)+8]
	digest = tokenDigest(raw)
	return raw, shownPrefix, digest, nil
}

func (s Service) AuthenticateBearerToken(r *http.Request) (*bearerTokenIdentity, error) {
	raw, ok := IsIAMBearerToken(r.Header.Get("Authorization"))
	if !ok {
		return nil, http.ErrNoCookie
	}
	ctx := r.Context()
	var id, ownerType, ownerID, lastIP string
	var envsRaw, permsRaw []byte
	var lastUsed sql.NullTime
	err := s.DB.QueryRowContext(ctx, `
SELECT id, owner_type, owner_id, scope_envs, scope_permissions, last_used_at, last_used_ip
FROM iam_tokens
WHERE token_hash=$1 AND revoked_at IS NULL AND expires_at > clock_timestamp()`, tokenDigest(raw)).
		Scan(&id, &ownerType, &ownerID, &envsRaw, &permsRaw, &lastUsed, &lastIP)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, sql.ErrNoRows
	}
	if err != nil {
		return nil, err
	}

	var scopeEnvs, scopePerms []string
	_ = json.Unmarshal(envsRaw, &scopeEnvs)
	_ = json.Unmarshal(permsRaw, &scopePerms)

	var actor Actor
	switch ownerType {
	case perm.SubjectUser:
		err = s.DB.QueryRowContext(ctx, `SELECT u.id, u.name, u.username, u.is_admin FROM iam_users u WHERE u.id=$1 AND `+s.ActiveLocalAccount, ownerID).
			Scan(&actor.ID, &actor.Name, &actor.Username, &actor.IsAdmin)
		if err != nil {
			return nil, sql.ErrNoRows
		}
	case perm.SubjectServiceAccount:
		// 任务书 2.2 / Z3：服务账号本轮停用隐藏，其令牌不再放行。
		return nil, sql.ErrNoRows
	default:
		return nil, sql.ErrNoRows
	}

	// Track last_used_at / last_used_ip and audit first use & anomalous IP change (方案 7.4/7.6).
	ip := clientIP(r)
	if !lastUsed.Valid || lastIP != ip || time.Since(lastUsed.Time) >= time.Minute {
		_, _ = s.DB.ExecContext(ctx, `UPDATE iam_tokens SET last_used_at=clock_timestamp(), last_used_ip=$2 WHERE id=$1`, id, ip)
	}
	if !lastUsed.Valid {
		_ = auditpkg.RecordEnvSimple(ctx, s.DB, s.LegacyProject(), actor.ID, "iam.token.first_use", id+"@"+ip)
	} else if lastIP != "" && ip != "" && lastIP != ip {
		_ = auditpkg.RecordEnvSimple(ctx, s.DB, s.LegacyProject(), actor.ID, "iam.token.source_change", id+":"+lastIP+"->"+ip)
	}

	return &bearerTokenIdentity{
		TokenID:    id,
		OwnerType:  ownerType,
		OwnerID:    ownerID,
		ScopeEnvs:  scopeEnvs,
		ScopePerms: scopePerms,
		Actor:      actor,
	}, nil
}

// RegisterTokens mounts PAT and platform token administration endpoints (Z7: service accounts hidden / 404).
func (s Service) RegisterTokens(m *http.ServeMux) {
	// Personal access tokens (PAT)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/me/tokens", Scope: httpx.ScopeAuthenticated, Summary: "查询当前用户的个人访问令牌列表"}, s.handleListMyTokens)
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: "/me/tokens", Scope: httpx.ScopeAuthenticated, Summary: "创建当前用户的个人访问令牌", Request: IAMTokenCreateRequest{}}, s.handleCreateMyToken)
	s.registerDeclared(m, httpx.RouteSpec{Method: "DELETE", Pattern: "/me/tokens/{token}", Scope: httpx.ScopeAuthenticated, Summary: "吊销当前用户的指定个人访问令牌"}, s.handleRevokeMyToken)

	// Platform token administration
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/system/tokens", Permission: perm.PermSystemUserRead, Scope: httpx.ScopePlatform, Summary: "查询全平台访问令牌列表"}, s.handleListAllTokens)
	s.registerDeclared(m, httpx.RouteSpec{Method: "DELETE", Pattern: "/system/tokens/{token}", Permission: perm.PermSystemUserWrite, Scope: httpx.ScopePlatform, Summary: "管理员吊销指定访问令牌"}, s.handleAdminRevokeToken)
}

// IAMTokenCreateRequest is the request payload for POST /api/v1/me/tokens.
type IAMTokenCreateRequest struct {
	Name             string   `json:"name" label:"令牌名称" required:"true" minLength:"1" maxLength:"150"`
	ExpiresInDays    int      `json:"expiresInDays,omitempty" label:"有效天数" minimum:"1" maximum:"365"`
	ExpiresAt        string   `json:"expiresAt,omitempty" label:"过期时间（RFC3339）"`
	ScopeEnvs        []string `json:"scopeEnvs,omitempty" label:"限定环境列表"`
	ScopePermissions []string `json:"scopePermissions,omitempty" label:"限定权限列表"`
}

func parseTokenExpiry(in IAMTokenCreateRequest, now time.Time) (time.Time, string) {
	maxExpiry := now.Add(time.Duration(maxTokenLifetimeDays) * 24 * time.Hour)
	if strings.TrimSpace(in.ExpiresAt) != "" {
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(in.ExpiresAt))
		if err != nil {
			return time.Time{}, "有效期时间格式无效（需 RFC3339）"
		}
		if !t.After(now) {
			return time.Time{}, "令牌有效期必须晚于当前时间"
		}
		if t.After(maxExpiry.Add(time.Minute)) {
			return time.Time{}, "令牌有效期最长不能超过 1 年（365 天）"
		}
		return t, ""
	}
	if in.ExpiresInDays <= 0 {
		return time.Time{}, "令牌有效期为必填项（1 至 365 天）"
	}
	if in.ExpiresInDays > maxTokenLifetimeDays {
		return time.Time{}, "令牌有效期最长不能超过 1 年（365 天）"
	}
	return now.Add(time.Duration(in.ExpiresInDays) * 24 * time.Hour), ""
}

func (s Service) handleListMyTokens(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	if strings.HasPrefix(actor.Username, "sa:") {
		fail(w, http.StatusForbidden, "服务账号不能访问个人令牌接口")
		return
	}
	s.writeTokenList(w, r, perm.SubjectUser, actor.ID)
}

func (s Service) handleCreateMyToken(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	if actor.SubjectType == store.SubjectTypePersonalToken {
		fail(w, http.StatusForbidden, "个人访问令牌不能创建或吊销访问令牌，请使用浏览器登录会话操作")
		return
	}
	if strings.HasPrefix(actor.Username, "sa:") {
		fail(w, http.StatusForbidden, "服务账号不能创建个人访问令牌")
		return
	}
	var in IAMTokenCreateRequest
	if !decodeLimit(w, r, &in, 32<<10) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	var fe httpx.FieldErrors
	if !validLabel(in.Name) {
		fe.Add("name", "令牌名称无效")
	}
	expiresAt, errMsg := parseTokenExpiry(in, time.Now())
	if errMsg != "" {
		if strings.TrimSpace(in.ExpiresAt) != "" {
			fe.Add("expiresAt", errMsg)
		} else {
			fe.Add("expiresInDays", errMsg)
		}
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	// 任务书 2.2 / Z3：个人令牌继承本人权限，不再单独收窄环境或权限范围。
	resp, err := s.insertToken(r.Context(), actor.ID, perm.SubjectUser, actor.ID, PATTokenPrefix, in.Name, []string{}, []string{}, expiresAt)
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (s Service) handleRevokeMyToken(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	if actor.SubjectType == store.SubjectTypePersonalToken {
		fail(w, http.StatusForbidden, "个人访问令牌不能创建或吊销访问令牌，请使用浏览器登录会话操作")
		return
	}
	tokID := strings.TrimSpace(r.PathValue("token"))
	s.revokeToken(w, r, actor.ID, tokID, perm.SubjectUser, actor.ID)
}

func (s Service) handleListAllTokens(w http.ResponseWriter, r *http.Request) {
	s.writeTokenList(w, r, strings.TrimSpace(r.URL.Query().Get("ownerType")), strings.TrimSpace(r.URL.Query().Get("ownerId")))
}

func (s Service) handleAdminRevokeToken(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	tokID := strings.TrimSpace(r.PathValue("token"))
	s.revokeToken(w, r, actor.ID, tokID, "", "")
}

func (s Service) insertToken(ctx context.Context, actorID, ownerType, ownerID, prefix, name string, envs, perms []string, expiresAt time.Time) (TokenCreateResponse, error) {
	raw, shownPrefix, digest, err := generateOpaqueToken(prefix)
	if err != nil {
		return TokenCreateResponse{}, err
	}
	envsJSON, _ := json.Marshal(envs)
	permsJSON, _ := json.Marshal(perms)
	id := "tok-" + uid()[:16]
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return TokenCreateResponse{}, err
	}
	defer tx.Rollback()
	var createdAt time.Time
	err = tx.QueryRowContext(ctx, `
INSERT INTO iam_tokens(id,name,owner_type,owner_id,token_prefix,token_hash,scope_envs,scope_permissions,expires_at,created_by)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING created_at`,
		id, name, ownerType, ownerID, shownPrefix, digest, envsJSON, permsJSON, expiresAt, actorID).Scan(&createdAt)
	if err != nil {
		return TokenCreateResponse{}, err
	}
	if err := audit(ctx, tx, s.LegacyProject(), actorID, "iam.token.create", id+":"+ownerType+":"+ownerID); err != nil {
		return TokenCreateResponse{}, err
	}
	if err := tx.Commit(); err != nil {
		return TokenCreateResponse{}, err
	}
	return TokenCreateResponse{
		Token: raw,
		Item: TokenView{
			ID: id, Name: name, OwnerType: ownerType, OwnerID: ownerID, TokenPrefix: shownPrefix,
			ScopeEnvs: envs, ScopePermissions: perms, ExpiresAt: expiresAt, CreatedBy: actorID, CreatedAt: createdAt,
		},
	}, nil
}

func (s Service) writeTokenList(w http.ResponseWriter, r *http.Request, ownerType, ownerID string) {
	rows, err := s.DB.QueryContext(r.Context(), `
SELECT id, name, owner_type, owner_id, token_prefix, scope_envs, scope_permissions,
 expires_at, last_used_at, last_used_ip, revoked_at, revoked_by, created_by, created_at
FROM iam_tokens
WHERE ($1='' OR owner_type=$1) AND ($2='' OR owner_id=$2)
ORDER BY created_at DESC, id`, ownerType, ownerID)
	if err != nil {
		internalError(w, err)
		return
	}
	defer rows.Close()
	out := []TokenView{}
	for rows.Next() {
		var v TokenView
		var envsRaw, permsRaw []byte
		var lastUsed, revokedAt sql.NullTime
		if err := rows.Scan(&v.ID, &v.Name, &v.OwnerType, &v.OwnerID, &v.TokenPrefix,
			&envsRaw, &permsRaw, &v.ExpiresAt, &lastUsed, &v.LastUsedIP, &revokedAt, &v.RevokedBy, &v.CreatedBy, &v.CreatedAt); err != nil {
			internalError(w, err)
			return
		}
		v.ScopeEnvs = []string{}
		_ = json.Unmarshal(envsRaw, &v.ScopeEnvs)
		v.ScopePermissions = []string{}
		_ = json.Unmarshal(permsRaw, &v.ScopePermissions)
		if lastUsed.Valid {
			t := lastUsed.Time
			v.LastUsedAt = &t
		}
		if revokedAt.Valid {
			t := revokedAt.Time
			v.RevokedAt = &t
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s Service) revokeToken(w http.ResponseWriter, r *http.Request, actorID, tokID, ownerType, ownerID string) {
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		internalError(w, err)
		return
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(r.Context(), `
UPDATE iam_tokens SET revoked_at=clock_timestamp(), revoked_by=$2
WHERE id=$1 AND revoked_at IS NULL AND ($3='' OR owner_type=$3) AND ($4='' OR owner_id=$4)`,
		tokID, actorID, ownerType, ownerID)
	if err != nil {
		internalError(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		fail(w, http.StatusNotFound, "访问令牌不存在或已吊销")
		return
	}
	if err := audit(r.Context(), tx, s.LegacyProject(), actorID, "iam.token.revoke", tokID); err != nil {
		internalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"revoked": true})
}

// MigratedConfigClientToken describes one legacy config-read key migrated to a service account token (方案 7.4/7.8).
type MigratedConfigClientToken struct {
	LegacyUserID     string    `json:"legacyUserId"`
	ServiceAccountID string    `json:"serviceAccountId"`
	TokenID          string    `json:"tokenId"`
	Token            string    `json:"token"`
	ExpiresAt        time.Time `json:"expiresAt"`
}

// MigrateConfigClientKeysToServiceAccountsTx converts legacy per-user config-read client secrets
// (legacy_config_client) into service accounts bound with config.file:read and 1-year service account tokens.
func MigrateConfigClientKeysToServiceAccountsTx(ctx context.Context, tx *sql.Tx, envID, actor string) ([]MigratedConfigClientToken, error) {
	clientTable := "config_client_keys"
	creditTable := "config_client_credits"
	var hasClient, hasLegacyClient, hasSA bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('config_client_keys') IS NOT NULL, to_regclass($1) IS NOT NULL, to_regclass('iam_service_accounts') IS NOT NULL`, store.LegacyTablePrefix+"config_client").
		Scan(&hasClient, &hasLegacyClient, &hasSA); err != nil || !hasSA {
		return nil, err
	}
	if !hasClient && hasLegacyClient {
		clientTable = store.LegacyTablePrefix + "config_client"
		creditTable = store.LegacyTablePrefix + "config_credit"
		hasClient = true
	}
	if !hasClient {
		return nil, nil
	}

	rows, err := tx.QueryContext(ctx, `SELECT user_id FROM `+clientTable+` ORDER BY user_id`)
	if err != nil {
		return nil, err
	}
	var userIDs []string
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			rows.Close()
			return nil, err
		}
		userIDs = append(userIDs, u)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if len(userIDs) == 0 {
		return nil, nil
	}

	// Ensure a minimal environment role with ONLY config.file:read exists.
	const roleID = "role-config-file-reader"
	const roleCode = "config_file_reader"
	if _, err := tx.ExecContext(ctx, `
INSERT INTO iam_roles(id,code,name,scope_type,builtin,description,created_by,updated_by)
VALUES($1,$2,'配置文件读取服务','environment',false,'由原配置读取密钥迁移生成的最小只读角色',$3,$3)
ON CONFLICT(code) DO NOTHING`, roleID, roleCode, actor); err != nil {
		return nil, err
	}
	var resolvedRoleID string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM iam_roles WHERE code=$1`, roleCode).Scan(&resolvedRoleID); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO iam_role_permissions(role_id,permission) VALUES($1,$2) ON CONFLICT DO NOTHING`,
		resolvedRoleID, perm.PermConfigFileRead); err != nil {
		return nil, err
	}

	out := make([]MigratedConfigClientToken, 0, len(userIDs))
	expiresAt := time.Now().Add(time.Duration(maxTokenLifetimeDays) * 24 * time.Hour)
	envsJSON, _ := json.Marshal([]string{envID})
	permsJSON, _ := json.Marshal([]string{perm.PermConfigFileRead})

	for _, uID := range userIDs {
		saID := "sa-cfg-" + tokenDigest(envID + ":" + uID)[:16]
		saName := "config-reader-" + uID
		if _, err := tx.ExecContext(ctx, `
INSERT INTO iam_service_accounts(id,name,description,enabled,created_by,updated_by)
VALUES($1,$2,$3,true,$4,$4)
ON CONFLICT(id) DO UPDATE SET enabled=true, updated_by=EXCLUDED.updated_by, updated_at=now()`,
			saID, saName, "由原配置读取密钥迁移的服务账号（用户 "+uID+"）", actor); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO iam_bindings(id,subject_type,subject_id,role_id,scope_type,scope_env_id,scope_id,created_by)
VALUES($1,'service_account',$2,$3,'environment',$4,'',$5)
ON CONFLICT(subject_type,subject_id,role_id,scope_type,scope_env_id,scope_id) DO NOTHING`,
			"bind-sa-"+uid()[:12], saID, resolvedRoleID, envID, actor); err != nil {
			return nil, err
		}
		raw, shownPrefix, digest, err := generateOpaqueToken(ServiceAccountTokenPrefix)
		if err != nil {
			return nil, err
		}
		tokID := "tok-cfg-" + uid()[:12]
		if _, err := tx.ExecContext(ctx, `
INSERT INTO iam_tokens(id,name,owner_type,owner_id,token_prefix,token_hash,scope_envs,scope_permissions,expires_at,created_by)
VALUES($1,$2,'service_account',$3,$4,$5,$6,$7,$8,$9)`,
			tokID, "迁移配置读取令牌", saID, shownPrefix, digest, envsJSON, permsJSON, expiresAt, actor); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+clientTable+` WHERE user_id=$1`, uID); err != nil {
			return nil, err
		}
		var hasCredit bool
		if err := tx.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, creditTable).Scan(&hasCredit); err == nil && hasCredit {
			_, _ = tx.ExecContext(ctx, `DELETE FROM `+creditTable+` WHERE user_id=$1`, uID)
		}
		out = append(out, MigratedConfigClientToken{
			LegacyUserID:     uID,
			ServiceAccountID: saID,
			TokenID:          tokID,
			Token:            raw,
			ExpiresAt:        expiresAt,
		})
	}
	return out, nil
}
