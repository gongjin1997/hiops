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
	"slices"
	"strings"
	"time"

	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

type (
	Actor        = httpx.Actor
	releaseError = httpx.ReleaseError
)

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
func changeHTTP(w http.ResponseWriter, err error)     { httpx.ChangeHTTP(w, err) }
func inventoryError(w http.ResponseWriter, err error) { httpx.InventoryError(w, err) }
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

type TokenCreateInput = tokenCreateInput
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
		var saName string
		err = s.DB.QueryRowContext(ctx, `SELECT id, name FROM iam_service_accounts WHERE id=$1 AND enabled=true`, ownerID).
			Scan(&actor.ID, &saName)
		if err != nil {
			return nil, sql.ErrNoRows
		}
		actor.Name = saName
		actor.Username = "sa:" + saName
		actor.IsAdmin = false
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

// RegisterTokens mounts PAT and Service Account management endpoints (方案 7.4/7.9).
func (s Service) RegisterTokens(m *http.ServeMux) {
	// Personal access tokens (PAT)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/me/tokens", Scope: httpx.ScopeAuthenticated}, s.handleListMyTokens)
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: "/me/tokens", Scope: httpx.ScopeAuthenticated}, s.handleCreateMyToken)
	s.registerDeclared(m, httpx.RouteSpec{Method: "DELETE", Pattern: "/me/tokens/{token}", Scope: httpx.ScopeAuthenticated}, s.handleRevokeMyToken)

	// Service accounts
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/system/service-accounts", Permission: perm.PermSystemUserRead, AnyOf: []string{perm.PermSystemServiceAcctWrite}, Scope: httpx.ScopePlatform}, s.handleListServiceAccounts)
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: "/system/service-accounts", Permission: perm.PermSystemServiceAcctWrite, Scope: httpx.ScopePlatform}, s.handleCreateServiceAccount)
	s.registerDeclared(m, httpx.RouteSpec{Method: "PATCH", Pattern: "/system/service-accounts/{account}", Permission: perm.PermSystemServiceAcctWrite, Scope: httpx.ScopePlatform}, s.handleUpdateServiceAccount)
	s.registerDeclared(m, httpx.RouteSpec{Method: "DELETE", Pattern: "/system/service-accounts/{account}", Permission: perm.PermSystemServiceAcctWrite, Scope: httpx.ScopePlatform}, s.handleDeleteServiceAccount)

	// Service account tokens & platform token administration
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/system/service-accounts/{account}/tokens", Permission: perm.PermSystemUserRead, AnyOf: []string{perm.PermSystemServiceAcctWrite}, Scope: httpx.ScopePlatform}, s.handleListServiceAccountTokens)
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: "/system/service-accounts/{account}/tokens", Permission: perm.PermSystemServiceAcctWrite, Scope: httpx.ScopePlatform}, s.handleCreateServiceAccountToken)
	s.registerDeclared(m, httpx.RouteSpec{Method: "DELETE", Pattern: "/system/service-accounts/{account}/tokens/{token}", Permission: perm.PermSystemServiceAcctWrite, Scope: httpx.ScopePlatform}, s.handleRevokeServiceAccountToken)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/system/tokens", Permission: perm.PermSystemUserRead, AnyOf: []string{perm.PermSystemServiceAcctWrite}, Scope: httpx.ScopePlatform}, s.handleListAllTokens)
	s.registerDeclared(m, httpx.RouteSpec{Method: "DELETE", Pattern: "/system/tokens/{token}", Permission: perm.PermSystemServiceAcctWrite, Scope: httpx.ScopePlatform}, s.handleAdminRevokeToken)
}

type tokenCreateInput struct {
	Name             string   `json:"name"`
	ExpiresInDays    int      `json:"expiresInDays"`
	ExpiresAt        string   `json:"expiresAt"`
	ScopeEnvs        []string `json:"scopeEnvs"`
	ScopePermissions []string `json:"scopePermissions"`
}

