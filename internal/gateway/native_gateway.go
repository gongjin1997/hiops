package gateway

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/lib/pq"
	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/store"
)

var gatewaySlug = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)

func gatewayDBError(w http.ResponseWriter, e error) {
	var p *pq.Error
	if errors.As(e, &p) {
		switch p.Code {
		case "23505":
			httpx.Fail(w, 409, "名称、资产标识或独占分配发生冲突")
			return
		case "23503", "23514":
			httpx.Fail(w, 422, "引用的对象、拓扑树或输入无效")
			return
		}
	}
	httpx.ChangeHTTP(w, e)
}

// NativeService owns native gateway rules, rate limiting, upstream proxying, and call projection.
type NativeService struct {
	DB                   *sql.DB
	Routes               *httpx.RouteRegistry
	LegacyAPIV1Prefix    string
	Upstreams            map[string]*url.URL
	Client               *http.Client
	ProjectAuth          func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool)
	ProjectLegacyRuntime func(context.Context, *sql.Tx, string, func(appID string) error) error
}

func validGatewayLabel(v string) bool { return strings.TrimSpace(v) != "" && len(v) <= 150 }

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

type NativeRuleInput struct {
	ID, Name, Service, Method, Path string
	QueryKeys                       []string
	PerMinute, Revision             int
	Enabled, Default                bool
}
type gatewayRule struct {
	ID, Service, Method, Path string
	Keys                      []string
	Limit                     int
	Enabled                   bool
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
		if e != nil || !gatewaySlug.MatchString(k) || !validUpstreamURL(u) || u.RawQuery != "" || u.RawPath != "" || strings.Contains(u.Path, "..") {
			return nil, errors.New("上游服务需要有效别名与固定 HTTPS 地址，本机支持回环 HTTP")
		}
		out[k] = u
	}
	return out, nil
}
func validUpstreamURL(u *url.URL) bool {
	if u.User != nil || u.Host == "" || u.Fragment != "" {
		return false
	}
	return u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1")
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
			if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' || r == '~') {
				return false
			}
		}
	}
	return true
}
func (s *NativeService) RegisterNativeRoutes(m *http.ServeMux) {
	p := "/environments/{project}/gateway"
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p, Permission: iam.PermGatewayRuleRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.gatewayRead)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "POST", Pattern: p + "/rules", Permission: iam.PermGatewayRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.gatewaySave)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "GET", Pattern: p + "/invoke/{rule}", Permission: iam.PermGatewayRuleRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.gatewayInvoke)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: "POST", Pattern: p + "/invoke/{rule}", Permission: iam.PermGatewayRuleWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.gatewayInvoke)
}
func (s *NativeService) gatewayRead(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	ctx, p := r.Context(), r.PathValue("project")
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	rules, e := store.ProjectRows(ctx, tx, `SELECT r.id,r.name,r.service,r.method,r.fixed_path AS path,r.query_keys AS "queryKeys",r.per_minute AS "perMinute",r.enabled,r.revision,EXISTS(SELECT 1 FROM gateway_defaults d WHERE d.project_id=r.project_id AND d.rule_id=r.id) AS "default" FROM gateway_rules r WHERE r.project_id=$1 ORDER BY r.name`, p)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	calls, e := store.ProjectRows(ctx, tx, `SELECT c.id,r.name,c.status,c.upstream_status AS "upstreamStatus",c.elapsed_ms AS "elapsedMs",c.created_at AS "createdAt" FROM gateway_calls c JOIN gateway_rules r ON(r.project_id,r.id)=(c.project_id,c.rule_id) WHERE c.project_id=$1 ORDER BY c.created_at DESC,c.id DESC LIMIT 100`, p)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	aliases := []string{}
	for k := range s.Upstreams {
		aliases = append(aliases, k)
	}
	sort.Strings(aliases)
	httpx.WriteJSON(w, 200, map[string]any{"rules": rules, "calls": calls, "services": aliases})
}
func (s *NativeService) gatewaySave(w http.ResponseWriter, r *http.Request) {
	a, ok := s.ProjectAuth(w, r, "admin")
	if !ok {
		return
	}
	var in NativeRuleInput
	if !httpx.Decode(w, r, &in) {
		return
	}
	if !validGatewayLabel(in.Name) || s.Upstreams[in.Service] == nil || !validFixedPath(in.Path) || (in.Method != "GET" && in.Method != "POST") || in.PerMinute < 1 || in.PerMinute > 6000 || len(in.QueryKeys) > 32 || in.Default && !in.Enabled {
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
	keys, _ := json.Marshal(in.QueryKeys)
	ctx, p := r.Context(), r.PathValue("project")
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	if e = store.AuthorizeChange(ctx, tx, p, a.ID, "admin", &httpx.ReleaseError{Status: 403, Message: "无权执行当前变更操作"}); e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	rev := 1
	if in.ID == "" {
		if in.Revision != 0 {
			httpx.Fail(w, 409, "新规则的修订须为零")
			return
		}
		in.ID = store.UID()
		_, e = tx.ExecContext(ctx, "INSERT INTO gateway_rules(project_id,id,name,service,method,fixed_path,query_keys,per_minute,enabled) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)", p, in.ID, in.Name, in.Service, in.Method, in.Path, string(keys), in.PerMinute, in.Enabled)
	} else {
		e = tx.QueryRowContext(ctx, "UPDATE gateway_rules SET name=$3,service=$4,method=$5,fixed_path=$6,query_keys=$7,per_minute=$8,enabled=$9,revision=revision+1 WHERE project_id=$1 AND id=$2 AND revision=$10 RETURNING revision", p, in.ID, in.Name, in.Service, in.Method, in.Path, string(keys), in.PerMinute, in.Enabled, in.Revision).Scan(&rev)
	}
	if errors.Is(e, sql.ErrNoRows) {
		httpx.Fail(w, 409, "规则不存在或修订已变化")
		return
	}
	if e != nil {
		gatewayDBError(w, e)
		return
	}
	if in.Default {
		_, e = tx.ExecContext(ctx, "INSERT INTO gateway_defaults VALUES($1,$2) ON CONFLICT(project_id) DO UPDATE SET rule_id=excluded.rule_id", p, in.ID)
	} else {
		_, e = tx.ExecContext(ctx, "DELETE FROM gateway_defaults WHERE project_id=$1 AND rule_id=$2", p, in.ID)
	}
	if e == nil {
		e = s.mirrorRule(ctx, tx, p, a.ID, in)
	}
	if e == nil {
		e = audit.Record(ctx, tx, p, a.ID, "gateway.rule", in.ID)
	}
	if e == nil {
		e = tx.Commit()
	}
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	httpx.WriteJSON(w, 200, map[string]any{"id": in.ID, "revision": rev})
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
	ctx, p, id := r.Context(), r.PathValue("project"), r.PathValue("rule")
	var body []byte
	var e error
	if r.Method == "POST" {
		body, e = io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if e != nil || !json.Valid(body) {
			httpx.Fail(w, 422, "调用需要 1 MiB 以内的 JSON")
			return
		}
	}
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	if e = store.AuthorizeChange(ctx, tx, p, a.ID, role, &httpx.ReleaseError{Status: 403, Message: "无权执行当前变更操作"}); e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	if id == "default" {
		e = tx.QueryRowContext(ctx, "SELECT rule_id FROM gateway_defaults WHERE project_id=$1", p).Scan(&id)
		if e != nil {
			httpx.ChangeHTTP(w, e)
			return
		}
	}
	var g gatewayRule
	var keys []byte
	e = tx.QueryRowContext(ctx, "SELECT id,service,method,fixed_path,query_keys,per_minute,enabled FROM gateway_rules WHERE project_id=$1 AND id=$2", p, id).Scan(&g.ID, &g.Service, &g.Method, &g.Path, &keys, &g.Limit, &g.Enabled)
	if e != nil {
		httpx.ChangeHTTP(w, e)
		return
	}
	if !g.Enabled {
		httpx.Fail(w, 409, "接口规则已停用")
		return
	}
	if g.Method != r.Method {
		w.Header().Set("Allow", g.Method)
		httpx.Fail(w, 405, "方法与已登记规则不符")
		return
	}
	origin := s.Upstreams[g.Service]
	if origin == nil {
		httpx.Fail(w, 503, "上游别名尚未配置")
		return
	}
	if e = json.Unmarshal(keys, &g.Keys); e != nil {
		httpx.InternalError(w, e)
		return
	}
	allowed := map[string]bool{}
	for _, k := range g.Keys {
		allowed[k] = true
	}
	params, e := url.ParseQuery(r.URL.RawQuery)
	if e != nil {
		httpx.Fail(w, 422, "查询参数无效")
		return
	}
	for k, v := range params {
		if !allowed[k] || len(v) != 1 || len(v[0]) > 2048 {
			httpx.Fail(w, 422, "请求含未登记或重复的参数")
			return
		}
	}
	var used int
	e = tx.QueryRowContext(ctx, `INSERT INTO gateway_counts VALUES($1,$2,$3,date_trunc('minute',now()),1) ON CONFLICT(project_id,rule_id,principal,minute) DO UPDATE SET n=gateway_counts.n+1 WHERE gateway_counts.n<$4 RETURNING n`, p, id, a.ID, g.Limit).Scan(&used)
	if errors.Is(e, sql.ErrNoRows) {
		w.Header().Set("Retry-After", "60")
		httpx.Fail(w, 429, "该账号的分钟调用限额已用完")
		return
	}
	call := store.UID()
	if e == nil {
		_, e = tx.ExecContext(ctx, "INSERT INTO gateway_calls(id,project_id,rule_id,principal) VALUES($1,$2,$3,$4)", call, p, id, a.ID)
	}
	if e == nil {
		e = tx.Commit()
	}
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	dest := *origin
	dest.Path = strings.TrimRight(origin.Path, "/") + g.Path
	dest.RawQuery = params.Encode()
	code, up, kind, result := s.callGateway(ctx, r.Method, dest.String(), call, body)
	logCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	e = s.finishGatewayCall(logCtx, p, id, call, g.Method, g.Path, code, up, result != nil)
	w.Header().Set("X-Relay-Call", call)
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
func (s *NativeService) callGateway(ctx context.Context, method, dest, call string, body []byte) (code, up int, kind string, out []byte) {
	code = 502
	req, e := http.NewRequestWithContext(ctx, method, dest, bytes.NewReader(body))
	if e != nil {
		return
	}
	req.Header.Set("Accept", "application/json, text/plain")
	req.Header.Set("X-Relay-Call", call)
	if method == "POST" {
		req.Header.Set("Content-Type", "application/json")
	}
	res, e := s.Client.Do(req)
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
