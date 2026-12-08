package gateway

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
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
)

const DispatchPrefix = httpx.LegacyPrefix + "/runtime/api/"
const DispatchSchema = `CREATE TABLE legacy_runtime_rate(app_id text NOT NULL,api_id text NOT NULL,unit text NOT NULL,period bigint NOT NULL,hits integer NOT NULL,
 PRIMARY KEY(app_id,api_id,unit));`

type dispatcher struct {
	db      *sql.DB
	origins map[string]*url.URL
	client  *http.Client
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
func RegisterDispatch(mux *http.ServeMux, db *sql.DB, origins map[string]*url.URL, wrap func(http.Handler) http.Handler) {
	d := dispatcher{db: db, origins: origins, client: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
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
	target  *url.URL
	method  string
	body    []byte
	headers http.Header
	vars    map[string]any
	id      string
	limit   *rateRejection
}

type rateRejection struct {
	unit      string
	max, last int64
}

func (d dispatcher) serve(w http.ResponseWriter, r *http.Request, mode string) {
	w.Header().Set("Cache-Control", "no-store")
	start := time.Now()
	id := uuid()
	w.Header().Set(httpx.CanonicalCallIDHeader, id)
	call, err := d.prepare(r, mode)
	var raw []byte
	status := 0
	media := ""
	attempted := false
	if err == nil {
		req, e := http.NewRequestWithContext(r.Context(), call.method, call.target.String(), bytes.NewReader(call.body))
		if e != nil {
			err = dispatchError{400, "转发请求无效"}
		} else {
			req.Header = call.headers
			if mode != "checkOut" {
				if e = NewStore(d.db).beginRequestInfo(r.Context(), id, r.Header.Get("appid"), call.id, call.method, start); e != nil {
					http.Error(w, "无法登记调用，未请求上游", http.StatusServiceUnavailable)
					return
				}
			}
			attempted = true
			res, e := d.client.Do(req)
			if e != nil {
				err = dispatchError{502, "上游服务未应答"}
			} else {
				status = res.StatusCode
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
		if e := d.record(r, call, id, start, status, mode != "{resource...}", mode == "routerCheckOut", logRequest); e != nil {
			http.Error(w, "执行结果记录失败，请核对上游执行记录", 500)
			return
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
	var rule LimitConfig
	if mode == "checkOut" {
		out.id = in.APIID
		out.method = strings.ToUpper(in.Method)
		target = in.URL
		out.body = []byte(in.Body)
	} else {
		key := r.Header.Get("appKey")
		if key == "" {
			return out, dispatchError{400, "required parameter [appKey] is blank."}
		}
		rule, target, e = d.rule(r, key)
		if e != nil {
			return out, e
		}
		out.id = rule.ID
		out.method = strings.ToUpper(val(rule.Method))
		out.body = raw
		if rule.URIVariables != nil {
			out.vars = *rule.URIVariables
		}
		if rule.Parameters != nil {
			rules = *rule.Parameters
		}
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
	u, err := d.target(target)
	if err != nil {
		return out, err
	}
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
	for _, p := range rules {
		name, value, source, dest := val(p.Name), val(p.Value), val(p.Source), val(p.Target)
		if val(p.Type) == "mapping" {
			value, name = name, value
			switch source {
			case "header":
				if forbiddenOutbound(value) {
					return out, dispatchError{403, "受保护请求头不能参与转发"}
				}
				value = r.Header.Get(value)
			case "parameter":
				value = params.Get(value)
			case "body":
				var doc map[string]any
				if json.Unmarshal(out.body, &doc) == nil {
					if v, ok := doc[value]; ok {
						value = fmt.Sprint(v)
					} else {
						value = ""
					}
				}
			}
		}
		switch dest {
		case "header":
			if err = dispatchHeader(out.headers, name, value); err != nil {
				return out, err
			}
		case "parameter":
			if name != "" {
				params.Set(name, value)
			}
		case "body":
			var doc map[string]any
			if len(out.body) > 0 && json.Unmarshal(out.body, &doc) != nil {
				return out, dispatchError{400, "映射请求体需要JSON对象"}
			}
			if doc == nil {
				doc = map[string]any{}
			}
			doc[name] = value
			out.body, _ = json.Marshal(doc)
		}
	}
	for _, token := range uriField.FindAllString(u.Path, -1) {
		name := strings.Trim(token, "{}")
		value := ""
		if v, ok := out.vars[name]; ok {
			value = fmt.Sprint(v)
		}
		if value == "" && !forbiddenOutbound(name) {
			value = r.Header.Get(name)
		}
		if value == "" || strings.ContainsAny(value, "/?#\\") || value == "." || value == ".." {
			return out, dispatchError{400, "缺少或无效的路由变量 " + name}
		}
		u.Path = strings.ReplaceAll(u.Path, token, value)
	}
	u.RawQuery = params.Encode()
	u.RawPath = ""
	out.target = u
	out.headers.Set("appid", r.Header.Get("appid"))
	out.headers.Set("userid", r.Header.Get("userid"))
	if rule.IsLimit != nil && *rule.IsLimit {
		out.limit, err = d.reserve(r.Context(), r.Header.Get("appid"), rule)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

var uriField = regexp.MustCompile(`\{[A-Za-z0-9_.-]+\}`)

func forbiddenOutbound(name string) bool {
	switch strings.ToLower(name) {
	case "authorization", "proxy-authorization", "cookie", "set-cookie", "host", "connection", "content-length", "transfer-encoding", "appid", "userid", "runtime", "appkey", httpx.LegacyRoleHeader, "x-forwarded-for", "forwarded":
		return true
	}
	lower := strings.ToLower(name)
	return strings.HasPrefix(lower, "x-hiops-") || strings.HasPrefix(lower, httpx.LegacyHeaderPrefix)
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

func (d dispatcher) target(raw string) (*url.URL, error) {
	parsed, err := url.Parse(raw)
	if err != nil || raw == "" || parsed.User != nil || parsed.Fragment != "" {
		return nil, dispatchError{400, "无效的服务地址"}
	}
	if !parsed.IsAbs() && parsed.Host != "" {
		return nil, dispatchError{400, "无效的相对地址"}
	}
	for alias, base := range d.origins {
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
			return nil, dispatchError{400, "路径格式无效"}
		}
		return &endpoint, nil
	}
	return nil, dispatchError{403, "该服务地址未登记为允许的上游"}
}
func (d dispatcher) rule(r *http.Request, key string) (LimitConfig, string, error) {
	ctx := r.Context()
	var config LimitConfig
	var raw []byte
	const find = `SELECT id,payload FROM legacy_limit_config WHERE (payload->>'appKey'=$1 OR (id=$1 AND coalesce(payload->>'appKey','')=''))
 AND (coalesce((payload->>'needAuthorize')::boolean,false)=false OR payload->>'appid'=$2 OR coalesce(payload->'authAppids','[]'::jsonb) @> jsonb_build_array(jsonb_build_object('appid',$2::text)))
 ORDER BY (payload->>'appid'=$2) DESC NULLS LAST,id LIMIT 1`
	var id string
	e := d.db.QueryRowContext(ctx, find, key, r.Header.Get("appid")).Scan(&id, &raw)
	if errors.Is(e, sql.ErrNoRows) {
		return config, "", dispatchError{400, "应用没有配置该接口"}
	}
	if e != nil {
		return config, "", e
	}
	if e = json.Unmarshal(raw, &config); e != nil {
		return config, "", e
	}
	config.ID = id
	address := val(config.URL)
	if router := val(config.RouterID); router != "" {
		var prefix, domain string
		e = d.db.QueryRowContext(ctx, `SELECT coalesce(url_type,''),coalesce(domain_name,'') FROM legacy_runtime_router WHERE ($1='default' AND is_default) OR id=$1 ORDER BY id LIMIT 1`, router).Scan(&prefix, &domain)
		if e != nil {
			return config, "", dispatchError{400, "找不到路由服务"}
		}
		address = strings.TrimRight(prefix+domain, "/") + "/" + strings.TrimLeft(address, "/")
	} else if base := val(config.RouterURL); base != "" {
		address = strings.TrimRight(base, "/") + "/" + strings.TrimLeft(address, "/")
	} else if strings.HasPrefix(address, "/") {
		var service, method, fixed string
		var enabled bool
		e = d.db.QueryRowContext(ctx, "SELECT service,method,fixed_path,enabled FROM gateway_rules WHERE project_id=$1 AND id=$2", r.PathValue("project"), id).Scan(&service, &method, &fixed, &enabled)
		if e != nil || !enabled {
			return config, "", dispatchError{409, "接口未关联启用的上游规则"}
		}
		address = "svc://" + service + fixed
		config.Method = &method
	}
	return config, address, nil
}
func (d dispatcher) reserve(ctx context.Context, app string, rule LimitConfig) (*rateRejection, error) {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	for _, period := range []struct {
		unit                string
		seconds, defaultMax int64
	}{{"MINUTES", 60, 1000}, {"HOURS", 3600, 6000}, {"DAYS", 86400, 10000}} {
		max := period.defaultMax
		if rule.Limit != nil {
			if n := (*rule.Limit)[period.unit]; n != nil {
				max = int64(*n)
			}
		}
		if max <= 0 {
			continue
		}
		var count int64
		err = tx.QueryRowContext(ctx, `INSERT INTO legacy_runtime_rate(app_id,api_id,unit,period,hits)
  VALUES($1,$2,$3,floor(extract(epoch from clock_timestamp())/$4)::bigint,1)
  ON CONFLICT(app_id,api_id,unit) DO UPDATE SET hits=CASE WHEN legacy_runtime_rate.period=excluded.period THEN legacy_runtime_rate.hits+1 ELSE 1 END,period=excluded.period
  RETURNING hits`, app, rule.ID, period.unit, period.seconds).Scan(&count)
		if err != nil {
			return nil, err
		}
		if count > max {
			return &rateRejection{unit: period.unit, max: max, last: count - 1}, dispatchError{429, "接口调用次数超过限制"}
		}
	}
	return nil, tx.Commit()
}
func (d dispatcher) record(r *http.Request, call dispatchRequest, id string, start time.Time, status int, keepData, router, logRequest bool) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 4*time.Second)
	defer cancel()
	for {
		err := d.recordOnce(ctx, r.Header.Get("appid"), call, id, start, status, keepData, router, logRequest)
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

func (d dispatcher) recordOnce(ctx context.Context, app string, call dispatchRequest, id string, start time.Time, status int, keepData, router, logRequest bool) error {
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
	store := WithTx(tx)
	if logRequest {
		if err = store.recordRequestInfo(ctx, id, app, call.id, call.method, status, start, call.limit); err != nil {
			return err
		}
	}
	if call.id != "" {
		if _, err = store.Observe(ctx, call.id, id, st, &info, start); err != nil {
			return err
		}
	}
	if keepData {
		elapsed := time.Since(start).Milliseconds()
		date := start.Format("2006-01-02 15:04:05")
		dest := ""
		if call.target != nil {
			dest = call.target.EscapedPath()
		}
		_, err = store.SaveRequestData(ctx, RequestData{DataID: id, Status: &st, APIID: &call.id, Info: &info, ResponseTime: &elapsed, IsRouter: &router, CreateDate: &date, URL: &dest, Method: &call.method})
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}
