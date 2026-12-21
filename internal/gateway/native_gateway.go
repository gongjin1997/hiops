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
	"unicode/utf8"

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
var ErrEnvNotInitialized = errors.New("当前环境的网关存储尚未初始化")

func gatewayDBError(w http.ResponseWriter, e error) {
	var p *pq.Error
	if errors.As(e, &p) {
		switch p.Code {
		case "23505":
			httpx.Fail(w, 409, "名称、别名或默认规则发生冲突")
			return
		case "23503", "23514":
			httpx.FailField(w, "body", "引用的对象或输入参数无效")
			return
		}
	}
	if errors.Is(e, ErrUpstreamInUse) {
		httpx.Fail(w, 409, "上游服务仍被接口规则引用，无法删除或修改别名")
		return
	}
	if fe, ok := httpx.AsFieldErrors(e); ok {
		httpx.FailFields(w, fe.List())
		return
	}
	if errors.Is(e, ErrUpstreamInvalid) {
		httpx.FailField(w, "body", "上游服务别名、地址、超时或健康检查路径无效")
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

func validGatewayPathID(id string) bool {
	return id != "" && utf8.ValidString(id) && !strings.ContainsRune(id, 0)
}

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

// RuleTagsSchema stores explicit display labels independently of forwarding.
const RuleTagsSchema = `ALTER TABLE gateway_rules
 ADD COLUMN IF NOT EXISTS tags text[] NOT NULL DEFAULT '{}'::text[];`

// NativeRuleInput is the request payload for creating/updating a unified gateway rule (P5-24 G01/G05).
type NativeRuleInput struct {
	Tags                []string             `json:"tags,omitzero" label:"接口标签" desc:"文本标签，省略保留原值，空数组清空。首尾空白去除后按首次出现顺序去重。"`
	ID                  string               `json:"id" label:"规则编号" desc:"可选规则编号；POST 省略时新建规则，传入已有编号时按 revision 乐观锁更新；PUT 时以路径参数 {id} 为准"`
	Name                string               `json:"name" label:"接口名称" desc:"环境内唯一接口规则名称，长度 1 至 150 字节" required:"true" minLength:"1" maxLength:"150"`
	Service             string               `json:"service" label:"上游服务" desc:"已登记且启用的上游服务别名（与 upstreamAlias 等价）；与 routerId 须至少填写一项" maxLength:"64"`
	UpstreamAlias       string               `json:"upstreamAlias" label:"上游别名" desc:"上游服务别名，在 service 留空时作为上游服务标识使用" maxLength:"64"`
	RouterID            string               `json:"routerId" label:"关联路由" desc:"当前环境已登记接口路由编号；与上游服务须至少填写一项" maxLength:"64"`
	RouterURL           string               `json:"routerUrl" label:"路由地址" desc:"可选兼容路由前缀地址" maxLength:"512"`
	AppID               string               `json:"appId" label:"所属应用" desc:"所属应用标识，留空时默认归属当前环境默认应用" maxLength:"64"`
	AppKey              string               `json:"appKey" label:"外部接口键" desc:"可选唯一外部调用标识，更新留空时保留原值" maxLength:"128"`
	Method              string               `json:"method" label:"请求方法" desc:"允许转发的 HTTP 方法" required:"true" enum:"GET,POST,PUT,DELETE,PATCH,HEAD"`
	Path                string               `json:"path" label:"固定请求路径" desc:"以 / 开头的固定转发路径，不允许 //、.、..、查询参数或非法字符；指定上游服务时必填" maxLength:"400"`
	TargetURL           string               `json:"targetUrl" label:"目标地址" desc:"可选 svc://<alias>/<path> 兼容目标地址，在 path 为空时用于推导上游别名与固定路径" maxLength:"512"`
	QueryKeys           []string             `json:"queryKeys" label:"允许透传的查询键" desc:"允许透传的查询参数名白名单，最多 32 项，每项须为合法标识且不重复"`
	StrictQueryKeys     *bool                `json:"strictQueryKeys" label:"严格校验查询键" desc:"是否拒绝未在 queryKeys 中声明的查询参数，省略时默认开启"`
	URIVariables        map[string]any       `json:"uriVariables" label:"路径变量模板" desc:"可选路径变量元数据键值映射"`
	Parameters          []Parameter          `json:"parameters" label:"参数映射" desc:"查询参数、请求头或静态参数映射列表，受保护请求头会被安全拒绝"`
	Description         string               `json:"description" label:"说明" desc:"接口规则说明，留空时默认使用接口名称，长度不超过 512 字符" maxLength:"512"`
	IsLimit             *bool                `json:"isLimit" label:"启用流控" desc:"是否开启频次限流，省略时默认开启"`
	PerMinute           int                  `json:"perMinute" label:"每分钟限额" desc:"启用流控时每分钟允许调用次数，范围 1 至 6000" minimum:"0" maximum:"6000"`
	PerHour             int                  `json:"perHour" label:"每小时限额" desc:"每小时允许调用次数上限，0 表示不单独限制" minimum:"0"`
	PerDay              int                  `json:"perDay" label:"每天限额" desc:"每天允许调用次数上限，0 表示不单独限制" minimum:"0"`
	NeedAuthorize       bool                 `json:"needAuthorize" label:"需要授权" desc:"开启后仅已授权应用或服务账号可调用该接口"`
	AuthAppIDs          []map[string]*string `json:"authAppIds" label:"已授权应用列表" desc:"旧版兼容的应用授权条目列表（每项含 appid 等字段）"`
	AuthServiceAccounts []string             `json:"authServiceAccounts" label:"已授权服务账号" desc:"允许调用该接口的服务账号标识列表"`
	Enabled             bool                 `json:"enabled" label:"启用接口" desc:"当前接口规则是否启用；设为默认规则时必须处于启用状态"`
	Default             bool                 `json:"default" label:"默认规则" desc:"是否设为当前环境默认接口规则，仅启用状态可设为默认"`
	Revision            int                  `json:"revision" label:"修订版本" desc:"乐观锁修订号；POST 新建时须为 0，POST 更新或 PUT 显式传入非零值时须与当前版本一致" minimum:"0"`
}

// UnifiedRuleView is the unified JSON representation of a gateway API rule.
type UnifiedRuleView struct {
	Tags                []string             `json:"tags"`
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
	ID         string    `json:"id" label:"路由编号" desc:"接口路由唯一标识"`
	Name       string    `json:"name" label:"路由名称" desc:"环境内唯一路由名称"`
	URLType    string    `json:"urlType" label:"协议类型" desc:"归一化后的目标协议（https:// 或 http://）"`
	DomainName string    `json:"domainName" label:"域名与端口" desc:"目标域名与可选端口或固定路径前缀"`
	IsDefault  bool      `json:"isDefault" label:"默认路由" desc:"是否为当前环境默认接口路由"`
	Enabled    bool      `json:"enabled" label:"启用状态" desc:"当前接口路由是否启用"`
	CreatedAt  time.Time `json:"createdAt" label:"创建时间" desc:"接口路由创建时间"`
	UpdatedAt  time.Time `json:"updatedAt" label:"更新时间" desc:"接口路由最近更新时间"`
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

// RuleAuthInput updates external API caller authorization (applications & service accounts) (P5-24 G01/G05).
type RuleAuthInput struct {
	NeedAuthorize       bool     `json:"needAuthorize" label:"开启调用授权" desc:"开启后仅下方已授权应用或服务账号可调用该接口；关闭时本环境成员可直接调用"`
	AuthAppIDs          []string `json:"authAppIds" label:"已授权应用" desc:"允许调用该接口的应用标识列表，最多 200 项，重复项会自动去重"`
	AuthServiceAccounts []string `json:"authServiceAccounts" label:"已授权服务账号" desc:"允许调用该接口的服务账号标识列表，最多 200 项，重复项会自动去重"`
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
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p, Permission: perm.PermGatewayRuleRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "gateway", Summary: "查看环境接口网关概况"}, s.gatewayRead)

	// Upstreams CRUD
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p + "/upstreams", Permission: perm.PermGatewayRuleRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "gateway", Summary: "查询环境上游服务列表"}, s.listUpstreams)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "POST", Pattern: p + "/upstreams", Permission: perm.PermGatewayUpstreamWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "gateway", Summary: "新建环境上游服务", Request: UpstreamInput{}, Response: Upstream{}}, s.createUpstream)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "PUT", Pattern: p + "/upstreams/{id}", Permission: perm.PermGatewayUpstreamWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "gateway", Summary: "更新环境上游服务", Request: UpstreamUpdateInput{}, Response: Upstream{}}, s.updateUpstream)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "DELETE", Pattern: p + "/upstreams/{id}", Permission: perm.PermGatewayUpstreamWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "gateway", Summary: "删除环境上游服务"}, s.deleteUpstream)

	// Unified rules & external API authorization
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p + "/rules", Permission: perm.PermGatewayRuleRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "gateway", Summary: "查询环境接口规则列表"}, s.listRules)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p + "/rules/{id}", Permission: perm.PermGatewayRuleRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "gateway", Summary: "查看接口规则及历史统计"}, s.getRule)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p + "/rules/{id}/monitor", Permission: perm.PermGatewayRuleRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "gateway", Summary: "按时段查询接口调用统计与每日趋势", Response: RuleMonitor{}}, s.getRuleMonitor)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "POST", Pattern: p + "/rules", Permission: perm.PermGatewayRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "gateway", Summary: "保存环境接口规则", Request: NativeRuleInput{}, Response: RuleSaveResult{}}, s.gatewaySave)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "PUT", Pattern: p + "/rules/{id}", Permission: perm.PermGatewayRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "gateway", Summary: "更新环境接口规则", Request: NativeRuleInput{}, Response: RuleSaveResult{}}, s.updateRuleAPI)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "DELETE", Pattern: p + "/rules/{id}", Permission: perm.PermGatewayRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "gateway", Summary: "删除环境接口规则"}, s.deleteRuleAPI)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "PUT", Pattern: p + "/rules/{id}/auth", Permission: perm.PermGatewayRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "gateway", Summary: "更新环境接口规则授权", Request: RuleAuthInput{}, Response: RuleAuthResult{}}, s.updateRuleAuthAPI)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "POST", Pattern: p + "/rules/batch", Permission: perm.PermGatewayRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "gateway", Summary: "按修订批量追加应用授权或删除接口", Request: RuleBatchInput{}, Response: RuleBatchResult{}}, s.batchRules)

	// Routers CRUD
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p + "/routers", Permission: perm.PermGatewayRuleRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "gateway", Summary: "查询环境接口路由列表"}, s.listRoutersAPI)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "POST", Pattern: p + "/routers", Permission: perm.PermGatewayRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "gateway", Summary: "新建环境接口路由", Request: RouterInput{}, Response: UnifiedRouterView{}}, s.createRouterAPI)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "PUT", Pattern: p + "/routers/{id}", Permission: perm.PermGatewayRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "gateway", Summary: "更新环境接口路由", Request: RouterInput{}, Response: UnifiedRouterView{}}, s.updateRouterAPI)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "DELETE", Pattern: p + "/routers/{id}", Permission: perm.PermGatewayRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "gateway", Summary: "删除环境接口路由"}, s.deleteRouterAPI)

	// Unified calls
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p + "/calls", Permission: perm.PermGatewayCallRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "gateway", Summary: "按条件查询接口调用记录"}, s.listCallsAPI)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p + "/calls/{id}", Permission: perm.PermGatewayCallRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "gateway", Summary: "按编号查看接口调用记录"}, s.getCallAPI)

	// Unified invoke
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p + "/invoke/{rule}", Permission: perm.PermGatewayRuleRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "gateway", Summary: "使用 GET 调用环境接口"}, s.gatewayInvoke)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "POST", Pattern: p + "/invoke/{rule}", Permission: perm.PermGatewayRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "gateway", Summary: "提交 JSON 调用环境接口", Request: json.RawMessage{}}, s.gatewayInvoke)
}

