package gateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/recordformat"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
	"hiops/internal/httpx"

	"hiops/internal/iam/perm"
	"hiops/internal/outbound"
)

const DispatchPrefix = httpx.LegacyPrefix + "/runtime/api/"

// DispatchSchema retains Migration v51 DDL for checksum compatibility;
// Migration v119 consolidates rate counters into gateway_rate_counters.
const DispatchSchema = `CREATE TABLE legacy_runtime_rate(app_id text NOT NULL,api_id text NOT NULL,unit text NOT NULL,period bigint NOT NULL,hits integer NOT NULL,
 PRIMARY KEY(app_id,api_id,unit));`

type dispatcher struct {
	db       *sql.DB
	origins  map[string]*url.URL
	defaults func(context.Context) map[string]*url.URL
	client   *http.Client
}
type dispatchError struct {
	status  int
	message string
}

func (e dispatchError) Error() string { return e.message }
func val(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// RegisteredUpstreamEndpoints collects host:port endpoints from platform/startup
// origins ONLY (方案 3.9 / 问题 24: environment-level gateway_upstreams rows are
// never treated as platform-registered endpoints).
func RegisteredUpstreamEndpoints(_ context.Context, _ *sql.DB, origins map[string]*url.URL) []string {
	out := make([]string, 0, len(origins))
	for _, u := range origins {
		if u != nil {
			if ep := outbound.EndpointFromURL(u.String()); ep != "" {
				out = append(out, ep)
			}
		}
	}
	return out
}

func mergeFallbackUpstreams(static map[string]*url.URL, dynamic map[string]*url.URL) map[string]*url.URL {
	if len(dynamic) == 0 {
		return static
	}
	merged := make(map[string]*url.URL, len(static)+len(dynamic))
	for k, v := range static {
		if v != nil {
			merged[k] = v
		}
	}
	for k, v := range dynamic {
		if v != nil {
			merged[k] = v
		}
	}
	return merged
}

func RegisterDispatch(mux *http.ServeMux, db *sql.DB, origins map[string]*url.URL, wrap func(http.Handler) http.Handler, dynamicDefaults ...func(context.Context) map[string]*url.URL) {
	RegisterDispatchWithTLS(mux, db, origins, wrap, nil, dynamicDefaults...)
}

// RegisterDispatchWithTLS registers the legacy /runtime/api dispatcher with an optional TLS config (used by TLS tests).
func RegisterDispatchWithTLS(mux *http.ServeMux, db *sql.DB, origins map[string]*url.URL, wrap func(http.Handler) http.Handler, tlsCfg *tls.Config, dynamicDefaults ...func(context.Context) map[string]*url.URL) {
	var defaultsFn func(context.Context) map[string]*url.URL
	if len(dynamicDefaults) > 0 {
		defaultsFn = dynamicDefaults[0]
	}
	opts := []outbound.ClientOption{outbound.WithUseLastResponse()}
	if tlsCfg != nil {
		opts = append(opts, outbound.WithTLSConfig(tlsCfg))
	}
	client := outbound.NewClient(nil, outbound.Purpose{
		Name:            "gateway-upstream",
		PlatformPurpose: "gateway_upstream",
		RegisteredFunc: func(ctx context.Context) []string {
			return RegisteredUpstreamEndpoints(ctx, nil, origins)
		},
	}, 5*time.Minute, opts...)
	d := dispatcher{db: db, origins: origins, defaults: defaultsFn, client: client}
	for _, route := range []string{"checkOut", "routerCheckOut", "{resource...}"} {
		var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { d.serve(w, r, route) })
		if wrap != nil {
			h = wrap(h)
		}
		mux.Handle(DispatchPrefix+route, h)
	}
}

