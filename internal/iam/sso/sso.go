package sso

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam/ldap"
	"hiops/internal/iam/perm"
	"hiops/internal/outbound"
	"hiops/internal/store"
)

type (
	Actor        = httpx.Actor
	releaseError = httpx.ReleaseError
	ssoIdentity  = ldap.Identity
)

type Service struct {
	DB     *sql.DB
	Routes *httpx.RouteRegistry

	SecureCookie                  bool
	ExternalURL                   func(context.Context) string
	LegacyProject                 func() string
	ActorAuth                     func(w http.ResponseWriter, r *http.Request) (httpx.Actor, bool)
	AllowPasswordAttempt          func(r *http.Request) bool
	SealSecret                    func(owner string, plain []byte) ([]byte, error)
	OpenSecret                    func(owner string, ciphertext []byte) ([]byte, error)
	IssueSession                  func(w http.ResponseWriter, r *http.Request, userID, passHash string) (httpx.Actor, error)
	SyncLegacyMembershipBindingTx func(ctx context.Context, tx *sql.Tx, projectID, userID, role, actor string) error
}

func (s Service) registerDeclared(m *http.ServeMux, spec httpx.RouteSpec, h http.HandlerFunc) {
	httpx.RegisterAPI(m, s.Routes, spec, h)
}
func (s Service) actor(w http.ResponseWriter, r *http.Request) (Actor, bool) {
	return s.ActorAuth(w, r)
}
func (s Service) allowPasswordAttempt(r *http.Request) bool { return s.AllowPasswordAttempt(r) }
func (s Service) sealSecret(owner string, plain []byte) ([]byte, error) {
	return s.SealSecret(owner, plain)
}
func (s Service) openSecret(owner string, ciphertext []byte) ([]byte, error) {
	return s.OpenSecret(owner, ciphertext)
}

func ssoSecretOwner(kind string) string {
	return "iam-sso-provider:" + kind
}
func (s Service) issueSession(w http.ResponseWriter, r *http.Request, userID, passHash string) (Actor, error) {
	return s.IssueSession(w, r, userID, passHash)
}
func (s Service) RegisterRoutes(m *http.ServeMux) { s.registerSSORoutes(m) }

func VerifyOIDCIDToken(ctx context.Context, client *http.Client, rawToken, issuer, clientID, expectedNonce, jwksURI, clientSecret, expectedAlg string) (map[string]any, error) {
	return verifyOIDCIDToken(ctx, client, rawToken, issuer, clientID, expectedNonce, jwksURI, clientSecret, expectedAlg)
}

func uid() string                                      { return store.UID() }
func tokenDigest(raw string) string                    { return store.TokenDigest(raw) }
func writeJSON(w http.ResponseWriter, code int, v any) { httpx.WriteJSON(w, code, v) }
func fail(w http.ResponseWriter, code int, msg string) { httpx.Fail(w, code, msg) }
func internalError(w http.ResponseWriter, err error)   { httpx.InternalError(w, err) }
func decodeLimit(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	return httpx.DecodeLimit(w, r, v, limit)
}
func changeHTTP(w http.ResponseWriter, err error) { httpx.ChangeHTTP(w, err) }
func audit(ctx context.Context, tx *sql.Tx, project, actor, action, target string) error {
	return auditpkg.Record(ctx, tx, project, actor, action, target)
}
func accountEvent(ctx context.Context, tx *sql.Tx, actor, subject, action string) error {
	return auditpkg.RecordAccountEvent(ctx, tx, actor, subject, action)
}

const ssoBindCookieName = "hiops_sso_bind"

// SSOProviderView is the sanitized API view of a configured OIDC or LDAP provider (方案 7.2/7.9).
type SSOProviderView struct {
	ID            string            `json:"id"`
	Kind          string            `json:"kind"`
	Name          string            `json:"name"`
	Enabled       bool              `json:"enabled"`
	AutoProvision bool              `json:"autoProvision"`
	Config        map[string]any    `json:"config"`
	HasSecret     bool              `json:"hasSecret"`
	GroupMapping  map[string]string `json:"groupMapping"`
	UpdatedAt     *time.Time        `json:"updatedAt,omitempty"`
}

type ssoProviderRecord struct {
	ID            string
	Kind          string
	Name          string
	Enabled       bool
	AutoProvision bool
	Config        map[string]any
	Secret        string
	GroupMapping  map[string]string
	UpdatedAt     time.Time
}

// IAMSSOProviderUpsertRequest is the request payload for PUT /api/v1/system/sso/{kind}.
type IAMSSOProviderUpsertRequest struct {
	Name          string            `json:"name,omitempty" label:"提供商名称"`
	Enabled       bool              `json:"enabled" label:"是否启用"`
	AutoProvision bool              `json:"autoProvision" label:"自动开通本地账号"`
	Config        map[string]any    `json:"config,omitempty" label:"提供商连接配置"`
	Secret        *string           `json:"secret,omitempty" label:"客户端密钥或绑定密码" writeOnly:"true"`
	GroupMapping  map[string]string `json:"groupMapping,omitempty" label:"外部用户组映射"`
}

// IAMLDAPLoginRequest is the request payload for POST /api/v1/sso/ldap/login.
type IAMLDAPLoginRequest struct {
	Username string `json:"username" label:"LDAP 账号" required:"true"`
	Password string `json:"password" label:"密码" required:"true" writeOnly:"true"`
}

func (s Service) registerSSORoutes(m *http.ServeMux) {
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/system/sso", Response: struct {
		Items []SSOProviderView `json:"items"`
	}{}, Permission: perm.PermSystemUserRead, Scope: httpx.ScopePlatform, Summary: "查询平台单点登录提供商配置列表"}, s.handleListSSOProviders)
	s.registerDeclared(m, httpx.RouteSpec{Method: "PUT", Pattern: "/system/sso/{kind}", Response: SSOProviderView{}, Permission: perm.PermSystemUserWrite, Scope: httpx.ScopePlatform, Summary: "保存平台单点登录提供商配置", Request: IAMSSOProviderUpsertRequest{}}, s.handleUpsertSSOProvider)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/sso/providers", Response: struct {
		Enabled  bool   `json:"enabled"`
		Kind     string `json:"kind"`
		Name     string `json:"name"`
		LoginUrl string `json:"loginUrl,omitempty"`
	}{}, Scope: httpx.ScopePublic, Summary: "查询当前已启用的单点登录入口"}, s.handlePublicSSOProviders)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/sso/oidc/start", Response: struct {
		AuthorizeUrl string `json:"authorizeUrl"`
		State        string `json:"state"`
	}{}, Scope: httpx.ScopePublic, Summary: "发起 OIDC 单点登录认证跳转"}, s.handleOIDCStart)
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/sso/oidc/callback", Response: httpx.Actor{}, Scope: httpx.ScopePublic, Summary: "处理 OIDC 单点登录认证回调"}, s.handleOIDCCallback)
	s.registerDeclared(m, httpx.RouteSpec{Method: "POST", Pattern: "/sso/ldap/login", Response: httpx.Actor{}, Scope: httpx.ScopePublic, Summary: "使用 LDAP 账号登录平台", Request: IAMLDAPLoginRequest{}}, s.handleLDAPLogin)
}

