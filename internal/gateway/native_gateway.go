package gateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/outbound"
	"hiops/internal/store"
)

var gatewaySlug = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

// ErrEnvNotInitialized indicates a sibling environment has not yet materialized its schema.
var ErrEnvNotInitialized = errors.New("environment gateway schema not initialized")

func gatewayDBError(w http.ResponseWriter, e error) {
	var p *pq.Error
	if errors.As(e, &p) {
		switch p.Code {
		case "23505":
			httpx.Fail(w, 409, "名称、别名或默认规则发生冲突")
			return
		case "23503", "23514":
			httpx.Fail(w, 422, "引用的对象或输入参数无效")
			return
		}
	}
	if errors.Is(e, ErrUpstreamInUse) {
		httpx.Fail(w, 409, e.Error())
		return
	}
	if errors.Is(e, ErrUpstreamInvalid) {
		httpx.Fail(w, 422, e.Error())
		return
	}
	httpx.ChangeHTTP(w, e)
}

// NativeService owns the unified /api/v1 gateway APIs (rules, routers, upstreams,
// external API authorization, rate limiting, proxying, and call logs).
type NativeService struct {
	DB                *sql.DB
	Routes            *httpx.RouteRegistry
	LegacyAPIV1Prefix string
	Upstreams         map[string]*url.URL
	DefaultUpstreams  func(ctx context.Context, envID string) map[string]*url.URL
	TLSConfig         *tls.Config
	Client            *http.Client
	ProjectAuth       func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool)
	WithEnvTx         func(ctx context.Context, tx *sql.Tx, environment string, createIfMissing bool, fn func(appID string) error) error
}

func (s *NativeService) fallbackUpstreams(ctx context.Context, envID string) map[string]*url.URL {
	if s.DefaultUpstreams == nil {
		return s.Upstreams
	}
	return mergeFallbackUpstreams(s.Upstreams, s.DefaultUpstreams(ctx, envID))
}

func validGatewayLabel(v string) bool { return strings.TrimSpace(v) != "" && len(v) <= 150 }

// NativeSchema retains Migration v13 DDL for checksum compatibility;
// Migrations v118-v120 consolidate all gateway tables per environment.
const NativeSchema = `
CREATE TABLE gateway_rules(project_id text NOT NULL REFERENCES projects(id),id text NOT NULL,name text NOT NULL,service text NOT NULL,
 method text NOT NULL CHECK(method IN('GET','POST')),fixed_path text NOT NULL,query_keys jsonb NOT NULL,per_minute int NOT NULL CHECK(per_minute BETWEEN 1 AND 6000),
 enabled boolean NOT NULL,revision int NOT NULL DEFAULT 1,PRIMARY KEY(project_id,id),UNIQUE(project_id,name));
CREATE TABLE gateway_defaults(project_id text PRIMARY KEY,rule_id text NOT NULL,FOREIGN KEY(project_id,rule_id) REFERENCES gateway_rules(project_id,id));
CREATE TABLE gateway_counts(project_id text NOT NULL,rule_id text NOT NULL,principal text NOT NULL,minute timestamptz NOT NULL,n integer NOT NULL,
 PRIMARY KEY(project_id,rule_id,principal,minute),FOREIGN KEY(project_id,rule_id) REFERENCES gateway_rules(project_id,id));
CREATE INDEX gateway_counts_by_time ON gateway_counts(minute);
CREATE TABLE gateway_calls(id text PRIMARY KEY,project_id text NOT NULL,rule_id text NOT NULL,principal text NOT NULL,created_at timestamptz NOT NULL DEFAULT now(),
 ended_at timestamptz,status integer,upstream_status integer,elapsed_ms bigint,FOREIGN KEY(project_id,rule_id) REFERENCES gateway_rules(project_id,id));
CREATE INDEX gateway_calls_recent ON gateway_calls(project_id,created_at DESC);
`

// NativeRuleInput is the request payload for creating/updating a unified gateway rule.
type NativeRuleInput struct {
	ID                  string               `json:"id"`
	Name                string               `json:"name"`
	Service             string               `json:"service"`
	UpstreamAlias       string               `json:"upstreamAlias"`
	RouterID            string               `json:"routerId"`
	RouterURL           string               `json:"routerUrl"`
	AppID               string               `json:"appId"`
	AppKey              string               `json:"appKey"`
	Method              string               `json:"method"`
	Path                string               `json:"path"`
	TargetURL           string               `json:"targetUrl"`
	QueryKeys           []string             `json:"queryKeys"`
	StrictQueryKeys     *bool                `json:"strictQueryKeys"`
	URIVariables        map[string]any       `json:"uriVariables"`
	Parameters          []Parameter          `json:"parameters"`
	Description         string               `json:"description"`
	IsLimit             *bool                `json:"isLimit"`
	PerMinute           int                  `json:"perMinute"`
	PerHour             int                  `json:"perHour"`
	PerDay              int                  `json:"perDay"`
	NeedAuthorize       bool                 `json:"needAuthorize"`
	AuthAppIDs          []map[string]*string `json:"authAppIds"`
	AuthServiceAccounts []string             `json:"authServiceAccounts"`
	Enabled             bool                 `json:"enabled"`
	Default             bool                 `json:"default"`
	Revision            int                  `json:"revision"`
}

// UnifiedRuleView is the unified JSON representation of a gateway API rule.
type UnifiedRuleView struct {
	ID                  string               `json:"id"`
	Name                string               `json:"name"`
	AppID               string               `json:"appId,omitempty"`
	AppKey              string               `json:"appKey,omitempty"`
	Service             string               `json:"service,omitempty"`
	UpstreamAlias       string               `json:"upstreamAlias,omitempty"`
	RouterID            string               `json:"routerId,omitempty"`
	RouterURL           string               `json:"routerUrl,omitempty"`
	Method              string               `json:"method"`
	Path                string               `json:"path,omitempty"`
	TargetURL           string               `json:"targetUrl,omitempty"`
	QueryKeys           []string             `json:"queryKeys"`
	StrictQueryKeys     bool                 `json:"strictQueryKeys"`
	URIVariables        map[string]any       `json:"uriVariables,omitempty"`
	Parameters          []Parameter          `json:"parameters,omitempty"`
	Description         string               `json:"description,omitempty"`
	IsLimit             bool                 `json:"isLimit"`
	PerMinute           int                  `json:"perMinute"`
	PerHour             int                  `json:"perHour"`
	PerDay              int                  `json:"perDay"`
	NeedAuthorize       bool                 `json:"needAuthorize"`
	AuthAppIDs          []map[string]*string `json:"authAppIds"`
	AuthServiceAccounts []string             `json:"authServiceAccounts"`
	Enabled             bool                 `json:"enabled"`
	Default             bool                 `json:"default"`
	Revision            int                  `json:"revision"`
	CreatedBy           string               `json:"createdBy,omitempty"`
	UpdatedBy           string               `json:"updatedBy,omitempty"`
	CreatedAt           time.Time            `json:"createdAt"`
	UpdatedAt           time.Time            `json:"updatedAt"`
}

