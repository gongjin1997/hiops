package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"hiops/internal/httpx"
	"hiops/internal/recordformat"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
)

type dispatchError struct {
	status  int
	message string
}

func (e dispatchError) Error() string { return e.message }

func applyParameters(r *http.Request, headers http.Header, params url.Values, body []byte, rules []Parameter) ([]byte, error) {
	// 请求体只读写一次。用 RawMessage 保留未改字段的数字精度和 JSON 类型。
	var doc map[string]json.RawMessage
	changed := false
	for i, p := range rules {
		var fields httpx.FieldErrors
		if err := validateRuleParameterElement(&fields, i, &p, nil); err != nil {
			return body, *err
		}
		if fields.Any() {
			return body, dispatchError{422, "参数映射配置无效"}
		}
		if (p.Type == "body" || p.TargetIn == "body") && doc == nil {
			doc = map[string]json.RawMessage{}
			if len(body) > 0 && (json.Unmarshal(body, &doc) != nil || doc == nil) {
				return body, dispatchError{400, "映射请求体需要JSON对象"}
			}
		}
		var raw json.RawMessage
		value := p.Value
		switch p.Type {
		case "query":
			values := params[p.Source]
			if len(values) == 0 {
				continue
			}
			if p.TargetIn == "query" {
				params[p.Target] = slices.Clone(values)
				continue
			}
			value = values[0]
		case "header":
			values := r.Header.Values(p.Source)
			if len(values) == 0 {
				continue
			}
			value = values[0]
		case "body":
			raw = doc[p.Source]
			if len(raw) == 0 {
				continue
			}
			if p.TargetIn != "body" {
				if raw[0] == '"' {
					if err := json.Unmarshal(raw, &value); err != nil {
						return body, err
					}
				} else {
					value = string(raw)
				}
			}
		}
		switch p.TargetIn {
		case "query":
			params.Set(p.Target, value)
		case "header":
			if err := dispatchHeader(headers, p.Target, value); err != nil {
				return body, err
			}
		case "body":
			if raw == nil {
				raw, _ = json.Marshal(value)
			}
			doc[p.Target] = raw
			changed = true
		}
	}
	if changed {
		return json.Marshal(doc)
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
	ID              string
	Name            string
	AppID           string
	UpstreamAlias   string
	RouterID        string
	RouterURL       string
	Method          string
	TargetURL       string
	FixedPath       string
	QueryKeys       []string
	StrictQueryKeys bool
	URIVariables    map[string]any
	Parameters      []Parameter
	IsLimit         bool
	PerMinute       int
	PerHour         int
	PerDay          int
	NeedAuthorize   bool
	AuthAppIDs      []string
	Enabled         bool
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