func (s Service) loadSSOProvider(ctx context.Context, kind string) (*ssoProviderRecord, error) {
	var rec ssoProviderRecord
	var cfgRaw, mapRaw, secretCipher []byte
	err := s.DB.QueryRowContext(ctx, `
SELECT id, kind, name, enabled, auto_provision, config_json, secret_ciphertext, group_mapping, updated_at
FROM iam_sso_providers WHERE kind=$1`, kind).
		Scan(&rec.ID, &rec.Kind, &rec.Name, &rec.Enabled, &rec.AutoProvision, &cfgRaw, &secretCipher, &mapRaw, &rec.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rec.Config = map[string]any{}
	_ = json.Unmarshal(cfgRaw, &rec.Config)
	rec.GroupMapping = map[string]string{}
	_ = json.Unmarshal(mapRaw, &rec.GroupMapping)
	if len(secretCipher) > 0 {
		plain, err := s.openSecret(ssoSecretOwner(kind), secretCipher)
		if err != nil {
			return nil, fmt.Errorf("解密单点登录凭据失败：%w", err)
		}
		rec.Secret = string(plain)
	}
	return &rec, nil
}

func (s Service) handleListSSOProviders(w http.ResponseWriter, r *http.Request) {
	out := []SSOProviderView{}
	for _, kind := range []string{"oidc", "ldap"} {
		rec, err := s.loadSSOProvider(r.Context(), kind)
		if err != nil {
			internalError(w, err)
			return
		}
		if rec == nil {
			out = append(out, SSOProviderView{
				ID: "sso-" + kind, Kind: kind, Name: strings.ToUpper(kind),
				Enabled: false, AutoProvision: false, Config: map[string]any{}, GroupMapping: map[string]string{},
			})
			continue
		}
		ts := rec.UpdatedAt
		out = append(out, SSOProviderView{
			ID: rec.ID, Kind: rec.Kind, Name: rec.Name, Enabled: rec.Enabled,
			AutoProvision: rec.AutoProvision, Config: rec.Config, HasSecret: rec.Secret != "",
			GroupMapping: rec.GroupMapping, UpdatedAt: &ts,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s Service) handleUpsertSSOProvider(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	kind := strings.ToLower(strings.TrimSpace(r.PathValue("kind")))
	if kind != "oidc" && kind != "ldap" {
		fail(w, http.StatusUnprocessableEntity, "仅支持配置 oidc 或 ldap 单点登录")
		return
	}
	var in IAMSSOProviderUpsertRequest
	if !decodeLimit(w, r, &in, 64<<10) {
		return
	}
	if in.Config == nil {
		in.Config = map[string]any{}
	}
	if in.GroupMapping == nil {
		in.GroupMapping = map[string]string{}
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		name = strings.ToUpper(kind)
	}
	if in.Enabled {
		defaultRedirectURI := ""
		if kind == "oidc" {
			defaultRedirectURI = s.oidcRedirectURI(r.Context(), in.Config)
		}
		if field, errMsg := validateSSOConfig(kind, in.Config, defaultRedirectURI); errMsg != "" {
			httpx.FailField(w, field, errMsg)
			return
		}
	} else {
		if kind == "ldap" {
			if uf := cfgString(in.Config, "userFilter", ""); uf != "" {
				if err := ldap.ValidateLDAPUserFilter(uf); err != nil {
					httpx.FailField(w, "config.userFilter", ldapUserFilterErrorMessage(err))
					return
				}
			}
		} else if kind == "oidc" {
			if cfgString(in.Config, "idTokenSigningAlg", cfgString(in.Config, "signatureAlg", "")) != "" &&
				resolveConfiguredOIDCAlg(in.Config, false) == "" {
				httpx.FailField(w, "config.idTokenSigningAlg", "OIDC 签名算法仅支持 RS256、ES256 或 HS256")
				return
			}
		}
	}

	var existingCipher []byte
	_ = s.DB.QueryRowContext(r.Context(), `SELECT secret_ciphertext FROM iam_sso_providers WHERE kind=$1`, kind).Scan(&existingCipher)
	secretCipher := existingCipher
	if in.Secret != nil {
		if *in.Secret == "" {
			secretCipher = nil
		} else {
			sealed, err := s.sealSecret(ssoSecretOwner(kind), []byte(*in.Secret))
			if err != nil {
				internalError(w, err)
				return
			}
			secretCipher = sealed
		}
	}
	cfgJSON, _ := json.Marshal(in.Config)
	mapJSON, _ := json.Marshal(in.GroupMapping)

	tx, err := s.DB.BeginTx(r.Context(), nil)
	if err != nil {
		internalError(w, err)
		return
	}
	defer tx.Rollback()
	// 方案 7.2: OIDC 与 LDAP 二选一或都不用 — enabling one disables the other.
	if in.Enabled {
		other := "ldap"
		if kind == "ldap" {
			other = "oidc"
		}
		if _, err := tx.ExecContext(r.Context(), `UPDATE iam_sso_providers SET enabled=false, updated_by=$2, updated_at=now() WHERE kind=$1`, other, actor.ID); err != nil {
			internalError(w, err)
			return
		}
	}
	id := "sso-" + kind
	var updatedAt time.Time
	err = tx.QueryRowContext(r.Context(), `
INSERT INTO iam_sso_providers(id,kind,name,enabled,auto_provision,config_json,secret_ciphertext,group_mapping,updated_by,updated_at)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,now())
ON CONFLICT(kind) DO UPDATE SET
 name=EXCLUDED.name,
 enabled=EXCLUDED.enabled,
 auto_provision=EXCLUDED.auto_provision,
 config_json=EXCLUDED.config_json,
 secret_ciphertext=EXCLUDED.secret_ciphertext,
 group_mapping=EXCLUDED.group_mapping,
 updated_by=EXCLUDED.updated_by,
 updated_at=now()
RETURNING updated_at`,
		id, kind, name, in.Enabled, in.AutoProvision, cfgJSON, secretCipher, mapJSON, actor.ID).Scan(&updatedAt)
	if err != nil {
		internalError(w, err)
		return
	}
	if err := audit(r.Context(), tx, s.LegacyProject(), actor.ID, "system.sso.update", fmt.Sprintf("%s:enabled=%t", kind, in.Enabled)); err != nil {
		internalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, SSOProviderView{
		ID: id, Kind: kind, Name: name, Enabled: in.Enabled,
		AutoProvision: in.AutoProvision, Config: in.Config, HasSecret: len(secretCipher) > 0,
		GroupMapping: in.GroupMapping, UpdatedAt: &updatedAt,
	})
}

func ldapUserFilterErrorMessage(err error) string {
	var fe *ldap.FilterValidationError
	if errors.As(err, &fe) && strings.TrimSpace(fe.Message) != "" {
		return fe.Message
	}
	return "LDAP 用户过滤条件无效"
}

func validateSSOConfig(kind string, cfg map[string]any, defaultRedirectURI string) (string, string) {
	str := func(k string) string {
		v, _ := cfg[k].(string)
		return strings.TrimSpace(v)
	}
	if kind == "oidc" {
		if str("issuer") == "" {
			return "config.issuer", "OIDC 配置必须提供 issuer、clientId 与 redirectUri"
		}
		if str("clientId") == "" {
			return "config.clientId", "OIDC 配置必须提供 issuer、clientId 与 redirectUri"
		}
		effectiveRedirect := str("redirectUri")
		if effectiveRedirect == "" {
			effectiveRedirect = strings.TrimSpace(defaultRedirectURI)
		}
		if effectiveRedirect == "" {
			return "config.redirectUri", "OIDC 配置必须提供回调地址 redirectUri，或先在运行设置中配置平台对外访问地址"
		}
		for _, field := range []string{"issuer", "redirectUri", "authorizationEndpoint", "tokenEndpoint", "jwksUri"} {
			raw := str(field)
			if field == "redirectUri" && raw == "" {
				raw = effectiveRedirect
			}
			if raw == "" {
				continue
			}
			u, err := url.Parse(raw)
			if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
				return "config." + field, "OIDC 配置地址无效: " + field
			}
		}
		if alg := resolveConfiguredOIDCAlg(cfg, false); alg == "" {
			return "config.idTokenSigningAlg", "OIDC 签名算法仅支持 RS256、ES256 或 HS256"
		}
		return "", ""
	}
	if str("url") == "" {
		return "config.url", "LDAP 配置必须提供服务器地址 url"
	}
	if str("userDnTemplate") == "" && str("baseDn") == "" {
		return "config.baseDn", "LDAP 配置必须提供 baseDn 或 userDnTemplate"
	}
	if uf := str("userFilter"); uf != "" {
		if err := ldap.ValidateLDAPUserFilter(uf); err != nil {
			return "config.userFilter", ldapUserFilterErrorMessage(err)
		}
	}
	return "", ""
}

func resolveConfiguredOIDCAlg(cfg map[string]any, defaultRS256 bool) string {
	raw := strings.ToUpper(strings.TrimSpace(cfgString(cfg, "idTokenSigningAlg", cfgString(cfg, "signatureAlg", ""))))
	if raw == "" {
		if defaultRS256 {
			return "RS256"
		}
		return "RS256"
	}
	switch raw {
	case "RS256", "ES256", "HS256":
		return raw
	default:
		return ""
	}
}

func (s Service) handlePublicSSOProviders(w http.ResponseWriter, r *http.Request) {
	for _, kind := range []string{"oidc", "ldap"} {
		rec, err := s.loadSSOProvider(r.Context(), kind)
		if err != nil {
			internalError(w, err)
			return
		}
		if rec != nil && rec.Enabled {
			loginURL := "/api/v1/sso/oidc/start"
			if kind == "ldap" {
				loginURL = "/api/v1/sso/ldap/login"
			}
			writeJSON(w, http.StatusOK, map[string]any{
				"enabled":  true,
				"kind":     rec.Kind,
				"name":     rec.Name,
				"loginUrl": loginURL,
			})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": false, "kind": "", "name": ""})
}

func cfgString(m map[string]any, key, def string) string {
	if v, ok := m[key].(string); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return def
}

type oidcDiscoveryDoc struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	UserinfoEndpoint      string `json:"userinfo_endpoint"`
	JWKSURI               string `json:"jwks_uri"`
}

func (s Service) resolveOIDCEndpoints(ctx context.Context, rec *ssoProviderRecord) (oidcDiscoveryDoc, error) {
	doc := oidcDiscoveryDoc{
		Issuer:                cfgString(rec.Config, "issuer", ""),
		AuthorizationEndpoint: cfgString(rec.Config, "authorizationEndpoint", ""),
		TokenEndpoint:         cfgString(rec.Config, "tokenEndpoint", ""),
		UserinfoEndpoint:      cfgString(rec.Config, "userinfoEndpoint", ""),
		JWKSURI:               cfgString(rec.Config, "jwksUri", ""),
	}
	if doc.AuthorizationEndpoint != "" && doc.TokenEndpoint != "" && doc.JWKSURI != "" {
		return doc, nil
	}
	discURL := strings.TrimRight(doc.Issuer, "/") + "/.well-known/openid-configuration"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, discURL, nil)
	if err != nil {
		return doc, err
	}
	client := outbound.NewClient(nil, outbound.Purpose{
		Name:       "sso-oidc",
		Registered: []string{doc.Issuer, discURL},
	}, 8*time.Second)
	resp, err := client.Do(req)
	if err != nil {
		return doc, fmt.Errorf("获取 OIDC 发现文档失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return doc, fmt.Errorf("OIDC 发现请求返回状态码 %d", resp.StatusCode)
	}
	var fetched oidcDiscoveryDoc
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256<<10)).Decode(&fetched); err != nil {
		return doc, err
	}
	if doc.AuthorizationEndpoint == "" {
		doc.AuthorizationEndpoint = fetched.AuthorizationEndpoint
	}
	if doc.TokenEndpoint == "" {
		doc.TokenEndpoint = fetched.TokenEndpoint
	}
	if doc.UserinfoEndpoint == "" {
		doc.UserinfoEndpoint = fetched.UserinfoEndpoint
	}
	if doc.JWKSURI == "" {
		doc.JWKSURI = fetched.JWKSURI
	}
	return doc, nil
}

const (
	oidcErrorNotEnabled          = "not_enabled"
	oidcErrorCancelled           = "cancelled"
	oidcErrorInvalidState        = "invalid_state"
	oidcErrorNotProvisioned      = "not_provisioned"
	oidcErrorAccountDisabled     = "account_disabled"
	oidcErrorIdentityConflict    = "identity_conflict"
	oidcErrorProviderUnavailable = "provider_unavailable"
	oidcErrorAuthFailed          = "auth_failed"
)

func (s Service) oidcRedirectURI(ctx context.Context, cfg map[string]any) string {
	if explicit := cfgString(cfg, "redirectUri", ""); explicit != "" {
		return explicit
	}
	if s.ExternalURL != nil {
		if base := strings.TrimRight(strings.TrimSpace(s.ExternalURL(ctx)), "/"); base != "" {
			return base + "/api/v1/sso/oidc/callback"
		}
	}
	return ""
}

// sanitizeOIDCReturnTo enforces the same-origin /console|/account whitelist
// (docs/design/页面设计.md 7.9, DESIGN.md 2.8 & 9.7 第 6 条). Invalid or
// off-whitelist targets fall back to "" (so callers redirect to "/").
func sanitizeOIDCReturnTo(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 2048 || !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") {
		return ""
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f || r == '\\' {
			return ""
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" || u.Opaque != "" || u.User != nil {
		return ""
	}
	p := u.Path
	if p == "" || !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") {
		return ""
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f || r == '\\' {
			return ""
		}
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			return ""
		}
	}
	if p != "/console" && !strings.HasPrefix(p, "/console/") && p != "/account" && !strings.HasPrefix(p, "/account/") {
		return ""
	}
	out := u.EscapedPath()
	if u.RawQuery != "" {
		out += "?" + u.RawQuery
	}
	return out
}

