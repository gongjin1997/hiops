package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"hiops/internal/recordformat"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	"hiops/internal/httpx"
)

const DispatchPrefix = httpx.LegacyPrefix + "/runtime/api/"

// DispatchSchema retains Migration v51 DDL for checksum compatibility;
// Migration v119 consolidates rate counters into gateway_rate_counters.
const DispatchSchema = `CREATE TABLE legacy_runtime_rate(app_id text NOT NULL,api_id text NOT NULL,unit text NOT NULL,period bigint NOT NULL,hits integer NOT NULL,
 PRIMARY KEY(app_id,api_id,unit));`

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

type rateRejection struct {
	unit      string
	max, last int64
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