// UnifiedRouterView represents a gateway router entry stored in gateway_rules (rule_kind='router').
type UnifiedRouterView struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	URLType    string    `json:"urlType"`
	DomainName string    `json:"domainName"`
	IsDefault  bool      `json:"isDefault"`
	Enabled    bool      `json:"enabled"`
	CreatedAt  time.Time `json:"createdAt"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// UnifiedCallView represents a sanitized gateway call record from gateway_calls.
type UnifiedCallView struct {
	ID              string     `json:"id"`
	RuleID          string     `json:"ruleId"`
	RuleName        string     `json:"name,omitempty"`
	CallerType      string     `json:"callerType"`
	CallerID        string     `json:"callerId"`
	AppID           string     `json:"appId,omitempty"`
	Method          string     `json:"method"`
	RequestPath     string     `json:"requestPath,omitempty"`
	Status          *int       `json:"status,omitempty"`
	UpstreamStatus  *int       `json:"upstreamStatus,omitempty"`
	ElapsedMs       *int64     `json:"elapsedMs,omitempty"`
	Outcome         string     `json:"outcome,omitempty"`
	ResponseInfo    *string    `json:"responseInfo,omitempty"`
	LimitUnit       *string    `json:"limitUnit,omitempty"`
	ConfiguredLimit *int64     `json:"configuredLimit,omitempty"`
	ObservedLimit   *int64     `json:"observedLimit,omitempty"`
	CreatedAt       time.Time  `json:"createdAt"`
	EndedAt         *time.Time `json:"endedAt,omitempty"`
}

// RuleAuthInput updates external API caller authorization (applications & service accounts).
type RuleAuthInput struct {
	NeedAuthorize       bool     `json:"needAuthorize"`
	AuthAppIDs          []string `json:"authAppIds"`
	AuthServiceAccounts []string `json:"authServiceAccounts"`
}

// ValidateUpstreams validates transitional upstream alias JSON before server start.
func ValidateUpstreams(raw string) error {
	_, err := ParseUpstreams(raw)
	return err
}

func ParseUpstreams(raw string) (map[string]*url.URL, error) {
	out := map[string]*url.URL{}
	if raw == "" {
		return out, nil
	}
	var entries map[string]string
	if e := json.Unmarshal([]byte(raw), &entries); e != nil {
		return nil, errors.New("上游服务配置应为别名和固定地址组成的 JSON 对象")
	}
	for k, v := range entries {
		u, e := url.Parse(v)
		if e != nil || !gatewaySlug.MatchString(k) || !validPlatformUpstreamURL(u) || u.RawQuery != "" || u.RawPath != "" || strings.Contains(u.Path, "..") {
			return nil, errors.New("上游服务需要有效别名与固定 HTTPS 地址，平台级支持本机回环 HTTP")
		}
		out[k] = u
	}
	return out, nil
}

// validPlatformUpstreamURL allows HTTPS and loopback HTTP solely for platform-level
// upstream registrations (startup options and system integrations).
func validPlatformUpstreamURL(u *url.URL) bool {
	if u.User != nil || u.Host == "" || u.Fragment != "" {
		return false
	}
	return u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1")
}

// validEnvUpstreamURL restricts environment-level gateway upstreams strictly to HTTPS (问题 24c).
func validEnvUpstreamURL(u *url.URL) bool {
	if u.User != nil || u.Host == "" || u.Fragment != "" {
		return false
	}
	return u.Scheme == "https"
}
func validFixedPath(v string) bool {
	if !strings.HasPrefix(v, "/") || len(v) > 400 || strings.Contains(v, "//") {
		return false
	}
	for _, c := range strings.Split(v, "/") {
		if c == "." || c == ".." {
			return false
		}
		for _, r := range c {
			if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' || r == '~' || r == '{' || r == '}') {
				return false
			}
		}
	}
	return true
}

func (s *NativeService) runEnvTx(ctx context.Context, tx *sql.Tx, env string, createIfMissing bool, fn func(appID string) error) error {
	if s.WithEnvTx != nil {
		return s.WithEnvTx(ctx, tx, env, createIfMissing, fn)
	}
	return fn(env)
}

func (s *NativeService) RegisterNativeRoutes(m *http.ServeMux) {
	p := "/environments/{project}/gateway"
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p, Permission: perm.PermGatewayRuleRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.gatewayRead)

	// Upstreams CRUD
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p + "/upstreams", Permission: perm.PermGatewayRuleRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.listUpstreams)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "POST", Pattern: p + "/upstreams", Permission: perm.PermGatewayUpstreamWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.createUpstream)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "PUT", Pattern: p + "/upstreams/{id}", Permission: perm.PermGatewayUpstreamWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.updateUpstream)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "DELETE", Pattern: p + "/upstreams/{id}", Permission: perm.PermGatewayUpstreamWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.deleteUpstream)

	// Unified rules & external API authorization
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p + "/rules", Permission: perm.PermGatewayRuleRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.listRules)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p + "/rules/{id}", Permission: perm.PermGatewayRuleRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.getRule)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "POST", Pattern: p + "/rules", Permission: perm.PermGatewayRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.gatewaySave)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "PUT", Pattern: p + "/rules/{id}", Permission: perm.PermGatewayRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.updateRuleAPI)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "DELETE", Pattern: p + "/rules/{id}", Permission: perm.PermGatewayRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.deleteRuleAPI)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "PUT", Pattern: p + "/rules/{id}/auth", Permission: perm.PermGatewayRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.updateRuleAuthAPI)

	// Routers CRUD
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p + "/routers", Permission: perm.PermGatewayRuleRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.listRoutersAPI)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "POST", Pattern: p + "/routers", Permission: perm.PermGatewayRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.createRouterAPI)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "PUT", Pattern: p + "/routers/{id}", Permission: perm.PermGatewayRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.updateRouterAPI)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "DELETE", Pattern: p + "/routers/{id}", Permission: perm.PermGatewayRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.deleteRouterAPI)

	// Unified calls
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p + "/calls", Permission: perm.PermGatewayCallRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.listCallsAPI)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p + "/calls/{id}", Permission: perm.PermGatewayCallRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.getCallAPI)

	// Unified invoke
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p + "/invoke/{rule}", Permission: perm.PermGatewayRuleRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.gatewayInvoke)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "POST", Pattern: p + "/invoke/{rule}", Permission: perm.PermGatewayRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.gatewayInvoke)
}

func scanUnifiedRules(ctx context.Context, db database, where string, args ...any) ([]UnifiedRuleView, error) {
	rows, err := db.QueryContext(ctx, `
SELECT id, name, app_id, app_key, upstream_alias, router_id, router_url, method, target_url, fixed_path,
 query_keys, strict_query_keys, uri_variables, parameters, description, is_limit, per_minute, per_hour, per_day,
 need_authorize, auth_app_ids, auth_service_accounts, enabled, is_default, revision,
 created_by, updated_by, created_at, updated_at
FROM gateway_rules
WHERE rule_kind = 'api'`+where+`
ORDER BY COALESCE(NULLIF(name,''), id), id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]UnifiedRuleView, 0)
	for rows.Next() {
		var r UnifiedRuleView
		var qkRaw, uvRaw, pRaw, aaRaw, saRaw []byte
		if err := rows.Scan(
			&r.ID, &r.Name, &r.AppID, &r.AppKey, &r.UpstreamAlias, &r.RouterID, &r.RouterURL,
			&r.Method, &r.TargetURL, &r.Path,
			&qkRaw, &r.StrictQueryKeys, &uvRaw, &pRaw, &r.Description,
			&r.IsLimit, &r.PerMinute, &r.PerHour, &r.PerDay,
			&r.NeedAuthorize, &aaRaw, &saRaw, &r.Enabled, &r.Default, &r.Revision,
			&r.CreatedBy, &r.UpdatedBy, &r.CreatedAt, &r.UpdatedAt,
		); err != nil {
			return nil, err
		}
		r.Service = r.UpstreamAlias
		if r.Path == "" {
			r.Path = r.TargetURL
		}
		r.QueryKeys = []string{}
		_ = json.Unmarshal(qkRaw, &r.QueryKeys)
		_ = json.Unmarshal(uvRaw, &r.URIVariables)
		_ = json.Unmarshal(pRaw, &r.Parameters)
		r.AuthAppIDs = []map[string]*string{}
		_ = json.Unmarshal(aaRaw, &r.AuthAppIDs)
		r.AuthServiceAccounts = []string{}
		_ = json.Unmarshal(saRaw, &r.AuthServiceAccounts)
		out = append(out, r)
	}
	return out, rows.Err()
}