type dispatchInput struct {
	URL          string          `json:"url"`
	Method       string          `json:"method"`
	Body         string          `json:"bodyContent"`
	BodyList     json.RawMessage `json:"bodyList"`
	APIID        string          `json:"apiId"`
	Params       []dispatchPair  `json:"newParas"`
	Headers      []dispatchPair  `json:"newHeaders"`
	RouteHeaders []dispatchPair  `json:"newHead"`
}
type dispatchPair struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}
type dispatchRequest struct {
	target   *url.URL
	timeout  time.Duration
	method   string
	body     []byte
	headers  http.Header
	vars     map[string]any
	id       string
	ruleName string
	limit    *rateRejection
}

type rateRejection struct {
	unit      string
	max, last int64
}

func (d dispatcher) serve(w http.ResponseWriter, r *http.Request, mode string) {
	w.Header().Set("Cache-Control", "no-store")
	start := time.Now()
	id := uuid()
	call, err := d.prepare(r, mode)
	var raw []byte
	status := 0
	upstreamStatus := 0
	media := ""
	attempted := false
	reqPath := ""
	if call.target != nil {
		reqPath = call.target.EscapedPath()
	}
	if err == nil {
		reqCtx := r.Context()
		var cancel context.CancelFunc
		timeout := call.timeout
		if timeout <= 0 {
			timeout = time.Duration(defaultUpstreamTimeoutMs) * time.Millisecond
		}
		reqCtx, cancel = context.WithTimeout(reqCtx, timeout)
		defer cancel()
		req, e := http.NewRequestWithContext(reqCtx, call.method, call.target.String(), bytes.NewReader(call.body))
		if e != nil {
			err = dispatchError{400, "转发请求无效"}
		} else {
			req.Header = call.headers
			if mode != "checkOut" {
				callerType := dispatchCallerType(r)
				appToRecord := r.Header.Get("appid")
				if callerType == perm.SubjectServiceAccount {
					appToRecord = ""
				}
				if e = NewStore(d.db).beginRequestInfo(r.Context(), id, r.PathValue("project"), appToRecord, callerType, r.Header.Get("userid"), call.id, call.ruleName, call.method, reqPath, start); e != nil {
					http.Error(w, "无法登记调用，未请求上游", http.StatusServiceUnavailable)
					return
				}
			}
			// Keep the ID visible if recording the outcome fails after dispatch.
			w.Header().Set(httpx.CanonicalCallIDHeader, id)
			req.Header.Set("X-Relay-Call", id)
			attempted = true
			res, e := d.client.Do(req)
			if e != nil {
				err = dispatchError{502, "上游服务未应答"}
			} else {
				status = res.StatusCode
				upstreamStatus = res.StatusCode
				media = res.Header.Get("Content-Type")
				raw, e = io.ReadAll(io.LimitReader(res.Body, (8<<20)+1))
				res.Body.Close()
				if e != nil || len(raw) > 8<<20 {
					err = dispatchError{502, "上游响应超出限制或读取失败"}
				}
			}
		}
	}
	if err != nil {
		var local dispatchError
		if errors.As(err, &local) {
			status = local.status
		} else {
			status = 500
		}
		media = "application/json"
		msg := "路由数据操作失败"
		if local.message != "" {
			msg = local.message
		}
		raw, _ = json.Marshal(map[string]any{"code": "201", "msg": msg})
	}
	if mode == "checkOut" && err == nil {
		var object map[string]any
		if json.Unmarshal(raw, &object) != nil || object == nil {
			object = map[string]any{"msg": string(raw)}
		}
		object["statusCode"] = status
		raw, _ = json.Marshal(object)
		media = "application/json"
	}
	if mode == "routerCheckOut" && err == nil && !json.Valid(raw) {
		raw, _ = json.Marshal(map[string]any{"status": status, "data": string(raw)})
		media = "application/json"
	}
	// Record the actual status and duration in the same environment. The audit
	// excludes tokens and user payloads while preserving the queryable trace ID.
	if call.id != "" || mode == "checkOut" {
		logRequest := mode != "checkOut" && (attempted || call.limit != nil)
		if e := d.record(r, call, id, start, status, upstreamStatus, mode != "{resource...}", mode == "routerCheckOut", logRequest); e != nil {
			http.Error(w, "执行结果记录失败，请核对上游执行记录", 500)
			return
		}
		// A rate limit has no upstream attempt but does have a receipt.
		// Expose it only after commit. Authorization failures have no receipt.
		if logRequest && call.limit != nil {
			w.Header().Set(httpx.CanonicalCallIDHeader, id)
		}
	}
	if strings.HasPrefix(strings.ToLower(media), "application/json") {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
	} else {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	}
	w.WriteHeader(status)
	if r.Method != "HEAD" {
		_, _ = w.Write(raw)
	}
}
func (d dispatcher) prepare(r *http.Request, mode string) (dispatchRequest, error) {
	out := dispatchRequest{method: r.Method, headers: http.Header{"Accept": []string{"application/json"}}}
	raw, e := io.ReadAll(io.LimitReader(r.Body, (1<<20)+1))
	if e != nil || len(raw) > 1<<20 {
		return out, dispatchError{400, "请求体超出限制"}
	}
	var in dispatchInput
	if mode != "{resource...}" {
		if json.Unmarshal(raw, &in) != nil {
			return out, dispatchError{400, "测试参数格式错误"}
		}
	}
	if content := r.Header.Get("Content-Type"); content != "" {
		out.headers.Set("Content-Type", content)
	}
	target := ""
	query := r.URL.Query()
	var rules []Parameter
	var upstreamAlias string
	var isLimit bool
	var perMin, perHour, perDay int
	if mode == "checkOut" {
		out.id = in.APIID
		out.method = strings.ToUpper(in.Method)
		target = in.URL
		out.body = []byte(in.Body)
	} else {
		key := r.Header.Get("appKey")
		if key == "" {
			return out, dispatchError{400, "请提供请求头 appKey"}
		}
		var rule resolvedRule
		rule, target, e = d.rule(r, key)
		if e != nil {
			return out, e
		}
		out.id = rule.ID
		upstreamAlias = rule.UpstreamAlias
		out.ruleName = rule.Name
		out.method = strings.ToUpper(rule.Method)
		out.body = raw
		out.vars = rule.URIVariables
		rules = rule.Parameters
		isLimit, perMin, perHour, perDay = rule.IsLimit, rule.PerMinute, rule.PerHour, rule.PerDay
		if mode == "routerCheckOut" {
			out.body = in.BodyList
			if len(out.body) > 0 && out.body[0] == '"' {
				var text string
				if json.Unmarshal(out.body, &text) == nil {
					out.body = []byte(text)
				}
			}
			in.Headers = in.RouteHeaders
		}
	}
	switch out.method {
	case "GET", "POST", "PUT", "DELETE", "PATCH", "HEAD":
	default:
		return out, dispatchError{400, "请求类型无效"}
	}
	if (mode != "{resource...}" || out.method != "GET" && out.method != "HEAD") && r.Header.Get("X-HiOPS-Role") == "viewer" {
		return out, dispatchError{403, "需要环境操作权限"}
	}
	effOrigins := d.origins
	if d.defaults != nil {
		effOrigins = mergeFallbackUpstreams(d.origins, d.defaults(r.Context()))
	}
	u, timeout, err := resolveTargetURL(r.Context(), d.db, effOrigins, target, upstreamAlias)
	if err != nil {
		return out, err
	}
	out.timeout = timeout
	params := u.Query()
	for k, v := range query {
		for _, v := range v {
			params.Add(k, v)
		}
	}
	for _, p := range in.Params {
		if p.Name != "" {
			params.Set(p.Name, p.Value)
		}
	}
	for _, p := range in.Headers {
		if err = dispatchHeader(out.headers, p.Name, p.Value); err != nil {
			return out, err
		}
	}
	out.body, err = applyParameters(r, out.headers, params, out.body, rules)
	if err != nil {
		return out, err
	}
	if err = substituteURIVariables(r, u, out.vars); err != nil {
		return out, err
	}
	u.RawQuery = params.Encode()
	u.RawPath = ""
	out.target = u
	out.headers.Set("appid", r.Header.Get("appid"))
	out.headers.Set("userid", r.Header.Get("userid"))
	if isLimit {
		out.limit, err = d.reserve(r.Context(), r.Header.Get("appid"), out.id, perMin, perHour, perDay)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

type parameterAction int

const (
	paramActionMapping parameterAction = iota + 1
	paramActionStatic
)

type resolvedParameter struct {
	action          parameterAction
	sourceLocation  string
	sourceKey       string
	targetLocation  string
	targetKey       string
	staticValue     string
	skipWhenMissing bool
	preserveMulti   bool
}

func isParamLocation(v string) bool {
	return v == "header" || v == "parameter" || v == "body"
}

// resolveParameter converts both console parameter mappings (type="query" / "header" /
// explicit "static") and legacy stored gateway parameter rules (type="mapping" / "config" / "")
// into one deterministic execution specification without guessing unknown or ambiguous forms.
func resolveParameter(p Parameter) (resolvedParameter, error) {
	typ := strings.ToLower(strings.TrimSpace(val(p.Type)))
	src := strings.TrimSpace(val(p.Source))
	dst := strings.TrimSpace(val(p.Target))
	rawName := val(p.Name)
	name := strings.TrimSpace(rawName)
	rawVal := val(p.Value)

	switch typ {
	case "query":
		if src == "" || dst == "" {
			return resolvedParameter{}, dispatchError{422, "查询参数映射需要同时填写源参数名和目标参数名"}
		}
		if strings.TrimSpace(rawVal) != "" {
			return resolvedParameter{}, dispatchError{422, "查询参数映射不支持同时填写静态值"}
		}
		if strings.ContainsAny(src+dst, "\r\n\x00") {
			return resolvedParameter{}, dispatchError{422, "查询参数映射包含无效控制字符"}
		}
		return resolvedParameter{
			action:          paramActionMapping,
			sourceLocation:  "parameter",
			sourceKey:       src,
			targetLocation:  "parameter",
			targetKey:       dst,
			skipWhenMissing: true,
			preserveMulti:   true,
		}, nil

	case "header":
		if src == "" || dst == "" {
			return resolvedParameter{}, dispatchError{422, "请求头映射需要同时填写源请求头和目标请求头"}
		}
		if strings.TrimSpace(rawVal) != "" {
			return resolvedParameter{}, dispatchError{422, "请求头映射不支持同时填写静态值"}
		}
		if forbiddenOutbound(src) {
			return resolvedParameter{}, dispatchError{403, "受保护请求头不能参与转发"}
		}
		if forbiddenOutbound(dst) || strings.ContainsAny(src+dst, "\r\n\x00") {
			return resolvedParameter{}, dispatchError{403, "请求头不能参与转发"}
		}
		return resolvedParameter{
			action:          paramActionMapping,
			sourceLocation:  "header",
			sourceKey:       src,
			targetLocation:  "header",
			targetKey:       dst,
			skipWhenMissing: true,
		}, nil

	case "mapping":
		if !isParamLocation(src) || !isParamLocation(dst) {
			return resolvedParameter{}, dispatchError{422, "mapping 参数映射的 source 与 target 仅支持 header、parameter、body"}
		}
		targetKey := strings.TrimSpace(rawVal)
		if name == "" || targetKey == "" {
			return resolvedParameter{}, dispatchError{422, "mapping 参数映射需要同时填写源键 name 和目标键 value"}
		}
		if src == "header" && forbiddenOutbound(rawName) {
			return resolvedParameter{}, dispatchError{403, "受保护请求头不能参与转发"}
		}
		if dst == "header" && (forbiddenOutbound(targetKey) || strings.ContainsAny(targetKey, "\r\n\x00")) {
			return resolvedParameter{}, dispatchError{403, "请求头不能参与转发"}
		}
		if strings.ContainsAny(rawName+targetKey, "\r\n\x00") {
			return resolvedParameter{}, dispatchError{422, "参数映射键名包含无效控制字符"}
		}
		return resolvedParameter{
			action:          paramActionMapping,
			sourceLocation:  src,
			sourceKey:       rawName,
			targetLocation:  dst,
			targetKey:       targetKey,
			skipWhenMissing: false,
		}, nil

	case "config", "", "static":
		if !isParamLocation(dst) || name == "" {
			if typ == "static" {
				return resolvedParameter{}, dispatchError{422, "静态参数需明确目标位置（header、parameter、body）及参数名 name"}
			}
			return resolvedParameter{}, dispatchError{422, "静态参数配置需指定有效目标位置（header、parameter、body）及参数名 name"}
		}
		if dst == "header" && (forbiddenOutbound(rawName) || strings.ContainsAny(rawName+rawVal, "\r\n\x00")) {
			return resolvedParameter{}, dispatchError{403, "请求头不能参与转发"}
		}
		if strings.ContainsAny(rawName, "\r\n\x00") {
			return resolvedParameter{}, dispatchError{422, "静态参数名称包含无效控制字符"}
		}
		return resolvedParameter{
			action:         paramActionStatic,
			targetLocation: dst,
			targetKey:      rawName,
			staticValue:    rawVal,
		}, nil

	default:
		return resolvedParameter{}, dispatchError{422, "不支持的参数映射类型，仅支持 query、header、mapping、config、static"}
	}
}

func applyParameters(r *http.Request, headers http.Header, params url.Values, body []byte, rules []Parameter) ([]byte, error) {
	for _, p := range rules {
		spec, err := resolveParameter(p)
		if err != nil {
			return body, err
		}
		value := spec.staticValue
		var multiVals []string
		if spec.action == paramActionMapping {
			value = ""
			switch spec.sourceLocation {
			case "header":
				if forbiddenOutbound(spec.sourceKey) {
					return body, dispatchError{403, "受保护请求头不能参与转发"}
				}
				if spec.skipWhenMissing && len(r.Header.Values(spec.sourceKey)) == 0 {
					continue
				}
				value = r.Header.Get(spec.sourceKey)
			case "parameter":
				vals, present := params[spec.sourceKey]
				if spec.skipWhenMissing && !present {
					continue
				}
				if len(vals) > 0 {
					value = vals[0]
					if spec.preserveMulti {
						multiVals = append([]string(nil), vals...)
					}
				}
			case "body":
				var doc map[string]any
				found := false
				if json.Unmarshal(body, &doc) == nil {
					if v, ok := doc[spec.sourceKey]; ok {
						value = fmt.Sprint(v)
						found = true
					}
				}
				if spec.skipWhenMissing && !found {
					continue
				}
			}
		}
		switch spec.targetLocation {
		case "header":
			if err := dispatchHeader(headers, spec.targetKey, value); err != nil {
				return body, err
			}
		case "parameter":
			if spec.targetKey != "" {
				if len(multiVals) > 0 {
					params[spec.targetKey] = multiVals
				} else {
					params.Set(spec.targetKey, value)
				}
			}
		case "body":
			var doc map[string]any
			if len(body) > 0 && json.Unmarshal(body, &doc) != nil {
				return body, dispatchError{400, "映射请求体需要JSON对象"}
			}
			if doc == nil {
				doc = map[string]any{}
			}
			doc[spec.targetKey] = value
			body, _ = json.Marshal(doc)
		}
	}
	return body, nil
}

func substituteURIVariables(r *http.Request, u *url.URL, vars map[string]any) error {
	for _, token := range uriField.FindAllString(u.Path, -1) {
		name := strings.Trim(token, "{}")
		value := ""
		if v, ok := vars[name]; ok {
			value = fmt.Sprint(v)
		}
		if value == "" && !forbiddenOutbound(name) {
			value = r.Header.Get(name)
		}
		if value == "" || strings.ContainsAny(value, "/?#\\") || value == "." || value == ".." {
			return dispatchError{400, "缺少或无效的路由变量 " + name}
		}
		u.Path = strings.ReplaceAll(u.Path, token, value)
	}
	return nil
}

var uriField = regexp.MustCompile(`\{[A-Za-z0-9_.-]+\}`)

func forbiddenOutbound(name string) bool {
	switch strings.ToLower(name) {
	case "authorization", "proxy-authorization", "cookie", "set-cookie", "host", "connection", "content-length", "transfer-encoding", "appid", "userid", "runtime", "appkey", "x-forwarded-for", "forwarded":
		return true
	}
	lower := strings.ToLower(name)
	namespace := recordformat.V1().Receipt.Provider
	owner, role, _ := strings.Cut(lower, "-")
	field, _, hasSuffix := strings.Cut(strings.TrimPrefix(lower, "x-"), "-")
	return strings.HasPrefix(lower, "x-hiops-") || owner == namespace && role == "role" || strings.HasPrefix(lower, "x-") && hasSuffix && field == namespace
}
func dispatchHeader(h http.Header, name, value string) error {
	if name == "" {
		return nil
	}
	if forbiddenOutbound(name) || strings.ContainsAny(name+value, "\r\n") {
		return dispatchError{403, "请求头不能参与转发"}
	}
	h.Set(name, value)
	return nil
}

func resolveTargetURL(ctx context.Context, db database, fallback map[string]*url.URL, raw, upstreamAlias string) (*url.URL, time.Duration, error) {
	parsed, err := url.Parse(raw)
	if err != nil || raw == "" || parsed.User != nil || parsed.Fragment != "" {
		return nil, 0, dispatchError{400, "无效的服务地址"}
	}
	if !parsed.IsAbs() && parsed.Host != "" {
		return nil, 0, dispatchError{400, "无效的相对地址"}
	}
	origins, err := ResolveUpstreams(ctx, db, fallback)
	if err != nil {
		return nil, 0, err
	}
	for alias, resolved := range origins {
		// A router may add a prefix, but cannot silently select another upstream.
		if upstreamAlias != "" && alias != upstreamAlias {
			continue
		}
		base := resolved.URL
		var endpoint url.URL
		switch {
		case parsed.Scheme == "svc" && parsed.Host == alias:
			endpoint = *base
			endpoint.Path = strings.TrimRight(base.Path, "/") + "/" + strings.TrimLeft(parsed.Path, "/")
			endpoint.RawQuery = parsed.RawQuery
		case parsed.IsAbs() && strings.EqualFold(parsed.Host, base.Host) && strings.EqualFold(parsed.Scheme, base.Scheme):
			endpoint = *parsed
		default:
			continue
		}
		clean := path.Clean(endpoint.Path)
		prefix := strings.TrimRight(base.Path, "/")
		if prefix != "" && clean != prefix && !strings.HasPrefix(clean, prefix+"/") {
			continue
		}
		if strings.Contains(endpoint.Path, "\\") || (path.Clean(endpoint.Path) != strings.TrimRight(endpoint.Path, "/") && endpoint.Path != "/") {
			return nil, 0, dispatchError{400, "路径格式无效"}
		}
		return &endpoint, resolved.Timeout, nil
	}
	return nil, 0, dispatchError{403, "该服务地址未登记为允许的上游"}
}

type resolvedRule struct {
	ID                  string
	Name                string
	AppID               string
	UpstreamAlias       string
	RouterID            string
	RouterURL           string
	Method              string
	TargetURL           string
	FixedPath           string
	QueryKeys           []string
	StrictQueryKeys     bool
	URIVariables        map[string]any
	Parameters          []Parameter
	IsLimit             bool
	PerMinute           int
	PerHour             int
	PerDay              int
	NeedAuthorize       bool
	AuthAppIDs          []map[string]*string
	AuthServiceAccounts []string
	Enabled             bool
}

// Keep dynamic default references distinct from pinned router IDs at save and dispatch.
const routerSelector = "rule_kind='router' AND enabled AND (($1='default' AND is_default) OR ($1<>'default' AND id=$1))"

func resolveRuleAddress(ctx context.Context, db database, rule resolvedRule) (string, error) {
	address := rule.TargetURL
	if address == "" {
		address = rule.FixedPath
	}
	if rule.RouterID != "" {
		// Native saves also materialize svc://alias/path for compatibility. A
		// router prefixes only the fixed path, never a nested service URL.
		if rule.UpstreamAlias != "" && address == "svc://"+rule.UpstreamAlias+rule.FixedPath {
			address = rule.FixedPath
		}
		var prefix, domain string
		err := db.QueryRowContext(ctx, `
SELECT coalesce(url_type,''), coalesce(domain_name,'')
FROM gateway_rules
WHERE `+routerSelector+` LIMIT 1`, rule.RouterID).Scan(&prefix, &domain)
		if err != nil {
			return "", dispatchError{400, "找不到路由服务"}
		}
		if norm, ok := normalizeRouterURLType(prefix); ok {
			prefix = norm
		}
		return strings.TrimRight(prefix+domain, "/") + "/" + strings.TrimLeft(address, "/"), nil
	}
	if rule.RouterURL != "" {
		return strings.TrimRight(rule.RouterURL, "/") + "/" + strings.TrimLeft(address, "/"), nil
	}
	if rule.UpstreamAlias != "" {
		p := rule.FixedPath
		if p == "" {
			if _, parsedPath := parseSvcURL(address); parsedPath != "" {
				p = parsedPath
			} else if strings.HasPrefix(address, "/") {
				p = address
			}
		}
		return "svc://" + rule.UpstreamAlias + p, nil
	}
	if strings.HasPrefix(address, "/") {
		return "", dispatchError{409, "接口未关联启用的上游规则"}
	}
	return address, nil
}

func dispatchCallerType(r *http.Request) string {
	if r.Header.Get("X-HiOPS-Subject-Type") == perm.SubjectServiceAccount {
		return perm.SubjectServiceAccount
	}
	return perm.SubjectUser
}

func (d dispatcher) rule(r *http.Request, key string) (resolvedRule, string, error) {
	ctx := r.Context()
	appID := r.Header.Get("appid")
	userID := r.Header.Get("userid")
	callerType := dispatchCallerType(r)
	saName := r.Header.Get("X-HiOPS-SA-Name")
	var row resolvedRule
	var queryKeysRaw, uriVarsRaw, paramsRaw, authAppsRaw, authSAsRaw []byte
	const find = `
SELECT id, name, app_id, upstream_alias, router_id, router_url, method, target_url, fixed_path,
 query_keys, strict_query_keys, uri_variables, parameters, is_limit, per_minute, per_hour, per_day,
 need_authorize, auth_app_ids, auth_service_accounts, enabled
FROM gateway_rules
WHERE rule_kind = 'api'
  AND (app_key = $1 OR (id = $1 AND app_key = '') OR (name = $1 AND name <> ''))
ORDER BY (app_id = $2) DESC NULLS LAST, id LIMIT 1`
	e := d.db.QueryRowContext(ctx, find, key, appID).Scan(
		&row.ID, &row.Name, &row.AppID, &row.UpstreamAlias, &row.RouterID, &row.RouterURL,
		&row.Method, &row.TargetURL, &row.FixedPath,
		&queryKeysRaw, &row.StrictQueryKeys, &uriVarsRaw, &paramsRaw,
		&row.IsLimit, &row.PerMinute, &row.PerHour, &row.PerDay,
		&row.NeedAuthorize, &authAppsRaw, &authSAsRaw, &row.Enabled,
	)
	if errors.Is(e, sql.ErrNoRows) {
		return row, "", dispatchError{400, "应用没有配置该接口"}
	}
	if e != nil {
		return row, "", e
	}
	if !row.Enabled {
		return row, "", dispatchError{409, "接口规则已停用"}
	}
	_ = json.Unmarshal(queryKeysRaw, &row.QueryKeys)
	_ = json.Unmarshal(uriVarsRaw, &row.URIVariables)
	_ = json.Unmarshal(paramsRaw, &row.Parameters)
	_ = json.Unmarshal(authAppsRaw, &row.AuthAppIDs)
	_ = json.Unmarshal(authSAsRaw, &row.AuthServiceAccounts)
	actor := httpx.Actor{ID: userID}
	if callerType == perm.SubjectServiceAccount && saName != "" {
		actor.Username = "sa:" + saName
	}
	if err := authorizeExternalCaller(row, callerType, actor, appID, r.Header.Values("X-Caller-App")); err != nil {
		var re *httpx.ReleaseError
		if errors.As(err, &re) {
			return row, "", dispatchError{re.Status, re.Message}
		}
		return row, "", dispatchError{403, "无法确认接口调用权限"}
	}
	address, err := resolveRuleAddress(ctx, d.db, row)
	if err != nil {
		return row, "", err
	}
	return row, address, nil
}

func (d dispatcher) reserve(ctx context.Context, app, ruleID string, perMin, perHour, perDay int) (*rateRejection, error) {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rej, err := WithTx(tx).ReserveRateLimitTx(ctx, ruleID, app, perMin, perHour, perDay)
	if err != nil {
		return nil, err
	}
	if rej != nil {
		return rej, dispatchError{429, "接口调用次数超过限制"}
	}
	return nil, tx.Commit()
}

func (d dispatcher) record(r *http.Request, call dispatchRequest, id string, start time.Time, status, upstreamStatus int, keepData, router, logRequest bool) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 4*time.Second)
	defer cancel()
	callerType := dispatchCallerType(r)
	appToRecord := r.Header.Get("appid")
	if callerType == perm.SubjectServiceAccount {
		appToRecord = ""
	}
	for {
		err := d.recordOnce(ctx, r.PathValue("project"), appToRecord, callerType, r.Header.Get("userid"), call, id, start, status, upstreamStatus, keepData, router, logRequest)
		var pg *pq.Error
		if !errors.As(err, &pg) || pg.Code != "40001" && pg.Code != "40P01" {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func (d dispatcher) recordOnce(ctx context.Context, project, app, callerType, userID string, call dispatchRequest, id string, start time.Time, status, upstreamStatus int, keepData, router, logRequest bool) error {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	st := "success"
	if status >= 400 {
		st = "fail"
	}
	info := "HTTP " + strconv.Itoa(status)
	elapsed := time.Since(start).Milliseconds()
	dest := ""
	if call.target != nil {
		dest = call.target.EscapedPath()
	}
	s := WithTx(tx)
	if logRequest {
		if err = s.recordRequestInfo(ctx, id, project, app, callerType, userID, call.id, call.ruleName, call.method, dest, status, upstreamStatus, &elapsed, start, call.limit); err != nil {
			return err
		}
	}
	if call.id != "" {
		if _, err = s.Observe(ctx, call.id, id, st, &info, start); err != nil {
			return err
		}
	}
	if keepData {
		date := start.Format("2006-01-02 15:04:05")
		_, err = s.SaveRequestData(ctx, RequestData{DataID: id, Status: &st, APIID: &call.id, Info: &info, ResponseTime: &elapsed, IsRouter: &router, CreateDate: &date, URL: &dest, Method: &call.method})
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}