func encodeSSOBindCookie(browserSecret, returnTo string) string {
	safe := sanitizeOIDCReturnTo(returnTo)
	if safe == "" {
		return browserSecret
	}
	return browserSecret + "." + base64.RawURLEncoding.EncodeToString([]byte(safe))
}

func decodeSSOBindReturnTo(cookieVal string) string {
	idx := strings.IndexByte(cookieVal, '.')
	if idx <= 0 || idx >= len(cookieVal)-1 {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(cookieVal[idx+1:])
	if err != nil {
		return ""
	}
	return sanitizeOIDCReturnTo(string(raw))
}

func isBrowserOIDCNavigation(r *http.Request) bool {
	if r.URL.Query().Get("format") == "json" {
		return false
	}
	accept := r.Header.Get("Accept")
	if strings.Contains(accept, "application/json") {
		return false
	}
	return strings.Contains(accept, "text/html")
}

func (s Service) clearSSOBindCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: ssoBindCookieName, Value: "", Path: "/", HttpOnly: true,
		Secure: s.SecureCookie, SameSite: http.SameSiteLaxMode, MaxAge: -1,
	})
}

func (s Service) failOIDCBrowserOrJSON(w http.ResponseWriter, r *http.Request, status int, errCode, msg, returnTo string, clearCookie bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	if clearCookie {
		s.clearSSOBindCookie(w)
	}
	if isBrowserOIDCNavigation(r) {
		q := url.Values{}
		if errCode != "" {
			q.Set("ssoError", errCode)
		}
		if safe := sanitizeOIDCReturnTo(returnTo); safe != "" {
			q.Set("returnTo", safe)
		}
		target := "/login"
		if enc := q.Encode(); enc != "" {
			target += "?" + enc
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
		return
	}
	fail(w, status, msg)
}

func randomURLSafe(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (s Service) handleOIDCStart(w http.ResponseWriter, r *http.Request) {
	safeReturnTo := sanitizeOIDCReturnTo(r.URL.Query().Get("returnTo"))
	rec, err := s.loadSSOProvider(r.Context(), "oidc")
	if err != nil {
		internalError(w, err)
		return
	}
	if rec == nil || !rec.Enabled {
		s.failOIDCBrowserOrJSON(w, r, http.StatusNotFound, oidcErrorNotEnabled, "OIDC 单点登录未启用", safeReturnTo, false)
		return
	}
	redirectURI := s.oidcRedirectURI(r.Context(), rec.Config)
	if redirectURI == "" {
		s.failOIDCBrowserOrJSON(w, r, http.StatusBadGateway, oidcErrorProviderUnavailable, "OIDC 回调地址未配置", safeReturnTo, false)
		return
	}
	disc, err := s.resolveOIDCEndpoints(r.Context(), rec)
	if err != nil || disc.AuthorizationEndpoint == "" {
		if err != nil {
			reqID := httpx.SetRequestID(w.Header(), w.Header())
			log.Printf("sso oidc discovery failed id=%s type=%T", reqID, err)
		}
		s.failOIDCBrowserOrJSON(w, r, http.StatusBadGateway, oidcErrorProviderUnavailable, "无法获取 OIDC 认证端点", safeReturnTo, false)
		return
	}
	state, err := randomURLSafe(24)
	if err != nil {
		internalError(w, err)
		return
	}
	nonce, err := randomURLSafe(24)
	if err != nil {
		internalError(w, err)
		return
	}
	verifier, err := randomURLSafe(32)
	if err != nil {
		internalError(w, err)
		return
	}
	browserSecret, err := randomURLSafe(24)
	if err != nil {
		internalError(w, err)
		return
	}
	bindValue := encodeSSOBindCookie(browserSecret, safeReturnTo)
	_, _ = s.DB.ExecContext(r.Context(), `DELETE FROM iam_oidc_states WHERE expires_at <= now()`)
	if _, err := s.DB.ExecContext(r.Context(), `
INSERT INTO iam_oidc_states(state_hash, nonce, verifier, browser_hash, expires_at)
VALUES($1,$2,$3,$4,clock_timestamp()+interval '5 minutes')`, tokenDigest(state), nonce, verifier, tokenDigest(bindValue)); err != nil {
		internalError(w, err)
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name: ssoBindCookieName, Value: bindValue, Path: "/",
		HttpOnly: true, Secure: s.SecureCookie, SameSite: http.SameSiteLaxMode, MaxAge: 300,
	})

	challengeSum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(challengeSum[:])
	authURL, err := url.Parse(disc.AuthorizationEndpoint)
	if err != nil {
		internalError(w, err)
		return
	}
	q := authURL.Query()
	q.Set("response_type", "code")
	q.Set("client_id", cfgString(rec.Config, "clientId", ""))
	q.Set("redirect_uri", redirectURI)
	q.Set("scope", cfgString(rec.Config, "scopes", "openid profile email groups"))
	q.Set("state", state)
	q.Set("nonce", nonce)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	authURL.RawQuery = q.Encode()

	if r.URL.Query().Get("format") == "json" {
		writeJSON(w, http.StatusOK, map[string]any{"authorizeUrl": authURL.String(), "state": state})
		return
	}
	http.Redirect(w, r, authURL.String(), http.StatusFound)
}

func (s Service) consumeBoundOIDCState(ctx context.Context, state, bindCookieVal string) string {
	if state == "" || bindCookieVal == "" {
		return ""
	}
	var browserHash string
	err := s.DB.QueryRowContext(ctx, `
DELETE FROM iam_oidc_states WHERE state_hash=$1 AND browser_hash=$2 AND expires_at>clock_timestamp()
RETURNING browser_hash`, tokenDigest(state), tokenDigest(bindCookieVal)).Scan(&browserHash)
	if err != nil {
		return ""
	}
	return decodeSSOBindReturnTo(bindCookieVal)
}

func (s Service) handleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	bindCookie, bindErr := r.Cookie(ssoBindCookieName)
	bindVal := ""
	if bindErr == nil {
		bindVal = bindCookie.Value
	}
	rec, err := s.loadSSOProvider(r.Context(), "oidc")
	if err != nil {
		internalError(w, err)
		return
	}
	if rec == nil || !rec.Enabled {
		s.failOIDCBrowserOrJSON(w, r, http.StatusNotFound, oidcErrorNotEnabled, "OIDC 单点登录未启用", "", true)
		return
	}
	code := strings.TrimSpace(r.URL.Query().Get("code"))
	state := strings.TrimSpace(r.URL.Query().Get("state"))
	idpErr := strings.TrimSpace(r.URL.Query().Get("error"))
	if idpErr != "" {
		verifiedReturnTo := s.consumeBoundOIDCState(r.Context(), state, bindVal)
		errCode := oidcErrorAuthFailed
		errMsg := "身份提供方拒绝了本次单点登录请求"
		switch idpErr {
		case "access_denied", "login_required", "interaction_required":
			errCode = oidcErrorCancelled
			errMsg = "单点登录已取消或被拒绝"
		}
		_ = auditpkg.RecordPlatform(r.Context(), s.DB, auditpkg.Event{
			ActorID:      "oidc-callback",
			ActorName:    "oidc-callback",
			Action:       "sso.oidc.callback",
			ResourceType: "auth",
			ResourceID:   rec.ID,
			Outcome:      "failure",
			Detail:       map[string]any{"reason": errCode},
		})
		s.failOIDCBrowserOrJSON(w, r, http.StatusUnauthorized, errCode, errMsg, verifiedReturnTo, true)
		return
	}
	if code == "" || state == "" {
		verifiedReturnTo := s.consumeBoundOIDCState(r.Context(), state, bindVal)
		s.failOIDCBrowserOrJSON(w, r, http.StatusBadRequest, oidcErrorInvalidState, "缺少 OIDC 回调参数", verifiedReturnTo, true)
		return
	}
	if bindVal == "" {
		s.failOIDCBrowserOrJSON(w, r, http.StatusForbidden, oidcErrorInvalidState, "OIDC 登录会话绑定校验失败", "", true)
		return
	}
	// Clear one-time bind cookie.
	s.clearSSOBindCookie(w)

	var nonce, verifier, browserHash string
	err = s.DB.QueryRowContext(r.Context(), `
DELETE FROM iam_oidc_states WHERE state_hash=$1 AND expires_at>clock_timestamp()
RETURNING nonce, verifier, browser_hash`, tokenDigest(state)).Scan(&nonce, &verifier, &browserHash)
	if errors.Is(err, sql.ErrNoRows) {
		s.failOIDCBrowserOrJSON(w, r, http.StatusForbidden, oidcErrorInvalidState, "OIDC 登录状态无效或已过期", "", false)
		return
	}
	if err != nil {
		internalError(w, err)
		return
	}
	if subtle.ConstantTimeCompare([]byte(browserHash), []byte(tokenDigest(bindVal))) != 1 {
		s.failOIDCBrowserOrJSON(w, r, http.StatusForbidden, oidcErrorInvalidState, "OIDC 浏览器绑定校验失败", "", false)
		return
	}
	verifiedReturnTo := decodeSSOBindReturnTo(bindVal)

	redirectURI := s.oidcRedirectURI(r.Context(), rec.Config)
	if redirectURI == "" {
		s.failOIDCBrowserOrJSON(w, r, http.StatusBadGateway, oidcErrorProviderUnavailable, "OIDC 回调地址未配置", verifiedReturnTo, false)
		return
	}
	disc, err := s.resolveOIDCEndpoints(r.Context(), rec)
	if err != nil || disc.TokenEndpoint == "" {
		if err != nil {
			reqID := httpx.SetRequestID(w.Header(), w.Header())
			log.Printf("sso oidc token endpoint discovery failed id=%s type=%T", reqID, err)
		}
		s.failOIDCBrowserOrJSON(w, r, http.StatusBadGateway, oidcErrorProviderUnavailable, "无法解析 OIDC 令牌端点", verifiedReturnTo, false)
		return
	}
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", redirectURI)
	form.Set("client_id", cfgString(rec.Config, "clientId", ""))
	form.Set("code_verifier", verifier)
	if rec.Secret != "" {
		form.Set("client_secret", rec.Secret)
	}
	tokenReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, disc.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		internalError(w, err)
		return
	}
	tokenReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	client := outbound.NewClient(nil, outbound.Purpose{
		Name:       "sso-oidc",
		Registered: []string{disc.Issuer, disc.TokenEndpoint, disc.JWKSURI, disc.UserinfoEndpoint},
	}, 8*time.Second)
	tokenResp, err := client.Do(tokenReq)
	if err != nil {
		reqID := httpx.SetRequestID(w.Header(), w.Header())
		log.Printf("sso oidc token exchange request failed id=%s type=%T", reqID, err)
		s.failOIDCBrowserOrJSON(w, r, http.StatusBadGateway, oidcErrorProviderUnavailable, "请求 OIDC 令牌端点失败", verifiedReturnTo, false)
		return
	}
	defer tokenResp.Body.Close()
	var tokenPayload struct {
		IDToken     string `json:"id_token"`
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(tokenResp.Body, 256<<10)).Decode(&tokenPayload); err != nil || tokenResp.StatusCode >= 400 || tokenPayload.IDToken == "" {
		s.failOIDCBrowserOrJSON(w, r, http.StatusUnauthorized, oidcErrorAuthFailed, "OIDC 授权码换取令牌失败", verifiedReturnTo, false)
		return
	}

	expectedAlg := resolveConfiguredOIDCAlg(rec.Config, true)
	claims, err := verifyOIDCIDToken(r.Context(), client, tokenPayload.IDToken, disc.Issuer, cfgString(rec.Config, "clientId", ""), nonce, disc.JWKSURI, rec.Secret, expectedAlg)
	if err != nil {
		reqID := httpx.SetRequestID(w.Header(), w.Header())
		log.Printf("sso oidc id_token verification failed id=%s type=%T", reqID, err)
		s.failOIDCBrowserOrJSON(w, r, http.StatusUnauthorized, oidcErrorAuthFailed, "OIDC 身份令牌校验失败", verifiedReturnTo, false)
		return
	}

	subject, _ := claims["sub"].(string)
	claimedUsername := claimString(claims, cfgString(rec.Config, "usernameClaim", "preferred_username"))
	email := claimString(claims, cfgString(rec.Config, "emailClaim", "email"))
	emailVerified, _ := claims["email_verified"].(bool)
	username := claimedUsername
	explicitUsername := claimedUsername != ""
	if username == "" {
		if emailVerified && strings.Contains(email, "@") {
			if local := strings.TrimSpace(strings.SplitN(email, "@", 2)[0]); local != "" {
				username = local
			}
		}
		if username == "" {
			username = subject
		}
	}
	displayName := claimString(claims, cfgString(rec.Config, "nameClaim", "name"))
	if displayName == "" {
		displayName = username
	}
	extGroups := claimStringSlice(claims, cfgString(rec.Config, "groupsClaim", "groups"))

	actor, err := s.completeSSOLogin(w, r, rec, ssoIdentity{
		Subject:          subject,
		Username:         username,
		ExplicitUsername: explicitUsername,
		Name:             displayName,
		Email:            email,
		EmailVerified:    emailVerified,
		Groups:           extGroups,
	})
	if err != nil {
		var re *releaseError
		if errors.As(err, &re) {
			errCode := re.Code
			if errCode == "" {
				errCode = oidcErrorAuthFailed
			}
			s.failOIDCBrowserOrJSON(w, r, re.Status, errCode, re.Message, verifiedReturnTo, false)
			return
		}
		changeHTTP(w, err)
		return
	}
	if r.URL.Query().Get("format") == "json" || strings.Contains(r.Header.Get("Accept"), "application/json") {
		writeJSON(w, http.StatusOK, actor)
		return
	}
	target := "/"
	if verifiedReturnTo != "" {
		target = verifiedReturnTo
	}
	http.Redirect(w, r, target, http.StatusFound)
}