func scanUnifiedCalls(ctx context.Context, db database, where string, args ...any) ([]UnifiedCallView, error) {
	rows, err := db.QueryContext(ctx, `
SELECT c.id, c.rule_id,
 COALESCE(NULLIF(c.rule_name,''), NULLIF(r.name,''), NULLIF(r.description,''), c.rule_id) AS rule_name,
 c.caller_type, c.caller_id, c.app_id, c.method, c.request_path,
 c.status, c.upstream_status, c.elapsed_ms, c.outcome, c.response_info,
 c.limit_unit, c.configured_limit, c.observed_limit, c.created_at, c.ended_at
FROM gateway_calls c
LEFT JOIN gateway_rules r ON r.id = c.rule_id AND r.rule_kind = 'api'
WHERE true`+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]UnifiedCallView, 0)
	for rows.Next() {
		var c UnifiedCallView
		if err := rows.Scan(
			&c.ID, &c.RuleID, &c.RuleName, &c.CallerType, &c.CallerID, &c.AppID, &c.Method, &c.RequestPath,
			&c.Status, &c.UpstreamStatus, &c.ElapsedMs, &c.Outcome, &c.ResponseInfo,
			&c.LimitUnit, &c.ConfiguredLimit, &c.ObservedLimit, &c.CreatedAt, &c.EndedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *NativeService) gatewayRead(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	ctx, p := r.Context(), r.PathValue("project")
	fallback := s.fallbackUpstreams(ctx, p)
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()

	rules := []UnifiedRuleView{}
	routersList := []UnifiedRouterView{}
	upstreamsList := []Upstream{}
	calls := []UnifiedCallView{}
	aliases := []string{}

	e = s.runEnvTx(ctx, tx, p, false, func(_ string) error {
		var err error
		if rules, err = scanUnifiedRules(ctx, tx, ""); err != nil {
			return err
		}
		if routersList, err = listUnifiedRoutersTx(ctx, tx); err != nil {
			return err
		}
		if upstreamsList, err = WithTx(tx).ListUpstreams(ctx, fallback); err != nil {
			return err
		}
		if calls, err = scanUnifiedCalls(ctx, tx, " ORDER BY c.created_at DESC, c.id DESC LIMIT 100"); err != nil {
			return err
		}
		resolved, err := ResolveUpstreams(ctx, tx, fallback)
		if err != nil {
			return err
		}
		for k := range resolved {
			aliases = append(aliases, k)
		}
		sort.Strings(aliases)
		return nil
	})
	if errors.Is(e, ErrEnvNotInitialized) {
		for k, u := range fallback {
			if u != nil {
				aliases = append(aliases, k)
				upstreamsList = append(upstreamsList, Upstream{
					ID: "platform:" + k, Alias: k, Name: k, BaseURL: u.String(),
					TimeoutMs: defaultUpstreamTimeoutMs, Enabled: true, Source: "platform",
				})
			}
		}
		sort.Strings(aliases)
		e = nil
	}
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{
		"rules":     rules,
		"routers":   routersList,
		"upstreams": upstreamsList,
		"calls":     calls,
		"services":  aliases,
	})
}

func (s *NativeService) listUpstreams(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, ""); !ok {
		return
	}
	ctx, p := r.Context(), r.PathValue("project")
	fallback := s.fallbackUpstreams(ctx, p)
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	items := []Upstream{}
	e = s.runEnvTx(ctx, tx, p, false, func(_ string) error {
		var err error
		items, err = WithTx(tx).ListUpstreams(ctx, fallback)
		return err
	})
	if errors.Is(e, ErrEnvNotInitialized) {
		aliases := make([]string, 0, len(fallback))
		for k, u := range fallback {
			if u != nil {
				aliases = append(aliases, k)
			}
		}
		sort.Strings(aliases)
		for _, k := range aliases {
			items = append(items, Upstream{
				ID: "platform:" + k, Alias: k, Name: k, BaseURL: fallback[k].String(),
				TimeoutMs: defaultUpstreamTimeoutMs, Enabled: true, Source: "platform",
			})
		}
		e = nil
	}
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"items": items, "total": len(items)})
}

func (s *NativeService) createUpstream(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ProjectAuth(w, r, "")
	if !ok {
		return
	}
	var in UpstreamInput
	if !httpx.Decode(w, r, &in) {
		return
	}
	if _, _, err := validateUpstreamInput(r.Context(), in, true); err != nil {
		httpx.Fail(w, 422, err.Error())
		return
	}
	ctx, p := r.Context(), r.PathValue("project")
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	if e = store.AuthorizeChange(ctx, tx, p, a.ID, "viewer", &httpx.ReleaseError{Status: 403, Message: "无权维护上游服务"}); e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	var created Upstream
	e = s.runEnvTx(ctx, tx, p, true, func(_ string) error {
		var err error
		created, err = WithTx(tx).CreateUpstream(ctx, p, a.ID, in)
		return err
	})
	if e != nil {
		gatewayDBError(w, e)
		return
	}
	if e = audit.Record(ctx, tx, p, a.ID, "gateway.upstream.create", created.Alias); e != nil {
		httpx.InternalError(w, e)
		return
	}
	if e = tx.Commit(); e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 201, created)
}

func (s *NativeService) updateUpstream(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ProjectAuth(w, r, "")
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	var in UpstreamInput
	if !httpx.Decode(w, r, &in) {
		return
	}
	ctx, p := r.Context(), r.PathValue("project")
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	if e = store.AuthorizeChange(ctx, tx, p, a.ID, "viewer", &httpx.ReleaseError{Status: 403, Message: "无权维护上游服务"}); e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	var updated Upstream
	e = s.runEnvTx(ctx, tx, p, true, func(_ string) error {
		var err error
		updated, err = WithTx(tx).UpdateUpstream(ctx, id, a.ID, in)
		return err
	})
	if e != nil {
		gatewayDBError(w, e)
		return
	}
	if e = audit.Record(ctx, tx, p, a.ID, "gateway.upstream.update", updated.Alias); e != nil {
		httpx.InternalError(w, e)
		return
	}
	if e = tx.Commit(); e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, updated)
}

func (s *NativeService) deleteUpstream(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ProjectAuth(w, r, "")
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	ctx, p := r.Context(), r.PathValue("project")
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	if e = store.AuthorizeChange(ctx, tx, p, a.ID, "viewer", &httpx.ReleaseError{Status: 403, Message: "无权删除上游服务"}); e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	e = s.runEnvTx(ctx, tx, p, true, func(_ string) error {
		return WithTx(tx).DeleteUpstream(ctx, id)
	})
	if e != nil {
		gatewayDBError(w, e)
		return
	}
	if e = audit.Record(ctx, tx, p, a.ID, "gateway.upstream.delete", id); e != nil {
		httpx.InternalError(w, e)
		return
	}
	if e = tx.Commit(); e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"deleted": true, "id": id})
}

func (s *NativeService) listRules(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, ""); !ok {
		return
	}
	ctx, p := r.Context(), r.PathValue("project")
	q := r.URL.Query()
	var preds []string
	var args []any
	if v := strings.TrimSpace(q.Get("q")); v != "" {
		args = append(args, "%"+v+"%")
		n := len(args)
		preds = append(preds, fmt.Sprintf("(name ILIKE $%d OR description ILIKE $%d OR fixed_path ILIKE $%d OR target_url ILIKE $%d OR app_key ILIKE $%d)", n, n, n, n, n))
	}
	if v := strings.TrimSpace(q.Get("appId")); v != "" {
		args = append(args, v)
		preds = append(preds, fmt.Sprintf("app_id = $%d", len(args)))
	}
	if v := strings.TrimSpace(q.Get("method")); v != "" {
		args = append(args, strings.ToUpper(v))
		preds = append(preds, fmt.Sprintf("method = $%d", len(args)))
	}
	if v := strings.TrimSpace(q.Get("upstreamAlias")); v != "" {
		args = append(args, v)
		preds = append(preds, fmt.Sprintf("upstream_alias = $%d", len(args)))
	}
	if v := strings.TrimSpace(q.Get("needAuthorize")); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			args = append(args, b)
			preds = append(preds, fmt.Sprintf("need_authorize = $%d", len(args)))
		}
	}
	if v := strings.TrimSpace(q.Get("enabled")); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			args = append(args, b)
			preds = append(preds, fmt.Sprintf("enabled = $%d", len(args)))
		}
	}
	where := ""
	if len(preds) > 0 {
		where = " AND " + strings.Join(preds, " AND ")
	}
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	items := []UnifiedRuleView{}
	e = s.runEnvTx(ctx, tx, p, false, func(_ string) error {
		var err error
		items, err = scanUnifiedRules(ctx, tx, where, args...)
		return err
	})
	if errors.Is(e, ErrEnvNotInitialized) {
		e = nil
	}
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"items": items, "total": len(items)})
}