func parseTokenExpiry(in tokenCreateInput, now time.Time) (time.Time, string) {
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

func normalizeTokenScopes(envs, perms []string) ([]string, []string, string) {
	cleanEnvs := []string{}
	for _, e := range envs {
		e = strings.TrimSpace(e)
		if e != "" && !slices.Contains(cleanEnvs, e) {
			cleanEnvs = append(cleanEnvs, e)
		}
	}
	cleanPerms := []string{}
	for _, p := range perms {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if !perm.ValidPermission(p) {
			return nil, nil, "包含未定义的权限项: " + p
		}
		if !slices.Contains(cleanPerms, p) {
			cleanPerms = append(cleanPerms, p)
		}
	}
	slices.Sort(cleanEnvs)
	slices.Sort(cleanPerms)
	return cleanEnvs, cleanPerms, ""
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
	if strings.HasPrefix(actor.Username, "sa:") {
		fail(w, http.StatusForbidden, "服务账号不能创建个人访问令牌")
		return
	}
	var in tokenCreateInput
	if !decodeLimit(w, r, &in, 32<<10) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if !validLabel(in.Name) {
		fail(w, http.StatusUnprocessableEntity, "令牌名称无效")
		return
	}
	expiresAt, errMsg := parseTokenExpiry(in, time.Now())
	if errMsg != "" {
		fail(w, http.StatusUnprocessableEntity, errMsg)
		return
	}
	cleanEnvs, cleanPerms, scopeErr := normalizeTokenScopes(in.ScopeEnvs, in.ScopePermissions)
	if scopeErr != "" {
		fail(w, http.StatusUnprocessableEntity, scopeErr)
		return
	}
	// Verify PAT requested permissions do not exceed the owner's current effective permissions (方案 7.4).
	if len(cleanPerms) > 0 {
		if err := s.validatePATPermissionsWithinOwner(r.Context(), actor.ID, cleanEnvs, cleanPerms); err != nil {
			changeHTTP(w, err)
			return
		}
	}
	resp, err := s.insertToken(r.Context(), actor.ID, perm.SubjectUser, actor.ID, PATTokenPrefix, in.Name, cleanEnvs, cleanPerms, expiresAt)
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (s Service) validatePATPermissionsWithinOwner(ctx context.Context, userID string, envs, perms []string) error {
	pPerms, _, err := s.EffectivePermissions(ctx, userID, "")
	if err != nil {
		return err
	}
	pSet := map[string]bool{}
	for _, p := range pPerms {
		pSet[p] = true
	}
	// Build union of owner's effective environment permissions across target envs (or all bound envs if envs is empty).
	envPool := envs
	if len(envPool) == 0 {
		rows, err := s.DB.QueryContext(ctx, `
SELECT DISTINCT env_id FROM (
 SELECT project_id AS env_id FROM iam_memberships WHERE user_id=$1
 UNION
 SELECT scope_env_id AS env_id FROM iam_bindings
 WHERE scope_env_id<>'' AND ((subject_type='user' AND subject_id=$1)
   OR (subject_type='group' AND subject_id IN (SELECT group_id FROM iam_group_members WHERE user_id=$1)))
) t`, userID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			if id != "" {
				envPool = append(envPool, id)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
	}
	eSet := map[string]bool{}
	for _, envID := range envPool {
		_, ep, err := s.EffectivePermissions(ctx, userID, envID)
		if err != nil {
			return err
		}
		for _, p := range ep {
			eSet[p] = true
		}
	}
	for _, want := range perms {
		def, ok := perm.LookupPermission(want)
		if !ok {
			return &releaseError{Status: http.StatusUnprocessableEntity, Message: "未知权限项: " + want}
		}
		if def.ScopeType == perm.ScopePlatform {
			if !pSet[want] {
				return &releaseError{Status: http.StatusForbidden, Message: "个人访问令牌权限不能超过本人权限: " + want}
			}
		} else {
			if !eSet[want] {
				return &releaseError{Status: http.StatusForbidden, Message: "个人访问令牌权限不能超过本人权限: " + want}
			}
		}
	}
	return nil
}

func (s Service) handleRevokeMyToken(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	tokID := strings.TrimSpace(r.PathValue("token"))
	s.revokeToken(w, r, actor.ID, tokID, perm.SubjectUser, actor.ID)
}

func (s Service) handleListServiceAccounts(w http.ResponseWriter, r *http.Request) {
	rows, err := s.DB.QueryContext(r.Context(), `
SELECT id, name, description, enabled, created_by, created_at, updated_at
FROM iam_service_accounts ORDER BY name`)
	if err != nil {
		internalError(w, err)
		return
	}
	defer rows.Close()
	out := []ServiceAccountView{}
	for rows.Next() {
		var v ServiceAccountView
		if err := rows.Scan(&v.ID, &v.Name, &v.Description, &v.Enabled, &v.CreatedBy, &v.CreatedAt, &v.UpdatedAt); err != nil {
			internalError(w, err)
			return
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s Service) handleCreateServiceAccount(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	var in struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if !decodeLimit(w, r, &in, 16<<10) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if !validLabel(in.Name) {
		fail(w, http.StatusUnprocessableEntity, "服务账号名称无效")
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		internalError(w, err)
		return
	}
	defer tx.Rollback()
	id := "sa-" + uid()[:16]
	var createdAt, updatedAt time.Time
	err = tx.QueryRowContext(r.Context(), `
INSERT INTO iam_service_accounts(id,name,description,enabled,created_by,updated_by)
VALUES($1,$2,$3,true,$4,$4) RETURNING created_at, updated_at`,
		id, in.Name, strings.TrimSpace(in.Description), actor.ID).Scan(&createdAt, &updatedAt)
	if err != nil {
		inventoryError(w, err)
		return
	}
	if err := audit(r.Context(), tx, s.LegacyProject(), actor.ID, "iam.service_account.create", id+":"+in.Name); err != nil {
		internalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, ServiceAccountView{
		ID: id, Name: in.Name, Description: strings.TrimSpace(in.Description),
		Enabled: true, CreatedBy: actor.ID, CreatedAt: createdAt, UpdatedAt: updatedAt,
	})
}

func (s Service) handleUpdateServiceAccount(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	saID := strings.TrimSpace(r.PathValue("account"))
	var in struct {
		Name        *string `json:"name"`
		Description *string `json:"description"`
		Enabled     *bool   `json:"enabled"`
	}
	if !decodeLimit(w, r, &in, 16<<10) {
		return
	}
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		internalError(w, err)
		return
	}
	defer tx.Rollback()
	var cur ServiceAccountView
	err = tx.QueryRowContext(r.Context(), `
SELECT id,name,description,enabled,created_by,created_at,updated_at
FROM iam_service_accounts WHERE id=$1 FOR NO KEY UPDATE`, saID).
		Scan(&cur.ID, &cur.Name, &cur.Description, &cur.Enabled, &cur.CreatedBy, &cur.CreatedAt, &cur.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusNotFound, "服务账号不存在")
		return
	}
	if err != nil {
		internalError(w, err)
		return
	}
	if in.Name != nil {
		n := strings.TrimSpace(*in.Name)
		if !validLabel(n) {
			fail(w, http.StatusUnprocessableEntity, "服务账号名称无效")
			return
		}
		cur.Name = n
	}
	if in.Description != nil {
		cur.Description = strings.TrimSpace(*in.Description)
	}
	if in.Enabled != nil {
		cur.Enabled = *in.Enabled
	}
	if err := tx.QueryRowContext(r.Context(), `
UPDATE iam_service_accounts SET name=$2, description=$3, enabled=$4, updated_by=$5, updated_at=now()
WHERE id=$1 RETURNING updated_at`, cur.ID, cur.Name, cur.Description, cur.Enabled, actor.ID).Scan(&cur.UpdatedAt); err != nil {
		inventoryError(w, err)
		return
	}
	if err := audit(r.Context(), tx, s.LegacyProject(), actor.ID, "iam.service_account.update", cur.ID); err != nil {
		internalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, cur)
}

func (s Service) handleDeleteServiceAccount(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	saID := strings.TrimSpace(r.PathValue("account"))
	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		internalError(w, err)
		return
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(r.Context(), `DELETE FROM iam_service_accounts WHERE id=$1`, saID)
	if err != nil {
		internalError(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		fail(w, http.StatusNotFound, "服务账号不存在")
		return
	}
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM iam_tokens WHERE owner_type='service_account' AND owner_id=$1`, saID); err != nil {
		internalError(w, err)
		return
	}
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM iam_bindings WHERE subject_type='service_account' AND subject_id=$1`, saID); err != nil {
		internalError(w, err)
		return
	}
	if err := audit(r.Context(), tx, s.LegacyProject(), actor.ID, "iam.service_account.delete", saID); err != nil {
		internalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s Service) handleListServiceAccountTokens(w http.ResponseWriter, r *http.Request) {
	saID := strings.TrimSpace(r.PathValue("account"))
	s.writeTokenList(w, r, perm.SubjectServiceAccount, saID)
}

func (s Service) handleCreateServiceAccountToken(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	saID := strings.TrimSpace(r.PathValue("account"))
	var enabled bool
	err := s.DB.QueryRowContext(r.Context(), `SELECT enabled FROM iam_service_accounts WHERE id=$1`, saID).Scan(&enabled)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, http.StatusNotFound, "服务账号不存在")
		return
	}
	if err != nil {
		internalError(w, err)
		return
	}
	if !enabled {
		fail(w, http.StatusConflict, "已停用的服务账号不能签发令牌")
		return
	}
	var in tokenCreateInput
	if !decodeLimit(w, r, &in, 32<<10) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if !validLabel(in.Name) {
		fail(w, http.StatusUnprocessableEntity, "令牌名称无效")
		return
	}
	expiresAt, errMsg := parseTokenExpiry(in, time.Now())
	if errMsg != "" {
		fail(w, http.StatusUnprocessableEntity, errMsg)
		return
	}
	cleanEnvs, cleanPerms, scopeErr := normalizeTokenScopes(in.ScopeEnvs, in.ScopePermissions)
	if scopeErr != "" {
		fail(w, http.StatusUnprocessableEntity, scopeErr)
		return
	}
	resp, err := s.insertToken(r.Context(), actor.ID, perm.SubjectServiceAccount, saID, ServiceAccountTokenPrefix, in.Name, cleanEnvs, cleanPerms, expiresAt)
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (s Service) handleRevokeServiceAccountToken(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	saID := strings.TrimSpace(r.PathValue("account"))
	tokID := strings.TrimSpace(r.PathValue("token"))
	s.revokeToken(w, r, actor.ID, tokID, perm.SubjectServiceAccount, saID)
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
