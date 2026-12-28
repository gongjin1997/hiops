package gateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/httpx"
	"hiops/internal/recordformat"
	"net/http"
	"net/url"
	"path"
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

// The default router is followed at call time, pinned routers use their ID.
const routerSelector = "rule_kind='router' AND enabled AND (($1='default' AND is_default) OR ($1<>'default' AND id=$1))"

func resolveTargetURL(ctx context.Context, db database, defaults map[string]*url.URL, rule UnifiedRuleView, headers http.Header) (*url.URL, time.Duration, error) {
	for _, token := range rulePathToken.FindAllString(rule.Path, -1) {
		name := token[1 : len(token)-1]
		value := headers.Get(name)
		if forbiddenOutbound(name) || value == "" || strings.Contains(value, "/") || value == "." || value == ".." {
			return nil, 0, dispatchError{400, "缺少或无效的路由变量 " + name}
		}
		rule.Path = strings.ReplaceAll(rule.Path, token, value)
	}
	if !validFixedPath(rule.Path) {
		return nil, 0, dispatchError{400, "路径格式无效"}
	}
	origins, err := resolveUpstreams(ctx, db, defaults, rule.Service)
	if err != nil {
		return nil, 0, err
	}
	upstream := origins[rule.Service]
	if rule.Service != "" && upstream == nil {
		return nil, 0, dispatchError{503, "上游服务 " + rule.Service + " 未登记或已停用"}
	}
	if rule.RouterID == "" {
		if upstream == nil {
			return nil, 0, dispatchError{409, "接口未关联启用的上游规则"}
		}

		dest := *upstream.URL
		dest.Path = strings.TrimRight(dest.Path, "/") + rule.Path
		dest.RawPath = ""
		dest.RawQuery = ""
		if !cleanDestination(dest.Path) {
			return nil, 0, dispatchError{400, "路径格式无效"}
		}
		return &dest, upstream.Timeout, nil
	}
	var scheme, domain string
	err = db.QueryRowContext(ctx, "SELECT url_type,domain_name FROM gateway_rules WHERE "+routerSelector, rule.RouterID).Scan(&scheme, &domain)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, dispatchError{400, "找不到路由服务"}
	}
	if err != nil {
		return nil, 0, err
	}
	prefix, ok := normalizeRouterURLType(scheme)
	if !ok {
		return nil, 0, dispatchError{400, "无效的服务地址"}
	}
	dest, err := url.Parse(prefix + strings.TrimRight(domain, "/") + rule.Path)
	if err != nil || dest.User != nil || dest.Fragment != "" || dest.RawQuery != "" || dest.Host == "" || !cleanDestination(dest.Path) {
		return nil, 0, dispatchError{400, "无效的服务地址"}
	}
	// Multiple services can cover one host. Pick the longest registered path,
	// then the first alias for equal paths, so timeouts do not depend on map order.
	selected, matched := "", -1
	for alias, origin := range origins {
		base := origin.URL
		if !strings.EqualFold(base.Host, dest.Host) || !strings.EqualFold(base.Scheme, dest.Scheme) {
			continue
		}
		root := strings.TrimRight(base.Path, "/")
		if root != "" && dest.Path != root && !strings.HasPrefix(dest.Path, root+"/") {
			continue
		}
		if len(root) > matched || len(root) == matched && alias < selected {
			selected, matched = alias, len(root)
		}
	}
	if matched < 0 {
		return nil, 0, dispatchError{503, "转发地址不在已登记的上游服务下，需先在上游服务里登记"}
	}
	return dest, origins[selected].Timeout, nil
}

func cleanDestination(p string) bool {
	return !strings.ContainsAny(p, "\\{}") && (p == "/" || path.Clean(p) == strings.TrimRight(p, "/"))
}