func (s *NativeService) getRule(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, ""); !ok {
		return
	}
	ctx, p, id := r.Context(), r.PathValue("project"), r.PathValue("id")
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	var item UnifiedRuleView
	var monitor *MonitorStats
	found := false
	e = s.runEnvTx(ctx, tx, p, false, func(_ string) error {
		list, err := scanUnifiedRules(ctx, tx, " AND id = $1", id)
		if err != nil || len(list) == 0 {
			return err
		}
		item = list[0]
		found = true
		samples, err := WithTx(tx).samples(ctx, id)
		if err == nil {
			monitor = countMonitor(time.Now(), samples)
		}
		return nil
	})
	if errors.Is(e, ErrEnvNotInitialized) || (!found && e == nil) {
		httpx.Fail(w, 404, "接口规则不存在")
		return
	}
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"rule": item, "monitor": monitor})
}

func (s *NativeService) gatewaySave(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var in NativeRuleInput
	if !httpx.Decode(w, r, &in) {
		return
	}
	s.saveUnifiedRule(w, r, a, in, false)
}

func (s *NativeService) updateRuleAPI(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ProjectAuth(w, r, "")
	if !ok {
		return
	}
	var in NativeRuleInput
	if !httpx.Decode(w, r, &in) {
		return
	}
	in.ID = strings.TrimSpace(r.PathValue("id"))
	if in.ID == "" {
		httpx.Fail(w, 422, "规则编号不能为空")
		return
	}
	s.saveUnifiedRule(w, r, a, in, true)
}

func (s *NativeService) saveUnifiedRule(w http.ResponseWriter, r *http.Request, a httpx.Actor, in NativeRuleInput, allowUpdateWithoutRev bool) {
	service := strings.TrimSpace(in.Service)
	if service == "" {
		service = strings.TrimSpace(in.UpstreamAlias)
	}
	in.Service = service
	in.Method = strings.ToUpper(strings.TrimSpace(in.Method))
	pathVal := strings.TrimSpace(in.Path)
	if pathVal == "" && strings.HasPrefix(in.TargetURL, "svc://") {
		alias, fp := parseSvcURL(in.TargetURL)
		if in.Service == "" {
			in.Service = alias
		}
		pathVal = fp
	}
	in.Path = pathVal
	switch in.Method {
	case "GET", "POST", "PUT", "DELETE", "PATCH", "HEAD":
	default:
		httpx.Fail(w, 422, "请求方法无效")
		return
	}
	isLimit := true
	if in.IsLimit != nil {
		isLimit = *in.IsLimit
	}
	if !validGatewayLabel(in.Name) || (in.Service == "" && strings.TrimSpace(in.RouterID) == "") || (in.Service != "" && !validFixedPath(in.Path)) || (isLimit && (in.PerMinute < 1 || in.PerMinute > 6000)) || len(in.QueryKeys) > 32 || (in.Default && !in.Enabled) {
		httpx.Fail(w, 422, "规则名称、固定路径、限额或默认状态无效")
		return
	}
	seen := map[string]bool{}
	for _, k := range in.QueryKeys {
		if !gatewaySlug.MatchString(k) || seen[k] {
			httpx.Fail(w, 422, "查询参数名称无效或重复")
			return
		}
		seen[k] = true
	}
	if in.QueryKeys == nil {
		in.QueryKeys = []string{}
	}
	if in.AuthAppIDs == nil {
		in.AuthAppIDs = []map[string]*string{}
	}
	if in.AuthServiceAccounts == nil {
		in.AuthServiceAccounts = []string{}
	}
	if in.URIVariables == nil {
		in.URIVariables = map[string]any{}
	}
	if in.Parameters == nil {
		in.Parameters = []Parameter{}
	}
	if err := validateRuleParameters(in.Parameters); err != nil {
		var de dispatchError
		if errors.As(err, &de) {
			httpx.Fail(w, de.status, de.message)
			return
		}
		httpx.Fail(w, 422, err.Error())
		return
	}
	strictQuery := true
	if in.StrictQueryKeys != nil {
		strictQuery = *in.StrictQueryKeys
	}
	keysJSON, _ := json.Marshal(in.QueryKeys)
	uvJSON, _ := json.Marshal(in.URIVariables)
	paramsJSON, _ := json.Marshal(in.Parameters)
	authAppsJSON, _ := json.Marshal(in.AuthAppIDs)
	authSAsJSON, _ := json.Marshal(in.AuthServiceAccounts)

	ctx, p := r.Context(), r.PathValue("project")
	fallback := s.fallbackUpstreams(ctx, p)
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	minRole := "admin"
	if allowUpdateWithoutRev {
		minRole = "viewer"
	}
	if e = store.AuthorizeChange(ctx, tx, p, a.ID, minRole, &httpx.ReleaseError{Status: 403, Message: "无权执行当前变更操作"}); e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	rev := 1
	var badInput error
	var conflictErr error
	e = s.runEnvTx(ctx, tx, p, true, func(appID string) error {
		resolved, err := ResolveUpstreams(ctx, tx, fallback)
		if err != nil {
			return err
		}
		if in.Service != "" && resolved[in.Service] == nil {
			badInput = errors.New("上游服务未登记或已停用")
			return nil
		}
		if in.RouterID != "" {
			var exists bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_rules WHERE rule_kind='router' AND id=$1)`, in.RouterID).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				badInput = errors.New("引用的路由服务不存在")
				return nil
			}
		}
		ruleAppID := strings.TrimSpace(in.AppID)
		if ruleAppID == "" {
			ruleAppID = appID
		}
		targetURL := strings.TrimSpace(in.TargetURL)
		if targetURL == "" && in.Service != "" {
			targetURL = "svc://" + in.Service + in.Path
		}
		desc := strings.TrimSpace(in.Description)
		if desc == "" {
			desc = in.Name
		}
		nowStr := time.Now().Format("2006-01-02 15:04:05")
		limitMap := map[string]*int32{}
		if in.PerMinute > 0 {
			limitMap["MINUTES"] = new(int32(in.PerMinute))
		}
		if in.PerHour > 0 {
			limitMap["HOURS"] = new(int32(in.PerHour))
		}
		if in.PerDay > 0 {
			limitMap["DAYS"] = new(int32(in.PerDay))
		}
		if in.ID == "" {
			if in.Revision != 0 {
				conflictErr = errors.New("新规则的修订须为零")
				return nil
			}
			in.ID = store.UID()
			if in.Default {
				if _, err := tx.ExecContext(ctx, `UPDATE gateway_rules SET is_default=false WHERE rule_kind='api' AND is_default=true`); err != nil {
					return err
				}
			}
			leg := LimitConfig{
				ID: in.ID, AppID: &ruleAppID, URL: &in.Path, Method: &in.Method, Description: &desc,
				IsLimit: &isLimit, NeedAuthorize: &in.NeedAuthorize, CreateDate: &nowStr, CreateBy: &a.ID,
				LastUpdateBy: &a.ID, LastUpdateDate: &nowStr,
			}
			if strings.TrimSpace(in.AppKey) != "" {
				leg.AppKey = &in.AppKey
			}
			if in.RouterID != "" {
				leg.RouterID = &in.RouterID
			}
			if in.RouterURL != "" {
				leg.RouterURL = &in.RouterURL
			}
			if len(limitMap) > 0 {
				leg.Limit = &limitMap
			}
			if len(in.Parameters) > 0 {
				leg.Parameters = &in.Parameters
			}
			if len(in.URIVariables) > 0 {
				leg.URIVariables = &in.URIVariables
			}
			if len(in.AuthAppIDs) > 0 {
				leg.AuthAppIDs = &in.AuthAppIDs
			}
			legRaw, _ := json.Marshal(leg)
			_, err = tx.ExecContext(ctx, `
INSERT INTO gateway_rules (
 id, project_id, rule_kind, name, app_id, app_key, upstream_alias, router_id, router_url,
 method, target_url, fixed_path, query_keys, strict_query_keys, uri_variables, parameters,
 description, is_limit, per_minute, per_hour, per_day, need_authorize, auth_app_ids,
 auth_service_accounts, enabled, is_default, revision, legacy_payload,
 created_by, updated_by, created_date_text, updated_date_text
) VALUES (
 $1,$2,'api',$3,$4,$5,$6,$7,$8,
 $9,$10,$11,$12::jsonb,$13,$14::jsonb,$15::jsonb,
 $16,$17,$18,$19,$20,$21,$22::jsonb,
 $23::jsonb,$24,$25,1,$26::jsonb,
 $27,$27,$28,$28
)`,
				in.ID, p, in.Name, ruleAppID, strings.TrimSpace(in.AppKey), in.Service, in.RouterID, in.RouterURL,
				in.Method, targetURL, in.Path, string(keysJSON), strictQuery, string(uvJSON), string(paramsJSON),
				desc, isLimit, in.PerMinute, in.PerHour, in.PerDay, in.NeedAuthorize, string(authAppsJSON),
				string(authSAsJSON), in.Enabled, in.Default, legRaw, a.ID, nowStr)
			return err
		}
		var priorPayload []byte
		var curRev int
		err = tx.QueryRowContext(ctx, `SELECT legacy_payload, revision FROM gateway_rules WHERE rule_kind='api' AND id=$1 FOR UPDATE`, in.ID).Scan(&priorPayload, &curRev)
		if errors.Is(err, sql.ErrNoRows) {
			conflictErr = errors.New("规则不存在或修订已变化")
			return nil
		}
		if err != nil {
			return err
		}
		if !allowUpdateWithoutRev && curRev != in.Revision {
			conflictErr = errors.New("规则不存在或修订已变化")
			return nil
		}
		if in.Default {
			if _, err := tx.ExecContext(ctx, `UPDATE gateway_rules SET is_default=false WHERE rule_kind='api' AND is_default=true AND id<>$1`, in.ID); err != nil {
				return err
			}
		}
		var leg LimitConfig
		_ = json.Unmarshal(priorPayload, &leg)
		leg.ID = in.ID
		leg.AppID = &ruleAppID
		if strings.TrimSpace(in.AppKey) != "" {
			leg.AppKey = &in.AppKey
		}
		leg.URL = &in.Path
		leg.Method = &in.Method
		leg.Description = &desc
		leg.IsLimit = &isLimit
		leg.NeedAuthorize = &in.NeedAuthorize
		if len(limitMap) > 0 {
			leg.Limit = &limitMap
		}
		if len(in.Parameters) > 0 {
			leg.Parameters = &in.Parameters
		}
		if len(in.URIVariables) > 0 {
			leg.URIVariables = &in.URIVariables
		}
		if len(in.AuthAppIDs) > 0 {
			leg.AuthAppIDs = &in.AuthAppIDs
		}
		leg.LastUpdateBy = &a.ID
		leg.LastUpdateDate = &nowStr
		legRaw, _ := json.Marshal(leg)
		return tx.QueryRowContext(ctx, `
UPDATE gateway_rules SET
 name=$2, app_id=$3, app_key=COALESCE(NULLIF($4,''), app_key), upstream_alias=$5, router_id=$6, router_url=$7,
 method=$8, target_url=$9, fixed_path=$10, query_keys=$11::jsonb, strict_query_keys=$12,
 uri_variables=$13::jsonb, parameters=$14::jsonb, description=$15, is_limit=$16,
 per_minute=$17, per_hour=$18, per_day=$19, need_authorize=$20, auth_app_ids=$21::jsonb,
 auth_service_accounts=$22::jsonb, enabled=$23, is_default=$24, revision=revision+1,
 legacy_payload=$25::jsonb, updated_by=$26, updated_date_text=$27, updated_at=now()
WHERE rule_kind='api' AND id=$1
RETURNING revision`,
			in.ID, in.Name, ruleAppID, strings.TrimSpace(in.AppKey), in.Service, in.RouterID, in.RouterURL,
			in.Method, targetURL, in.Path, string(keysJSON), strictQuery,
			string(uvJSON), string(paramsJSON), desc, isLimit,
			in.PerMinute, in.PerHour, in.PerDay, in.NeedAuthorize, string(authAppsJSON),
			string(authSAsJSON), in.Enabled, in.Default, legRaw, a.ID, nowStr).Scan(&rev)
	})
	if badInput != nil {
		httpx.Fail(w, 422, badInput.Error())
		return
	}
	if conflictErr != nil {
		httpx.Fail(w, 409, conflictErr.Error())
		return
	}
	if e != nil {
		gatewayDBError(w, e)
		return
	}
	if e = audit.Record(ctx, tx, p, a.ID, "gateway.rule", in.ID); e != nil {
		httpx.InternalError(w, e)
		return
	}
	if e = tx.Commit(); e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"id": in.ID, "revision": rev})
}

func (s *NativeService) deleteRuleAPI(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ProjectAuth(w, r, "")
	if !ok {
		return
	}
	ctx, p, id := r.Context(), r.PathValue("project"), strings.TrimSpace(r.PathValue("id"))
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	if e = store.AuthorizeChange(ctx, tx, p, a.ID, "viewer", &httpx.ReleaseError{Status: 403, Message: "无权删除接口规则"}); e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	var deleted bool
	e = s.runEnvTx(ctx, tx, p, true, func(_ string) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM gateway_rules WHERE rule_kind='api' AND id=$1`, id)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		deleted = n > 0
		return nil
	})
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	if !deleted {
		httpx.Fail(w, 404, "接口规则不存在")
		return
	}
	if e = audit.Record(ctx, tx, p, a.ID, "gateway.rule.delete", id); e != nil {
		httpx.InternalError(w, e)
		return
	}
	if e = tx.Commit(); e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"deleted": true, "id": id})
}