func scanUnifiedRules(ctx context.Context, db database, where string, args ...any) ([]UnifiedRuleView, error) {
	rows, err := db.QueryContext(ctx, `
SELECT id, name, app_id, app_key, upstream_alias, router_id, router_url, method, target_url, fixed_path,
 query_keys, strict_query_keys, uri_variables, parameters, description, is_limit, per_minute, per_hour, per_day,
 need_authorize, auth_app_ids, auth_service_accounts, enabled, is_default, revision,
 created_by, updated_by, created_at, updated_at,tags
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
			&r.CreatedBy, &r.UpdatedBy, &r.CreatedAt, &r.UpdatedAt, pq.Array(&r.Tags),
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
		c.sanitizeSummary()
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
	in, fe, skip, ok := decodeUpstreamCreateInput(w, r)
	if !ok {
		return
	}
	validateUpstreamInputFields(r.Context(), &fe, in, true, skip)
	if fe.Any() {
		httpx.FailFields(w, fe.List())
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
	in, fe, skip, ok := decodeUpstreamUpdateInput(w, r)
	if !ok {
		return
	}
	validateUpstreamPartialFields(r.Context(), id, &fe, in, skip)
	if fe.Any() {
		httpx.FailFields(w, fe.List())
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
		updated, err = WithTx(tx).UpdateUpstream(ctx, id, a.ID, in.toUpstreamInput())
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
	if q.Has("tag") {
		tag := strings.TrimSpace(q.Get("tag"))
		if len(q["tag"]) != 1 || !validRuleTag(tag) {
			httpx.Fail(w, 400, "请提供单个有效标签")
			return
		}
		args = append(args, tag)
		preds = append(preds, fmt.Sprintf("$%d = ANY(tags)", len(args)))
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
	var callerAppID string
	e = s.runEnvTx(ctx, tx, p, false, func(appID string) error {
		callerAppID = appID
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
	// This is the platform binding used by gatewayInvoke for sessions and
	// personal tokens. Deployment slugs and rule owners are separate data.
	httpx.WriteJSON(w, 200, map[string]any{"envId": p, "callerAppId": callerAppID, "items": items, "total": len(items)})
}

func (s *NativeService) getRule(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, ""); !ok {
		return
	}
	ctx, p, id := r.Context(), r.PathValue("project"), r.PathValue("id")
	if !validGatewayPathID(id) {
		httpx.Fail(w, 404, "接口规则不存在")
		return
	}
	loc, e := s.monitorLocation(ctx)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	var item UnifiedRuleView
	var monitor *MonitorStats
	found := false
	var callerAppID string
	e = s.runEnvTx(ctx, tx, p, false, func(appID string) error {
		callerAppID = appID
		list, err := scanUnifiedRules(ctx, tx, " AND id = $1", id)
		if err != nil || len(list) == 0 {
			return err
		}
		item = list[0]
		found = true
		monitor, err = ruleHistory(ctx, tx, id, time.Now().In(loc))
		return err
	})
	if errors.Is(e, ErrEnvNotInitialized) || (!found && e == nil) {
		httpx.Fail(w, 404, "接口规则不存在")
		return
	}
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"envId": p, "callerAppId": callerAppID, "rule": item, "monitor": monitor})
}

func (s *NativeService) gatewaySave(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	in, fe, meta, ok := decodeNativeRuleInput(w, r)
	if !ok {
		return
	}
	if dErr := validateNativeRuleFields(&fe, &in, "", false, meta); dErr != nil {
		httpx.Fail(w, dErr.status, dErr.message)
		return
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	s.saveUnifiedRule(w, r, a, in, false, meta.usedUpstreamAlias)
}

func (s *NativeService) updateRuleAPI(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ProjectAuth(w, r, "")
	if !ok {
		return
	}
	pathID := strings.TrimSpace(r.PathValue("id"))
	in, fe, meta, ok := decodeNativeRuleInput(w, r)
	if !ok {
		return
	}
	if dErr := validateNativeRuleFields(&fe, &in, pathID, true, meta); dErr != nil {
		httpx.Fail(w, dErr.status, dErr.message)
		return
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	s.saveUnifiedRule(w, r, a, in, true, meta.usedUpstreamAlias)
}

func (s *NativeService) saveUnifiedRule(w http.ResponseWriter, r *http.Request, a httpx.Actor, in NativeRuleInput, allowUpdateWithoutRev bool, usedUpstreamAlias bool) {
	isLimit := true
	if in.IsLimit != nil {
		isLimit = *in.IsLimit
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
	var refFields httpx.FieldErrors
	var conflictMessage string
	e = s.runEnvTx(ctx, tx, p, true, func(appID string) error {
		resolved, err := ResolveUpstreams(ctx, tx, fallback)
		if err != nil {
			return err
		}
		if in.Service != "" && resolved[in.Service] == nil {
			field := "service"
			if usedUpstreamAlias {
				field = "upstreamAlias"
			}
			refFields.Add(field, "上游服务未登记或已停用")
		}
		if in.RouterID != "" {
			var exists bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM gateway_rules WHERE `+routerSelector+`)`, in.RouterID).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				refFields.Add("routerId", "引用的路由服务不存在")
			}
		}
		if refFields.Any() {
			return nil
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
				conflictMessage = "新规则的修订须为零"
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
 created_by, updated_by, created_date_text, updated_date_text,tags
) VALUES (
 $1,$2,'api',$3,$4,$5,$6,$7,$8,
 $9,$10,$11,$12::jsonb,$13,$14::jsonb,$15::jsonb,
 $16,$17,$18,$19,$20,$21,$22::jsonb,
 $23::jsonb,$24,$25,1,$26::jsonb,
 $27,$27,$28,$28,COALESCE($29::text[],'{}'::text[])
)`,
				in.ID, p, in.Name, ruleAppID, strings.TrimSpace(in.AppKey), in.Service, in.RouterID, in.RouterURL,
				in.Method, targetURL, in.Path, string(keysJSON), strictQuery, string(uvJSON), string(paramsJSON),
				desc, isLimit, in.PerMinute, in.PerHour, in.PerDay, in.NeedAuthorize, string(authAppsJSON),
				string(authSAsJSON), in.Enabled, in.Default, legRaw, a.ID, nowStr, pq.Array(in.Tags))
			return err
		}
		var priorPayload []byte
		var curRev int
		err = tx.QueryRowContext(ctx, `SELECT legacy_payload, revision FROM gateway_rules WHERE rule_kind='api' AND id=$1 FOR UPDATE`, in.ID).Scan(&priorPayload, &curRev)
		if errors.Is(err, sql.ErrNoRows) {
			conflictMessage = "规则不存在或修订已变化"
			return nil
		}
		if err != nil {
			return err
		}
		if (!allowUpdateWithoutRev || in.Revision > 0) && curRev != in.Revision {
			conflictMessage = "规则不存在或修订已变化"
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
 legacy_payload=$25::jsonb, updated_by=$26, updated_date_text=$27, updated_at=now(), tags=COALESCE($28::text[],tags)
WHERE rule_kind='api' AND id=$1
RETURNING revision`,
			in.ID, in.Name, ruleAppID, strings.TrimSpace(in.AppKey), in.Service, in.RouterID, in.RouterURL,
			in.Method, targetURL, in.Path, string(keysJSON), strictQuery,
			string(uvJSON), string(paramsJSON), desc, isLimit,
			in.PerMinute, in.PerHour, in.PerDay, in.NeedAuthorize, string(authAppsJSON),
			string(authSAsJSON), in.Enabled, in.Default, legRaw, a.ID, nowStr, pq.Array(in.Tags)).Scan(&rev)
	})
	if refFields.Any() {
		httpx.FailFields(w, refFields.List())
		return
	}
	if conflictMessage != "" {
		httpx.Fail(w, 409, conflictMessage)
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
	httpx.WriteJSON(w, 200, RuleSaveResult{ID: in.ID, Revision: rev})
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
	ctx, p, id := r.Context(), r.PathValue("project"), strings.TrimSpace(r.PathValue("id"))
	in, fe, skip, badElems, ok := decodeRuleAuthInput(w, r)
	if !ok {
		return
	}
	validateRuleAuthFields(&fe, id, in, skip, badElems)
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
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
	httpx.WriteJSON(w, 200, RuleAuthResult{
		ID:                  id,
		NeedAuthorize:       in.NeedAuthorize,
		AuthAppIDs:          authApps,
		AuthServiceAccounts: authSAs,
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

func (s *NativeService) createRouterAPI(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ProjectAuth(w, r, "")
	if !ok {
		return
	}
	in, fe, skip, ok := decodeRouterInput(w, r)
	if !ok {
		return
	}
	validateRouterInputFields(&fe, "", in, false, skip)
	if fe.Any() {
		httpx.FailFields(w, fe.List())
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
	in, fe, skip, ok := decodeRouterInput(w, r)
	if !ok {
		return
	}
	validateRouterInputFields(&fe, id, in, true, skip)
	if fe.Any() {
		httpx.FailFields(w, fe.List())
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
	actor, ok := s.ProjectAuth(w, r, "")
	if !ok {
		return
	}
	ctx, p := r.Context(), r.PathValue("project")
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		if strings.Contains(r.URL.RawQuery, "before=") {
			httpx.Fail(w, http.StatusBadRequest, "调用记录游标无效")
		} else {
			httpx.Fail(w, http.StatusBadRequest, "调用记录查询参数无效")
		}
		return
	}
	for _, key := range []string{"ruleId", "caller", "outcome", "status", "from", "to", "limit", "offset", "before"} {
		vals := q[key]
		if len(vals) > 1 || (len(vals) == 1 && (!utf8.ValidString(vals[0]) || strings.ContainsRune(vals[0], 0))) {
			if key == "before" {
				httpx.Fail(w, http.StatusBadRequest, "调用记录游标无效")
			} else {
				httpx.Fail(w, http.StatusBadRequest, "调用记录查询参数无效")
			}
			return
		}
	}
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
	if q.Has("status") {
		code, convErr := strconv.Atoi(strings.TrimSpace(q.Get("status")))
		if convErr != nil || code < 100 || code > 599 {
			httpx.Fail(w, http.StatusBadRequest, "状态码筛选参数无效")
			return
		}
		args = append(args, code)
		preds = append(preds, fmt.Sprintf("c.status = $%d", len(args)))
	}
	from, validFrom := monitorTime(q, "from")
	to, validTo := monitorTime(q, "to")
	if !validFrom || !validTo || (from != nil && to != nil && from.After(*to)) {
		httpx.Fail(w, http.StatusBadRequest, "请使用带时区的起止时间，结束时间不能早于开始时间")
		return
	}
	if from != nil {
		args = append(args, from.UTC())
		preds = append(preds, fmt.Sprintf("c.created_at >= $%d", len(args)))
	}
	if to != nil {
		args = append(args, to.UTC())
		preds = append(preds, fmt.Sprintf("c.created_at <= $%d", len(args)))
	}
	limit := 50
	if q.Has("limit") {
		v, convErr := strconv.Atoi(strings.TrimSpace(q.Get("limit")))
		if convErr != nil || v <= 0 {
			httpx.Fail(w, http.StatusBadRequest, "分页数量参数无效")
			return
		}
		limit = min(v, 500)
	}
	offset := 0
	if q.Has("offset") {
		v, convErr := strconv.Atoi(strings.TrimSpace(q.Get("offset")))
		if convErr != nil || v < 0 {
			httpx.Fail(w, http.StatusBadRequest, "偏移量参数无效")
			return
		}
		offset = v
	}
	where := ""
	if len(preds) > 0 {
		where = " AND " + strings.Join(preds, " AND ")
	}
	var cursor callCursor
	before := q.Get("before")
	if q.Has("before") {
		if before == "" || q.Has("offset") || len(before) > 4096 || httpx.DecodeCursor(before, &cursor) != nil ||
			!validGatewayPathID(cursor.ID) || cursor.At.IsZero() || cursor.Total <= 0 ||
			cursor.encode(p, actor, where, args) != before {
			httpx.Fail(w, http.StatusBadRequest, "调用记录游标无效")
			return
		}
	}
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	items := []UnifiedCallView{}
	var total int
	e = s.runEnvTx(ctx, tx, p, false, func(_ string) error {
		query, params := where, args
		if before == "" {
			if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM gateway_calls c WHERE true"+where, args...).Scan(&total); err != nil {
				return err
			}
		} else {
			total = cursor.Total
			query += fmt.Sprintf(" AND (c.created_at,c.id)<($%d,$%d)", len(params)+1, len(params)+2)
			params = append(params, cursor.At, cursor.ID)
		}
		query += fmt.Sprintf(" ORDER BY c.created_at DESC, c.id DESC LIMIT $%d OFFSET $%d", len(params)+1, len(params)+2)
		var err error
		items, err = scanUnifiedCalls(ctx, tx, query, append(params, limit+1, offset)...)
		return err
	})
	if errors.Is(e, ErrEnvNotInitialized) {
		e = nil
	}
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	resp := map[string]any{"total": total, "limit": limit, "offset": offset}
	if len(items) > limit {
		items = items[:limit]
		last := items[limit-1]
		next := callCursor{At: last.CreatedAt.UTC(), ID: last.ID, Total: total}
		resp["next"] = next.encode(p, actor, where, args)
	}
	resp["items"] = items
	w.Header().Set("Cache-Control", "private, no-store")
	httpx.WriteJSON(w, 200, resp)
}

func (s *NativeService) getCallAPI(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, ""); !ok {
		return
	}
	ctx, p, id := r.Context(), r.PathValue("project"), r.PathValue("id")
	if !validGatewayPathID(id) {
		httpx.Fail(w, 404, "调用记录不存在")
		return
	}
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
	w.Header().Set("Cache-Control", "private, no-store")
	httpx.WriteJSON(w, 200, item)
}

func authorizeExternalCaller(rule resolvedRule, subjectType string, actor httpx.Actor, envAppID string, claims []string) error {
	// A caller header is only a consistency check. Do not let the first of
	// multiple claims hide a conflicting value in either dispatcher.
	if len(claims) > 1 {
		return &httpx.ReleaseError{Status: 403, Message: "请勿重复声明调用方应用"}
	}
	var claimedCallerApp string
	if len(claims) == 1 {
		claimedCallerApp = strings.TrimSpace(claims[0])
	}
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
	var body json.RawMessage
	var e error
	if r.Method == "POST" {
		body, e = io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if e != nil || !json.Valid(body) {
			httpx.FailField(w, "body", "调用需要 1 MiB 以内的 JSON")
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
	var validation httpx.FieldErrors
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
		if err := authorizeExternalCaller(rule, callerType, a, envAppID, r.Header.Values("X-Caller-App")); err != nil {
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
		dest, timeout, err = resolveTargetURL(ctx, tx, fallback, addr, rule.UpstreamAlias)
		if err != nil {
			var de dispatchError
			if errors.As(err, &de) {
				status := de.status
				msg := de.message
				if status == 403 {
					// Say which registration is missing: the alias, or an
					// upstream covering the router's address.
					status = 503
					msg = "上游服务 " + rule.UpstreamAlias + " 未登记或已停用"
					if rule.UpstreamAlias == "" {
						msg = "转发地址不在已登记的上游服务下，需先在上游服务里登记"
					}
				}
				httpErr = &httpx.ReleaseError{Status: status, Message: msg}
				return nil
			}
			return err
		}
		params, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			validation.Add("query", "查询参数无效")
			return nil
		}
		if rule.StrictQueryKeys {
			allowed := map[string]bool{}
			for _, k := range rule.QueryKeys {
				allowed[k] = true
			}
			for k, v := range params {
				if !allowed[k] || len(v) != 1 || len(v[0]) > 2048 {
					validation.Add("query", "请求含未登记、重复或过长的查询参数")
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
					if de.status == http.StatusUnprocessableEntity {
						validation.Add("parameters", de.message)
						return nil
					}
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
	if validation.Any() {
		httpx.FailFields(w, validation.List())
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
		if delivered && code >= 200 && code < 400 {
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