func (s Service) completeSSOLogin(w http.ResponseWriter, r *http.Request, rec *ssoProviderRecord, ext ssoIdentity) (Actor, error) {
	ctx := r.Context()
	ext.Subject = strings.TrimSpace(ext.Subject)
	ext.Username = strings.ToLower(strings.TrimSpace(ext.Username))
	ext.Email = strings.TrimSpace(ext.Email)
	if ext.Subject == "" || ext.Username == "" {
		return Actor{}, &releaseError{Status: http.StatusUnauthorized, Code: oidcErrorAuthFailed, Message: "外部身份缺少唯一标识"}
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Actor{}, err
	}
	defer tx.Rollback()

	var userID, status, passHash string
	err = tx.QueryRowContext(ctx, `
SELECT u.id, u.account_status, u.password_hash
FROM iam_user_identities ui JOIN iam_users u ON u.id=ui.user_id
WHERE ui.provider_id=$1 AND ui.external_subject=$2
FOR UPDATE OF u`, rec.ID, ext.Subject).Scan(&userID, &status, &passHash)
	if errors.Is(err, sql.ErrNoRows) {
		// Match unambiguous existing account by explicit username claim or verified email only,
		// locking candidate rows FOR UPDATE to protect pre-commit state against concurrent changes.
		type ssoCandidate struct {
			id         string
			status     string
			passHash   string
			mustChange bool
		}
		rows, qErr := tx.QueryContext(ctx, `
SELECT id, account_status, password_hash, must_change_password
FROM iam_users
WHERE id<>'demo-user'
  AND (($1 AND lower(username)=$2) OR ($3 AND $4<>'' AND lower(email)=lower($4)))
ORDER BY id ASC
LIMIT 2
FOR UPDATE`, ext.ExplicitUsername, ext.Username, ext.EmailVerified, ext.Email)
		if qErr != nil {
			return Actor{}, qErr
		}
		var candidates []ssoCandidate
		for rows.Next() {
			var c ssoCandidate
			if sErr := rows.Scan(&c.id, &c.status, &c.passHash, &c.mustChange); sErr != nil {
				rows.Close()
				return Actor{}, sErr
			}
			candidates = append(candidates, c)
		}
		if rErr := rows.Err(); rErr != nil {
			rows.Close()
			return Actor{}, rErr
		}
		rows.Close()

		if len(candidates) > 1 {
			return Actor{}, &releaseError{Status: http.StatusForbidden, Code: oidcErrorIdentityConflict, Message: "外部身份命中多个本地账号，请联系平台管理员核对"}
		}
		if len(candidates) == 0 {
			if !rec.AutoProvision {
				return Actor{}, &releaseError{Status: http.StatusForbidden, Code: oidcErrorNotProvisioned, Message: "账号尚未由管理员预开通，请联系平台管理员"}
			}
			// Auto-provision local account with default read-only role in default environment (方案 7.2).
			userID = "u-sso-" + uid()
			username := sanitizeSSOUsername(ext.Username)
			// Avoid username collision
			var collision bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM iam_users WHERE lower(username)=lower($1))`, username).Scan(&collision); err != nil {
				return Actor{}, err
			}
			if collision {
				username = username + "-" + uid()[:6]
			}
			displayName := strings.TrimSpace(ext.Name)
			if displayName == "" {
				displayName = username
			}
			passHash = "sso-managed"
			status = "active"
			if _, err := tx.ExecContext(ctx, `
INSERT INTO iam_users(id,username,name,email,password_hash,is_admin,account_status)
VALUES($1,$2,$3,$4,$5,false,'active')`, userID, username, displayName, ext.Email, passHash); err != nil {
				return Actor{}, err
			}
			// Default read-only binding in installed environment (iam_bindings is the sole source of truth).
			defEnv := s.LegacyProject()
			if defEnv != "" {
				var envExists bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM env_environments WHERE id=$1)`, defEnv).Scan(&envExists); err != nil {
					return Actor{}, err
				}
				if envExists {
					if err := s.SyncLegacyMembershipBindingTx(ctx, tx, defEnv, userID, "viewer", "sso:"+rec.Kind); err != nil {
						return Actor{}, err
					}
				}
			}
			if err := accountEvent(ctx, tx, userID, userID, "sso.auto_provision."+rec.Kind); err != nil {
				return Actor{}, err
			}
		} else {
			cand := candidates[0]
			userID, status, passHash = cand.id, cand.status, cand.passHash
			// Guard against cross-subject binding collision on the same provider.
			var existingSub string
			bErr := tx.QueryRowContext(ctx, `SELECT external_subject FROM iam_user_identities WHERE provider_id=$1 AND user_id=$2`, rec.ID, userID).Scan(&existingSub)
			if bErr == nil && existingSub != ext.Subject {
				return Actor{}, &releaseError{Status: http.StatusForbidden, Code: oidcErrorIdentityConflict, Message: "该账号已绑定其他外部身份，请联系平台管理员"}
			}
			if bErr != nil && !errors.Is(bErr, sql.ErrNoRows) {
				return Actor{}, bErr
			}
			if status == "disabled" {
				return Actor{}, &releaseError{Status: http.StatusForbidden, Code: oidcErrorAccountDisabled, Message: "账号已被停用"}
			}
			switch passHash {
			case "external-only", "sso-managed":
				// Explicit external/SSO pre-provisioned account: activate pending/external-only
				// without ever reviving a disabled account or clearing local forced-change state.
				if cand.mustChange {
					return Actor{}, &releaseError{Status: http.StatusForbidden, Code: oidcErrorAuthFailed, Message: "账号状态受限，请联系平台管理员核对"}
				}
				if status == "pending" || passHash == "external-only" {
					passHash = "sso-managed"
					if _, err := tx.ExecContext(ctx, `UPDATE iam_users SET account_status='active', password_hash=$2 WHERE id=$1 AND account_status<>'disabled'`, userID, passHash); err != nil {
						return Actor{}, err
					}
					status = "active"
				}
			case "pending-activation", "pending-reset", "disabled":
				// Never rewrite local unactivated/reset accounts into SSO-managed accounts.
				return Actor{}, &releaseError{Status: http.StatusForbidden, Code: oidcErrorAuthFailed, Message: "该本地账号尚未完成初始化，不能直接转为单点登录"}
			default:
				// Existing local password account: NEVER clear must_change_password or overwrite password_hash.
				if status != "active" {
					return Actor{}, &releaseError{Status: http.StatusForbidden, Code: oidcErrorAccountDisabled, Message: "账号当前不可用"}
				}
				if cand.mustChange {
					return Actor{}, &releaseError{Status: http.StatusForbidden, Code: oidcErrorAuthFailed, Message: "该本地账号须先完成首次改密，不能直接转为单点登录"}
				}
			}
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO iam_user_identities(provider_id,external_subject,user_id,external_username)
VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`,
			rec.ID, ext.Subject, userID, ext.Username); err != nil {
			return Actor{}, err
		}
		var boundUserID string
		if err := tx.QueryRowContext(ctx, `SELECT user_id FROM iam_user_identities WHERE provider_id=$1 AND external_subject=$2`, rec.ID, ext.Subject).Scan(&boundUserID); err != nil || boundUserID != userID {
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return Actor{}, err
			}
			return Actor{}, &releaseError{Status: http.StatusForbidden, Code: oidcErrorIdentityConflict, Message: "该账号已绑定其他外部身份，请联系平台管理员"}
		}
	} else if err != nil {
		return Actor{}, err
	} else {
		if status == "disabled" {
			return Actor{}, &releaseError{Status: http.StatusForbidden, Code: oidcErrorAccountDisabled, Message: "账号已被停用"}
		}
		if status == "pending" && (passHash == "external-only" || passHash == "sso-managed") {
			passHash = "sso-managed"
			if _, err := tx.ExecContext(ctx, `UPDATE iam_users SET account_status='active', password_hash=$2 WHERE id=$1 AND account_status<>'disabled'`, userID, passHash); err != nil {
				return Actor{}, err
			}
			status = "active"
		} else if status == "active" && passHash == "external-only" {
			passHash = "sso-managed"
			if _, err := tx.ExecContext(ctx, `UPDATE iam_users SET password_hash=$2 WHERE id=$1 AND account_status='active'`, userID, passHash); err != nil {
				return Actor{}, err
			}
		}
		if passHash == "pending-activation" || passHash == "pending-reset" || passHash == "disabled" {
			return Actor{}, &releaseError{Status: http.StatusForbidden, Code: oidcErrorAccountDisabled, Message: "账号当前不可用"}
		}
	}
	if status != "active" {
		return Actor{}, &releaseError{Status: http.StatusForbidden, Code: oidcErrorAccountDisabled, Message: "账号当前不可用"}
	}

	// Sync mapped external groups into iam_group_members (方案 7.2).
	if err := syncSSOGroupsTx(ctx, tx, rec, userID, ext.Groups); err != nil {
		return Actor{}, err
	}
	if err := accountEvent(ctx, tx, userID, userID, "sso.login."+rec.Kind); err != nil {
		return Actor{}, err
	}
	if err := tx.Commit(); err != nil {
		return Actor{}, err
	}
	return s.issueSession(w, r, userID, passHash)
}

func syncSSOGroupsTx(ctx context.Context, tx *sql.Tx, rec *ssoProviderRecord, userID string, extGroups []string) error {
	if len(rec.GroupMapping) == 0 {
		return nil
	}
	extSet := map[string]bool{}
	for _, g := range extGroups {
		extSet[strings.TrimSpace(g)] = true
	}
	mappedGroupIDs := map[string]bool{}
	desiredGroupIDs := map[string]bool{}
	for extName, target := range rec.GroupMapping {
		target = strings.TrimSpace(target)
		if target == "" {
			continue
		}
		var groupID string
		err := tx.QueryRowContext(ctx, `SELECT id FROM iam_groups WHERE id=$1 OR name=$1 LIMIT 1`, target).Scan(&groupID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		mappedGroupIDs[groupID] = true
		if extSet[strings.TrimSpace(extName)] {
			desiredGroupIDs[groupID] = true
		}
	}
	for gid := range mappedGroupIDs {
		if desiredGroupIDs[gid] {
			if _, err := tx.ExecContext(ctx, `INSERT INTO iam_group_members(group_id,user_id,created_by) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`,
				gid, userID, "sso:"+rec.Kind); err != nil {
				return err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `DELETE FROM iam_group_members WHERE group_id=$1 AND user_id=$2 AND created_by=$3`,
				gid, userID, "sso:"+rec.Kind); err != nil {
				return err
			}
		}
	}
	return nil
}

func sanitizeSSOUsername(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '.' || r == '-' {
			b.WriteRune(r)
		}
	}
	s := strings.TrimLeft(b.String(), "_.-")
	if len(s) < 2 {
		return "sso-" + uid()[:8]
	}
	if len(s) > 40 {
		s = s[:40]
	}
	return s
}

func claimString(claims map[string]any, key string) string {
	v, _ := claims[key].(string)
	return strings.TrimSpace(v)
}

func claimStringSlice(claims map[string]any, key string) []string {
	raw, ok := claims[key]
	if !ok || raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	case string:
		if strings.TrimSpace(v) == "" {
			return nil
		}
		return []string{strings.TrimSpace(v)}
	default:
		return nil
	}
}

// verifyOIDCIDToken verifies JWT signature against the provider-pinned algorithm
// (RS256, ES256, or HS256 — never trusting the untrusted token header alg to select
// verification mode) and standard OIDC claims (iss, aud, exp, nonce).
func verifyOIDCIDToken(ctx context.Context, client *http.Client, rawToken, expectedIssuer, expectedAudience, expectedNonce, jwksURI, clientSecret, expectedAlg string) (map[string]any, error) {
	expectedAlg = strings.ToUpper(strings.TrimSpace(expectedAlg))
	if expectedAlg != "RS256" && expectedAlg != "ES256" && expectedAlg != "HS256" {
		return nil, fmt.Errorf("指定的 JWT 算法 %q 无效", expectedAlg)
	}
	parts := strings.Split(rawToken, ".")
	if len(parts) != 3 {
		return nil, errors.New("JWT 格式错误")
	}
	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, errors.New("JWT 头部无效")
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, errors.New("JWT 载荷无效")
	}
	sigBytes, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, errors.New("JWT 签名无效")
	}
	var hdr struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(headerBytes, &hdr); err != nil {
		return nil, errors.New("JWT 头部的 JSON 格式无效")
	}
	if hdr.Alg != expectedAlg {
		return nil, fmt.Errorf("JWT 算法 %q 与身份提供方配置的算法 %q 不一致", hdr.Alg, expectedAlg)
	}
	signingInput := []byte(parts[0] + "." + parts[1])
	switch expectedAlg {
	case "HS256":
		if clientSecret == "" {
			return nil, errors.New("HS256 缺少客户端密钥")
		}
		mac := hmac.New(sha256.New, []byte(clientSecret))
		mac.Write(signingInput)
		if subtle.ConstantTimeCompare(mac.Sum(nil), sigBytes) != 1 {
			return nil, errors.New("HS256 签名无效")
		}
	case "RS256", "ES256":
		if jwksURI == "" {
			return nil, errors.New("缺少签名密钥集地址 jwks_uri")
		}
		if err := VerifyJWKS(ctx, client, jwksURI, expectedAlg, hdr.Kid, signingInput, sigBytes); err != nil {
			return nil, err
		}
	}

	var claims map[string]any
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return nil, errors.New("JWT 声明无效")
	}
	iss, _ := claims["iss"].(string)
	if expectedIssuer != "" && strings.TrimRight(iss, "/") != strings.TrimRight(expectedIssuer, "/") {
		return nil, errors.New("令牌签发方不匹配")
	}
	if !audienceMatches(claims["aud"], expectedAudience) {
		return nil, errors.New("令牌受众不匹配")
	}
	expFloat, ok := claims["exp"].(float64)
	if !ok || time.Now().Unix() >= int64(expFloat)+30 {
		return nil, errors.New("令牌已过期")
	}
	nonceClaim, _ := claims["nonce"].(string)
	if expectedNonce != "" && subtle.ConstantTimeCompare([]byte(nonceClaim), []byte(expectedNonce)) != 1 {
		return nil, errors.New("一次性随机值不匹配")
	}
	return claims, nil
}

func audienceMatches(aud any, expected string) bool {
	if expected == "" {
		return true
	}
	switch v := aud.(type) {
	case string:
		return v == expected
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok && s == expected {
				return true
			}
		}
	}
	return false
}

type jwkKey struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	N   string `json:"n"`
	E   string `json:"e"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

type jwksCacheEntry struct {
	keys        []jwkKey
	fetchedAt   time.Time
	lastRefresh time.Time
}

var (
	jwksCacheMu     sync.RWMutex
	jwksCache       = map[string]jwksCacheEntry{}
	jwksCacheTTL    = 5 * time.Minute
	jwksRefreshWait = 30 * time.Second
)

// ResetJWKSCacheForTest clears cached JWKS entries (intended for tests).
func ResetJWKSCacheForTest() {
	jwksCacheMu.Lock()
	jwksCache = map[string]jwksCacheEntry{}
	jwksCacheMu.Unlock()
}

func fetchJWKS(ctx context.Context, client *http.Client, jwksURI string) ([]jwkKey, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, jwksURI, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("读取签名密钥集失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("签名密钥集请求返回状态码 %d", resp.StatusCode)
	}
	var set struct {
		Keys []jwkKey `json:"keys"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 256<<10)).Decode(&set); err != nil {
		return nil, err
	}
	return set.Keys, nil
}

func verifySignatureWithKeys(keys []jwkKey, alg, kid string, signingInput, sig []byte) bool {
	sum := sha256.Sum256(signingInput)
	for _, k := range keys {
		if kid != "" && k.Kid != "" && k.Kid != kid {
			continue
		}
		if alg == "RS256" && k.Kty == "RSA" {
			nb, err1 := base64.RawURLEncoding.DecodeString(k.N)
			eb, err2 := base64.RawURLEncoding.DecodeString(k.E)
			if err1 != nil || err2 != nil {
				continue
			}
			pub := &rsa.PublicKey{
				N: new(big.Int).SetBytes(nb),
				E: int(new(big.Int).SetBytes(eb).Int64()),
			}
			if rsa.VerifyPKCS1v15(pub, crypto.SHA256, sum[:], sig) == nil {
				return true
			}
		}
		if alg == "ES256" && k.Kty == "EC" && k.Crv == "P-256" && len(sig) == 64 {
			xb, err1 := base64.RawURLEncoding.DecodeString(k.X)
			yb, err2 := base64.RawURLEncoding.DecodeString(k.Y)
			if err1 != nil || err2 != nil || len(xb) > 32 || len(yb) > 32 {
				continue
			}
			var uncompressed [65]byte
			uncompressed[0] = 0x04
			copy(uncompressed[1+(32-len(xb)):33], xb)
			copy(uncompressed[33+(32-len(yb)):65], yb)
			pub, perr := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), uncompressed[:])
			if perr != nil {
				continue
			}
			rInt := new(big.Int).SetBytes(sig[:32])
			sInt := new(big.Int).SetBytes(sig[32:])
			if ecdsa.Verify(pub, sum[:], rInt, sInt) {
				return true
			}
		}
	}
	return false
}

// VerifyJWKS verifies a JWT signature against jwksURI using an in-memory TTL cache
// with rate-limited refresh on unknown/rotated key IDs.
func VerifyJWKS(ctx context.Context, client *http.Client, jwksURI, alg, kid string, signingInput, sig []byte) error {
	now := time.Now()
	jwksCacheMu.RLock()
	entry, cached := jwksCache[jwksURI]
	jwksCacheMu.RUnlock()

	if cached && now.Sub(entry.fetchedAt) < jwksCacheTTL {
		if verifySignatureWithKeys(entry.keys, alg, kid, signingInput, sig) {
			return nil
		}
		// Unknown or rotated kid: rate-limit forced refresh to avoid hammering IdP.
		if now.Sub(entry.lastRefresh) < jwksRefreshWait {
			return errors.New("使用签名密钥集验证签名失败")
		}
	}

	keys, err := fetchJWKS(ctx, client, jwksURI)
	if err != nil {
		return err
	}
	jwksCacheMu.Lock()
	if len(jwksCache) >= 64 {
		jwksCache = map[string]jwksCacheEntry{}
	}
	jwksCache[jwksURI] = jwksCacheEntry{keys: keys, fetchedAt: now, lastRefresh: now}
	jwksCacheMu.Unlock()

	if verifySignatureWithKeys(keys, alg, kid, signingInput, sig) {
		return nil
	}
	return errors.New("使用签名密钥集验证签名失败")
}

func (s Service) handleLDAPLogin(w http.ResponseWriter, r *http.Request) {
	if !s.allowPasswordAttempt(r) {
		fail(w, http.StatusTooManyRequests, "登录次数过多，请稍后再试")
		return
	}
	rec, err := s.loadSSOProvider(r.Context(), "ldap")
	if err != nil {
		internalError(w, err)
		return
	}
	if rec == nil || !rec.Enabled {
		fail(w, http.StatusNotFound, "LDAP 单点登录未启用")
		return
	}
	var in IAMLDAPLoginRequest
	if !decodeLimit(w, r, &in, 16<<10) {
		return
	}
	var fe httpx.FieldErrors
	if strings.TrimSpace(in.Username) == "" {
		fe.Add("username", "LDAP 账号不能为空")
	}
	if in.Password == "" {
		fe.Add("password", "密码不能为空")
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	insecureTLS, _ := rec.Config["insecureTls"].(bool)
	cfg := ldap.LDAPConfig{
		URL:            cfgString(rec.Config, "url", ""),
		BindDN:         cfgString(rec.Config, "bindDn", ""),
		BindPassword:   rec.Secret,
		BaseDN:         cfgString(rec.Config, "baseDn", ""),
		UserFilter:     cfgString(rec.Config, "userFilter", "(uid=%s)"),
		UserDNTemplate: cfgString(rec.Config, "userDnTemplate", ""),
		UsernameAttr:   cfgString(rec.Config, "usernameAttr", "uid"),
		NameAttr:       cfgString(rec.Config, "nameAttr", "cn"),
		EmailAttr:      cfgString(rec.Config, "emailAttr", "mail"),
		GroupAttr:      cfgString(rec.Config, "groupAttr", "memberOf"),
		InsecureTLS:    insecureTLS,
	}
	ext, err := ldap.AuthenticateLDAP(r.Context(), cfg, in.Username, in.Password)
	if err != nil {
		var re *releaseError
		if errors.As(err, &re) {
			changeHTTP(w, re)
			return
		}
		reqID := httpx.SetRequestID(w.Header(), w.Header())
		log.Printf("sso ldap authenticate failed id=%s type=%T", reqID, err)
		if errors.Is(err, outbound.ErrDenied) {
			fail(w, http.StatusBadGateway, "LDAP 认证连接被出站安全策略拒绝，请联系管理员核对平台配置")
			return
		}
		fail(w, http.StatusBadGateway, "LDAP 认证服务不可用，请稍后重试或联系管理员")
		return
	}
	actor, err := s.completeSSOLogin(w, r, rec, ext)
	if err != nil {
		changeHTTP(w, err)
		return
	}
	writeJSON(w, http.StatusOK, actor)
}