func (s *NativeService) updateRuleAuthAPI(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ProjectAuth(w, r, "")
	if !ok {
		return
	}
	var in RuleAuthInput
	if !httpx.Decode(w, r, &in) {
		return
	}
	ctx, p, id := r.Context(), r.PathValue("project"), strings.TrimSpace(r.PathValue("id"))
	nowStr := time.Now().Format("2006-01-02 15:04:05")
	authApps := make([]map[string]*string, 0, len(in.AuthAppIDs))
	seenApp := map[string]bool{}
	for _, app := range in.AuthAppIDs {
		app = strings.TrimSpace(app)
		if app == "" || seenApp[app] {
			continue
		}
		seenApp[app] = true
		authApps = append(authApps, map[string]*string{"appid": &app, "createdTime": &nowStr})
	}
	authSAs := make([]string, 0, len(in.AuthServiceAccounts))
	seenSA := map[string]bool{}
	for _, sa := range in.AuthServiceAccounts {
		sa = strings.TrimSpace(sa)
		if sa == "" || seenSA[sa] {
			continue
		}
		seenSA[sa] = true
		authSAs = append(authSAs, sa)
	}
	authAppsJSON, _ := json.Marshal(authApps)
	authSAsJSON, _ := json.Marshal(authSAs)

	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	if e = store.AuthorizeChange(ctx, tx, p, a.ID, "viewer", &httpx.ReleaseError{Status: 403, Message: "无权配置接口授权"}); e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	var notFound bool
	e = s.runEnvTx(ctx, tx, p, true, func(_ string) error {
		var priorPayload []byte
		err := tx.QueryRowContext(ctx, `SELECT legacy_payload FROM gateway_rules WHERE rule_kind='api' AND id=$1 FOR UPDATE`, id).Scan(&priorPayload)
		if errors.Is(err, sql.ErrNoRows) {
			notFound = true
			return nil
		}
		if err != nil {
			return err
		}
		var doc map[string]any
		_ = json.Unmarshal(priorPayload, &doc)
		if doc == nil {
			doc = map[string]any{"id": id}
		}
		doc["needAuthorize"] = in.NeedAuthorize
		doc["authAppids"] = authApps
		doc["lastUpdateBy"] = a.ID
		doc["lastUpdateDate"] = nowStr
		encoded, _ := json.Marshal(doc)
		_, err = tx.ExecContext(ctx, `
UPDATE gateway_rules
SET need_authorize=$2, auth_app_ids=$3::jsonb, auth_service_accounts=$4::jsonb,
    legacy_payload=$5::jsonb, updated_by=$6, updated_date_text=$7, revision=revision+1, updated_at=now()
WHERE rule_kind='api' AND id=$1`,
			id, in.NeedAuthorize, authAppsJSON, authSAsJSON, encoded, a.ID, nowStr)
		return err
	})
	if notFound {
		httpx.Fail(w, 404, "接口规则不存在")
		return
	}
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	if e = audit.Record(ctx, tx, p, a.ID, "gateway.rule.auth", id); e != nil {
		httpx.InternalError(w, e)
		return
	}
	if e = tx.Commit(); e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{
		"id":                  id,
		"needAuthorize":       in.NeedAuthorize,
		"authAppIds":          authApps,
		"authServiceAccounts": authSAs,
	})
}

func listUnifiedRoutersTx(ctx context.Context, db database) ([]UnifiedRouterView, error) {
	rows, err := db.QueryContext(ctx, `
SELECT id, name, url_type, domain_name, is_default, enabled, created_at, updated_at
FROM gateway_rules
WHERE rule_kind='router'
ORDER BY name, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]UnifiedRouterView, 0)
	for rows.Next() {
		var r UnifiedRouterView
		if err := rows.Scan(&r.ID, &r.Name, &r.URLType, &r.DomainName, &r.IsDefault, &r.Enabled, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *NativeService) listRoutersAPI(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, ""); !ok {
		return
	}
	ctx, p := r.Context(), r.PathValue("project")
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	items := []UnifiedRouterView{}
	e = s.runEnvTx(ctx, tx, p, false, func(_ string) error {
		var err error
		items, err = listUnifiedRoutersTx(ctx, tx)
		return err
	})
	if errors.Is(e, ErrEnvNotInitialized) {
		e = nil
	}
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"items": items, "total": len(items)})
}

type routerAPIInput struct {
	Name       string `json:"name"`
	URLType    string `json:"urlType"`
	DomainName string `json:"domainName"`
	IsDefault  bool   `json:"isDefault"`
}

func (s *NativeService) createRouterAPI(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ProjectAuth(w, r, "")
	if !ok {
		return
	}
	var in routerAPIInput
	if !httpx.Decode(w, r, &in) {
		return
	}
	doc := routerDocument{Name: &in.Name, URLType: &in.URLType, DomainName: &in.DomainName, IsDefault: &in.IsDefault}
	if problem := routerValidation(doc, false); problem != "" {
		httpx.Fail(w, 422, problem)
		return
	}
	if norm, ok := normalizeRouterURLType(in.URLType); ok {
		in.URLType = norm
	}
	ctx, p := r.Context(), r.PathValue("project")
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	if e = store.AuthorizeChange(ctx, tx, p, a.ID, "viewer", &httpx.ReleaseError{Status: 403, Message: "无权维护接口路由"}); e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	id := uuid()
	var created UnifiedRouterView
	e = s.runEnvTx(ctx, tx, p, true, func(_ string) error {
		if in.IsDefault {
			if _, err := tx.ExecContext(ctx, `UPDATE gateway_rules SET is_default=false WHERE rule_kind='router' AND is_default=true`); err != nil {
				return err
			}
		}
		return tx.QueryRowContext(ctx, `
INSERT INTO gateway_rules (id, project_id, rule_kind, name, url_type, domain_name, is_default, enabled, created_by, updated_by)
VALUES ($1,$2,'router',$3,$4,$5,$6,true,$7,$7)
RETURNING id, name, url_type, domain_name, is_default, enabled, created_at, updated_at`,
			id, p, in.Name, in.URLType, in.DomainName, in.IsDefault, a.ID).
			Scan(&created.ID, &created.Name, &created.URLType, &created.DomainName, &created.IsDefault, &created.Enabled, &created.CreatedAt, &created.UpdatedAt)
	})
	if e != nil {
		gatewayDBError(w, e)
		return
	}
	if e = audit.Record(ctx, tx, p, a.ID, "gateway.router.create", created.Name); e != nil {
		httpx.InternalError(w, e)
		return
	}
	if e = tx.Commit(); e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 201, created)
}

func (s *NativeService) updateRouterAPI(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ProjectAuth(w, r, "")
	if !ok {
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	var in routerAPIInput
	if !httpx.Decode(w, r, &in) {
		return
	}
	doc := routerDocument{ID: &id, Name: &in.Name, URLType: &in.URLType, DomainName: &in.DomainName, IsDefault: &in.IsDefault}
	if problem := routerValidation(doc, true); problem != "" {
		httpx.Fail(w, 422, problem)
		return
	}
	if norm, ok := normalizeRouterURLType(in.URLType); ok {
		in.URLType = norm
	}
	ctx, p := r.Context(), r.PathValue("project")
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	if e = store.AuthorizeChange(ctx, tx, p, a.ID, "viewer", &httpx.ReleaseError{Status: 403, Message: "无权维护接口路由"}); e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	var updated UnifiedRouterView
	e = s.runEnvTx(ctx, tx, p, true, func(_ string) error {
		if in.IsDefault {
			if _, err := tx.ExecContext(ctx, `UPDATE gateway_rules SET is_default=false WHERE rule_kind='router' AND is_default=true AND id<>$1`, id); err != nil {
				return err
			}
		}
		return tx.QueryRowContext(ctx, `
UPDATE gateway_rules
SET name=$2, url_type=$3, domain_name=$4, is_default=$5, updated_by=$6, updated_at=now()
WHERE rule_kind='router' AND id=$1
RETURNING id, name, url_type, domain_name, is_default, enabled, created_at, updated_at`,
			id, in.Name, in.URLType, in.DomainName, in.IsDefault, a.ID).
			Scan(&updated.ID, &updated.Name, &updated.URLType, &updated.DomainName, &updated.IsDefault, &updated.Enabled, &updated.CreatedAt, &updated.UpdatedAt)
	})
	if e != nil {
		gatewayDBError(w, e)
		return
	}
	if e = audit.Record(ctx, tx, p, a.ID, "gateway.router.update", updated.Name); e != nil {
		httpx.InternalError(w, e)
		return
	}
	if e = tx.Commit(); e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, updated)
}

func (s *NativeService) deleteRouterAPI(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ProjectAuth(w, r, "")
	if !ok {
		return
	}
	ctx, p, id := r.Context(), r.PathValue("project"), strings.TrimSpace(r.PathValue("id"))
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	if e = store.AuthorizeChange(ctx, tx, p, a.ID, "viewer", &httpx.ReleaseError{Status: 403, Message: "无权删除接口路由"}); e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	var inUse, deleted bool
	e = s.runEnvTx(ctx, tx, p, true, func(_ string) error {
		var refs int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM gateway_rules WHERE rule_kind='api' AND router_id=$1`, id).Scan(&refs); err != nil {
			return err
		}
		if refs > 0 {
			inUse = true
			return nil
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM gateway_rules WHERE rule_kind='router' AND id=$1`, id)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		deleted = n > 0
		return nil
	})
	if inUse {
		httpx.Fail(w, 409, "该路由仍被接口规则引用，无法删除")
		return
	}
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	if !deleted {
		httpx.Fail(w, 404, "路由不存在")
		return
	}
	if e = audit.Record(ctx, tx, p, a.ID, "gateway.router.delete", id); e != nil {
		httpx.InternalError(w, e)
		return
	}
	if e = tx.Commit(); e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"deleted": true, "id": id})
}

func (s *NativeService) listCallsAPI(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, ""); !ok {
		return
	}
	ctx, p := r.Context(), r.PathValue("project")
	q := r.URL.Query()
	var preds []string
	var args []any
	if v := strings.TrimSpace(q.Get("ruleId")); v != "" {
		args = append(args, v)
		preds = append(preds, fmt.Sprintf("c.rule_id = $%d", len(args)))
	}
	if v := strings.TrimSpace(q.Get("caller")); v != "" {
		args = append(args, "%"+v+"%")
		n := len(args)
		preds = append(preds, fmt.Sprintf("(c.caller_id ILIKE $%d OR c.app_id ILIKE $%d)", n, n))
	}
	if v := strings.TrimSpace(q.Get("outcome")); v != "" {
		args = append(args, v)
		preds = append(preds, fmt.Sprintf("c.outcome = $%d", len(args)))
	}
	if v := strings.TrimSpace(q.Get("status")); v != "" {
		if code, err := strconv.Atoi(v); err == nil {
			args = append(args, code)
			preds = append(preds, fmt.Sprintf("c.status = $%d", len(args)))
		}
	}
	if v := strings.TrimSpace(q.Get("from")); v != "" {
		if ts, err := time.Parse(time.RFC3339, v); err == nil {
			args = append(args, ts)
			preds = append(preds, fmt.Sprintf("c.created_at >= $%d", len(args)))
		}
	}
	if v := strings.TrimSpace(q.Get("to")); v != "" {
		if ts, err := time.Parse(time.RFC3339, v); err == nil {
			args = append(args, ts)
			preds = append(preds, fmt.Sprintf("c.created_at <= $%d", len(args)))
		}
	}
	limit := 50
	if v, err := strconv.Atoi(strings.TrimSpace(q.Get("limit"))); err == nil && v > 0 {
		limit = min(v, 500)
	}
	offset := 0
	if v, err := strconv.Atoi(strings.TrimSpace(q.Get("offset"))); err == nil && v >= 0 {
		offset = v
	}
	where := ""
	if len(preds) > 0 {
		where = " AND " + strings.Join(preds, " AND ")
	}
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	items := []UnifiedCallView{}
	var total int
	e = s.runEnvTx(ctx, tx, p, false, func(_ string) error {
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM gateway_calls c WHERE true"+where, args...).Scan(&total); err != nil {
			return err
		}
		listArgs := append(append([]any{}, args...), limit, offset)
		var err error
		items, err = scanUnifiedCalls(ctx, tx, fmt.Sprintf("%s ORDER BY c.created_at DESC, c.id DESC LIMIT $%d OFFSET $%d", where, len(args)+1, len(args)+2), listArgs...)
		return err
	})
	if errors.Is(e, ErrEnvNotInitialized) {
		e = nil
	}
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"items": items, "total": total, "limit": limit, "offset": offset})
}

func (s *NativeService) getCallAPI(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, ""); !ok {
		return
	}
	ctx, p, id := r.Context(), r.PathValue("project"), r.PathValue("id")
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	var item UnifiedCallView
	found := false
	e = s.runEnvTx(ctx, tx, p, false, func(_ string) error {
		list, err := scanUnifiedCalls(ctx, tx, " AND c.id = $1", id)
		if err != nil || len(list) == 0 {
			return err
		}
		item = list[0]
		found = true
		return nil
	})
	if errors.Is(e, ErrEnvNotInitialized) || (!found && e == nil) {
		httpx.Fail(w, 404, "调用记录不存在")
		return
	}
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, item)
}

func authorizeExternalCaller(rule resolvedRule, subjectType string, actor httpx.Actor, envAppID, claimedCallerApp string) error {
	claimedCallerApp = strings.TrimSpace(claimedCallerApp)
	if subjectType == perm.SubjectServiceAccount {
		// Service accounts do not have a platform-registered app binding; never accept
		// client-supplied X-Caller-App to grant or spoof app identity (方案 6.9 / 问题 18).
		if claimedCallerApp != "" {
			return &httpx.ReleaseError{Status: 403, Message: "服务账号调用不允许通过请求头声明应用"}
		}
		if !rule.NeedAuthorize {
			return nil
		}
		saName := strings.TrimPrefix(actor.Username, "sa:")
		if slices.Contains(rule.AuthServiceAccounts, actor.ID) || (saName != "" && slices.Contains(rule.AuthServiceAccounts, saName)) {
			return nil
		}
		return &httpx.ReleaseError{Status: 403, Message: "当前服务账号未获该对外接口调用授权"}
	}
	// User session caller app is ALWAYS the platform-determined environment app.
	// If X-Caller-App is supplied for compatibility, it must match the platform-determined app.
	if claimedCallerApp != "" && claimedCallerApp != envAppID {
		return &httpx.ReleaseError{Status: 403, Message: "请求头声明的调用方应用与当前环境应用不符"}
	}
	if !rule.NeedAuthorize {
		return nil
	}
	if envAppID == "" {
		return &httpx.ReleaseError{Status: 403, Message: "当前应用未获该对外接口调用授权"}
	}
	if rule.AppID != "" && envAppID == rule.AppID {
		return nil
	}
	for _, entry := range rule.AuthAppIDs {
		if entry != nil && entry["appid"] != nil && *entry["appid"] == envAppID {
			return nil
		}
	}
	return &httpx.ReleaseError{Status: 403, Message: "当前应用未获该对外接口调用授权"}
}

func (s *NativeService) gatewayInvoke(w http.ResponseWriter, r *http.Request) {
	role := "viewer"
	if r.Method == "POST" {
		role = "operator"
	}
	a, ok := s.ProjectAuth(w, r, role)
	if !ok {
		return
	}
	ctx, p, ruleRef := r.Context(), r.PathValue("project"), r.PathValue("rule")
	callerType := iam.RequestSubjectType(ctx)
	callerApp := strings.TrimSpace(r.Header.Get("X-Caller-App"))
	var body []byte
	var e error
	if r.Method == "POST" {
		body, e = io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if e != nil || !json.Valid(body) {
			httpx.Fail(w, 422, "调用需要 1 MiB 以内的 JSON")
			return
		}
	}
	fallback := s.fallbackUpstreams(ctx, p)
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	if e = store.AuthorizeChange(ctx, tx, p, a.ID, "viewer", &httpx.ReleaseError{Status: 403, Message: "无权执行当前变更操作"}); e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}

	var rule resolvedRule
	var dest *url.URL
	var timeout time.Duration
	var callID string
	var callHeaders http.Header
	var httpErr error
	var rateLimited bool
	var allowHeader string

	e = s.runEnvTx(ctx, tx, p, true, func(envAppID string) error {
		var queryKeysRaw, uriVarsRaw, paramsRaw, authAppsRaw, authSAsRaw []byte
		var err error
		if ruleRef == "default" {
			err = tx.QueryRowContext(ctx, `
SELECT id, name, app_id, upstream_alias, router_id, router_url, method, target_url, fixed_path,
 query_keys, strict_query_keys, uri_variables, parameters, is_limit, per_minute, per_hour, per_day,
 need_authorize, auth_app_ids, auth_service_accounts, enabled
FROM gateway_rules WHERE rule_kind='api' AND is_default=true LIMIT 1`).Scan(
				&rule.ID, &rule.Name, &rule.AppID, &rule.UpstreamAlias, &rule.RouterID, &rule.RouterURL,
				&rule.Method, &rule.TargetURL, &rule.FixedPath,
				&queryKeysRaw, &rule.StrictQueryKeys, &uriVarsRaw, &paramsRaw,
				&rule.IsLimit, &rule.PerMinute, &rule.PerHour, &rule.PerDay,
				&rule.NeedAuthorize, &authAppsRaw, &authSAsRaw, &rule.Enabled,
			)
		} else {
			err = tx.QueryRowContext(ctx, `
SELECT id, name, app_id, upstream_alias, router_id, router_url, method, target_url, fixed_path,
 query_keys, strict_query_keys, uri_variables, parameters, is_limit, per_minute, per_hour, per_day,
 need_authorize, auth_app_ids, auth_service_accounts, enabled
FROM gateway_rules
WHERE rule_kind='api' AND (id=$1 OR app_key=$1 OR (name=$1 AND name<>''))
ORDER BY (id=$1) DESC LIMIT 1`, ruleRef).Scan(
				&rule.ID, &rule.Name, &rule.AppID, &rule.UpstreamAlias, &rule.RouterID, &rule.RouterURL,
				&rule.Method, &rule.TargetURL, &rule.FixedPath,
				&queryKeysRaw, &rule.StrictQueryKeys, &uriVarsRaw, &paramsRaw,
				&rule.IsLimit, &rule.PerMinute, &rule.PerHour, &rule.PerDay,
				&rule.NeedAuthorize, &authAppsRaw, &authSAsRaw, &rule.Enabled,
			)
		}
		if err != nil {
			httpErr = err
			return nil
		}
		_ = json.Unmarshal(queryKeysRaw, &rule.QueryKeys)
		_ = json.Unmarshal(uriVarsRaw, &rule.URIVariables)
		_ = json.Unmarshal(paramsRaw, &rule.Parameters)
		_ = json.Unmarshal(authAppsRaw, &rule.AuthAppIDs)
		_ = json.Unmarshal(authSAsRaw, &rule.AuthServiceAccounts)

		if !rule.Enabled {
			httpErr = &httpx.ReleaseError{Status: 409, Message: "接口规则已停用"}
			return nil
		}
		if err := authorizeExternalCaller(rule, callerType, a, envAppID, callerApp); err != nil {
			httpErr = err
			return nil
		}
		if strings.ToUpper(rule.Method) != r.Method {
			allowHeader = strings.ToUpper(rule.Method)
			httpErr = &httpx.ReleaseError{Status: 405, Message: "方法与已登记规则不符"}
			return nil
		}
		addr, err := resolveRuleAddress(ctx, tx, rule)
		if err != nil {
			var de dispatchError
			if errors.As(err, &de) {
				httpErr = &httpx.ReleaseError{Status: de.status, Message: de.message}
				return nil
			}
			return err
		}
		dest, timeout, err = resolveTargetURL(ctx, tx, fallback, addr)
		if err != nil {
			var de dispatchError
			if errors.As(err, &de) {
				status := de.status
				msg := de.message
				if status == 403 {
					status = 503
					msg = "上游别名尚未配置"
				}
				httpErr = &httpx.ReleaseError{Status: status, Message: msg}
				return nil
			}
			return err
		}
		params, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			httpErr = &httpx.ReleaseError{Status: 422, Message: "查询参数无效"}
			return nil
		}
		if rule.StrictQueryKeys {
			allowed := map[string]bool{}
			for _, k := range rule.QueryKeys {
				allowed[k] = true
			}
			for k, v := range params {
				if !allowed[k] || len(v) != 1 || len(v[0]) > 2048 {
					httpErr = &httpx.ReleaseError{Status: 422, Message: "请求含未登记或重复的参数"}
					return nil
				}
			}
		}
		mergedParams := dest.Query()
		for k, vals := range params {
			for _, v := range vals {
				mergedParams.Add(k, v)
			}
		}
		callHeaders = http.Header{"Accept": []string{"application/json, text/plain"}}
		if len(rule.Parameters) > 0 {
			body, err = applyParameters(r, callHeaders, mergedParams, body, rule.Parameters)
			if err != nil {
				var de dispatchError
				if errors.As(err, &de) {
					httpErr = &httpx.ReleaseError{Status: de.status, Message: de.message}
					return nil
				}
				return err
			}
		}
		if err = substituteURIVariables(r, dest, rule.URIVariables); err != nil {
			var de dispatchError
			if errors.As(err, &de) {
				httpErr = &httpx.ReleaseError{Status: de.status, Message: de.message}
				return nil
			}
			return err
		}
		dest.RawQuery = mergedParams.Encode()
		dest.RawPath = ""

		if rule.IsLimit {
			rej, err := WithTx(tx).ReserveRateLimitTx(ctx, rule.ID, a.ID, rule.PerMinute, rule.PerHour, rule.PerDay)
			if err != nil {
				return err
			}
			if rej != nil {
				rateLimited = true
				return nil
			}
		}
		callID = store.UID()
		appToRecord := envAppID
		if callerType == perm.SubjectServiceAccount {
			appToRecord = ""
		}
		return WithTx(tx).beginRequestInfo(ctx, callID, p, appToRecord, callerType, a.ID, rule.ID, rule.Name, r.Method, dest.EscapedPath(), time.Now())
	})
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	if rateLimited {
		w.Header().Set("Retry-After", "60")
		httpx.Fail(w, 429, "该账号的调用限额已用完")
		return
	}
	if httpErr != nil {
		if allowHeader != "" {
			w.Header().Set("Allow", allowHeader)
		}
		httpx.ChangeHTTP(w, httpErr)
		return
	}
	if e = tx.Commit(); e != nil {
		httpx.InternalError(w, e)
		return
	}

	code, up, kind, result := s.callGateway(ctx, r.Method, dest.String(), callID, timeout, callHeaders, body)
	logCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	e = s.finishGatewayCall(logCtx, p, rule.ID, callID, r.Method, dest.EscapedPath(), code, up, result != nil)
	w.Header().Set("X-Relay-Call", callID)
	w.Header().Set(httpx.CanonicalCallIDHeader, callID)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	if result == nil && code == 502 {
		httpx.Fail(w, 502, "上游未返回可交付的响应，请按调用 ID 核对")
		return
	}
	w.Header().Set("Content-Type", kind)
	w.WriteHeader(code)
	if code != 204 {
		_, _ = w.Write(result)
	}
}

func (s *NativeService) finishGatewayCall(ctx context.Context, environment, ruleID, callID, method, reqPath string, code, up int, delivered bool) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	err = s.runEnvTx(ctx, tx, environment, true, func(_ string) error {
		statusText := "fail"
		if delivered {
			statusText = "success"
		}
		summary := "HTTP " + strconv.Itoa(code)
		var ms int64
		var at time.Time
		if err := tx.QueryRowContext(ctx, `
UPDATE gateway_calls
SET ended_at = now(),
    status = $2,
    upstream_status = NULLIF($3, 0),
    elapsed_ms = greatest(0, extract(epoch from clock_timestamp() - created_at) * 1000)::bigint,
    outcome = $4,
    response_info = $5,
    has_monitor = true,
    monitor_day = to_char(now() AT TIME ZONE current_setting('TIMEZONE'), 'YYYYMMDD')
WHERE id = $1
RETURNING elapsed_ms, ended_at`, callID, code, up, statusText, summary).Scan(&ms, &at); err != nil {
			return err
		}
		at = at.Local()
		created := at.Format("2006-01-02 15:04:05")
		day := at.Format("20060102")
		if _, err := tx.ExecContext(ctx, `UPDATE gateway_calls SET monitor_day=$2 WHERE id=$1`, callID, day); err != nil {
			return err
		}
		_, err := WithTx(tx).SaveRequestData(ctx, RequestData{
			DataID: callID, APIID: &ruleID, Status: &statusText, CreateDate: &created,
			Method: &method, URL: &reqPath, ResponseTime: &ms, Info: &summary,
		})
		return err
	})
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (s *NativeService) callGateway(ctx context.Context, method, dest, call string, timeout time.Duration, extraHeaders http.Header, body []byte) (code, up int, kind string, out []byte) {
	code = 502
	reqCtx := ctx
	if timeout > 0 {
		var cancel context.CancelFunc
		reqCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	req, e := http.NewRequestWithContext(reqCtx, method, dest, bytes.NewReader(body))
	if e != nil {
		return
	}
	for k, vals := range extraHeaders {
		if forbiddenOutbound(k) {
			continue
		}
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json, text/plain")
	}
	req.Header.Set("X-Relay-Call", call)
	if method == "POST" && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	client := s.Client
	if client == nil {
		effTimeout := timeout
		if effTimeout <= 0 {
			effTimeout = 8 * time.Second
		}
		opts := []outbound.ClientOption{outbound.WithUseLastResponse()}
		if s.TLSConfig != nil {
			opts = append(opts, outbound.WithTLSConfig(s.TLSConfig))
		}
		client = outbound.NewClient(nil, outbound.Purpose{
			Name:            "gateway-upstream",
			PlatformPurpose: "gateway_upstream",
			RegisteredFunc: func(c context.Context) []string {
				return RegisteredUpstreamEndpoints(c, nil, s.Upstreams)
			},
		}, effTimeout, opts...)
	}
	res, e := client.Do(req)
	if e != nil {
		return
	}
	defer res.Body.Close()
	up = res.StatusCode
	if up >= 300 && up < 400 {
		return
	}
	t, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if up == 204 {
		return 204, up, "text/plain", []byte{}
	}
	switch {
	case t == "application/json" || strings.HasSuffix(t, "+json"):
		kind = "application/json; charset=utf-8"
	case t == "text/plain":
		kind = "text/plain; charset=utf-8"
	default:
		return
	}
	b, e := io.ReadAll(io.LimitReader(res.Body, (2<<20)+1))
	if e != nil || len(b) > 2<<20 {
		return
	}
	return up, up, kind, b
}
