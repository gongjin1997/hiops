// Package legacyruntime implements the ops-runtime configuration, routing directory, and monitoring.
package legacyruntime

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const Prefix = "/liveops/runtime/limitconfig"

type Options struct {
	// Now uses the legacy service JVM clock and local timezone by default.
	Now func() time.Time
	// AuditExport can send successful downloads to the platform audit sink.
	AuditExport func(*http.Request, int)
	// AuditManage receives the released controller audit operation and application status.
	AuditManage func(*http.Request, string, int)
}

// Register mounts the runtime configuration, management, and router directory routes. Supply a wrapper for
// trusted session identity and permissions when mounting it in the platform.
func Register(mux *http.ServeMux, db *sql.DB, wrap func(http.Handler) http.Handler, optional ...Options) *Store {
	opts := Options{}
	if len(optional) > 0 {
		opts = optional[0]
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.AuditExport == nil {
		opts.AuditExport = func(r *http.Request, n int) {
			log.Printf("SecurityAudit operation=%q userId=%q rows=%d", "export runtime api", r.Header.Get("userid"), n)
		}
	}
	s := handlers{NewStore(db), opts}
	for path, route := range map[string]struct {
		method string
		handle http.HandlerFunc
	}{
		"/list":         {"GET", s.list},
		"/download":     {"GET", s.download},
		"/listData":     {"POST", s.listData},
		"/delData":      {"POST", s.deleteData},
		"/queryOne":     {"POST", s.queryOne},
		"/queryData":    {"POST", s.queryData},
		"/queryMonitor": {"POST", s.queryMonitor},
	} {
		var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodOptions:
				allow := route.method + ",OPTIONS"
				if route.method == http.MethodGet {
					allow = "GET,HEAD,OPTIONS"
				}
				w.Header().Set("Allow", allow)
			case r.Method == route.method || r.Method == http.MethodHead && route.method == http.MethodGet:
				route.handle.ServeHTTP(w, r)
			default:
				write(w, map[string]string{"code": "201", "message": "系统错误！"})
			}
		})
		if wrap != nil {
			h = wrap(h)
		}
		mux.Handle(Prefix+path, h)
		mux.Handle(Prefix+path+"/{$}", h)
	}
	var requestInfoHandler http.Handler = http.HandlerFunc(s.queryRequestInfo)
	if wrap != nil {
		requestInfoHandler = wrap(requestInfoHandler)
	}
	mux.Handle("GET "+Prefix+"/request-info/{call}", requestInfoHandler)
	s.registerManage(mux, db, wrap)
	return s.store
}

type handlers struct {
	store *Store
	Options
}

type result struct {
	Data     any         `json:"data,omitempty"`
	PageInfo *pagination `json:"pageInfo,omitempty"`
	Total    int         `json:"total"`
	Message  string      `json:"msg,omitempty"`
	Status   int         `json:"status"`
	Ret      int         `json:"ret"`
}

type pagination struct {
	TotalSize  int64 `json:"totalSize"`
	PageNumber int32 `json:"pageNumber"`
	PageSize   int32 `json:"pageSize"`
	Start      int32 `json:"start"`
}

func ok(data any, n int, page *pagination) result {
	return result{Data: data, PageInfo: page, Total: n, Message: "success", Status: 200}
}
func failed(status int, msg string) result { return result{Message: msg, Status: status, Ret: -1} }

func write(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	body := bytes.Buffer{}
	enc := json.NewEncoder(&body)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err == nil {
		_, _ = w.Write(bytes.TrimSuffix(body.Bytes(), []byte("\n")))
	}
}

func idBody(w http.ResponseWriter, r *http.Request, field string) (string, bool) {
	if media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); media != "application/json" && !strings.HasSuffix(media, "+json") {
		auxiliaryError(w, "系统错误！")
		return "", false
	}
	dec := json.NewDecoder(r.Body)
	var raw map[string]json.RawMessage
	if err := dec.Decode(&raw); err != nil || raw == nil {
		auxiliaryError(w, "api请求数据解析失败")
		return "", false
	}
	var id string
	if v := raw[field]; len(v) > 0 && string(v) != "null" {
		if err := json.Unmarshal(v, &id); err != nil {
			if len(v) > 0 && (v[0] == '{' || v[0] == '[') {
				auxiliaryError(w, "api请求数据解析失败")
				return "", false
			}
			id = string(v)
		}
	}
	if field == "id" && strings.TrimFunc(id, func(r rune) bool { return r <= ' ' }) == "" {
		auxiliaryError(w, "请求id不能为空")
		return "", false
	}
	return id, true
}

func auxiliaryError(w http.ResponseWriter, msg string) {
	write(w, map[string]string{"code": "201", "message": msg})
}

func (s handlers) listData(w http.ResponseWriter, r *http.Request) {
	apiID, valid := idBody(w, r, "apiId")
	if !valid {
		return
	}
	if !hasText(apiID) {
		write(w, failed(400, "required parameter apiId is blank."))
		return
	}
	rows, err := s.store.requestData(r.Context(), false, apiID)
	if err != nil {
		write(w, failed(-1, "查找失败"))
		return
	}
	write(w, ok(rows, len(rows), nil))
}

func (s handlers) deleteData(w http.ResponseWriter, r *http.Request) {
	id, valid := idBody(w, r, "id")
	if !valid {
		return
	}
	if err := s.store.deleteData(r.Context(), id); err != nil {
		write(w, failed(-1, "删除失败"))
		return
	}
	write(w, ok(nil, 0, nil))
}

func (s handlers) queryData(w http.ResponseWriter, r *http.Request) {
	id, valid := idBody(w, r, "id")
	if !valid {
		return
	}
	rows, err := s.store.requestData(r.Context(), true, id)
	if err != nil {
		write(w, failed(-1, "查找失败"))
		return
	}
	if len(rows) == 0 {
		write(w, failed(-1, "Index: 0, Size: 0"))
		return
	}
	write(w, ok(rows[0], 1, nil))
}

func (s handlers) queryOne(w http.ResponseWriter, r *http.Request) {
	id, valid := idBody(w, r, "id")
	if !valid {
		return
	}
	row, found, err := s.store.config(r.Context(), id)
	if err != nil {
		write(w, failed(-1, "查找失败"))
		return
	}
	if !found {
		write(w, failed(-1, "Index: 0, Size: 0"))
		return
	}
	write(w, ok(row, 1, nil))
}

func (s handlers) queryMonitor(w http.ResponseWriter, r *http.Request) {
	apiID, valid := idBody(w, r, "apiId")
	if !valid {
		return
	}
	if !hasText(apiID) {
		write(w, failed(400, "required parameter apiId is blank."))
		return
	}
	rows, err := s.store.samples(r.Context(), apiID)
	if err != nil {
		w.WriteHeader(http.StatusOK)
		return
	}
	stats := countMonitor(s.Now(), rows)
	if stats == nil {
		w.WriteHeader(http.StatusOK)
		return
	}
	write(w, stats)
}

var configStrings = []string{"id", "appKey", "appid", "url", "method", "desc", "routerId", "routerUrl", "createDate", "createBy", "lastUpdateBy", "lastUpdateDate"}

func listFilters(w http.ResponseWriter, q url.Values) (map[string]string, bool, bool) {
	filters := make(map[string]string)
	for _, field := range configStrings {
		if val := strings.Join(q[field], ","); val != "" {
			filters[field] = val
		}
	}
	for _, field := range []string{"isLimit", "needAuthorize"} {
		if val := strings.TrimSpace(q.Get(field)); val != "" {
			switch strings.ToLower(val) {
			case "true", "false", "on", "off", "yes", "no", "1", "0":
				return filters, true, true
			default:
				auxiliaryError(w, fmt.Sprintf("Failed to convert property value of type 'java.lang.String' to required type 'java.lang.Boolean' for property '%s'; nested exception is java.lang.IllegalArgumentException: Invalid boolean value [%s]", field, val))
				return nil, false, false
			}
		}
	}
	return filters, false, true
}

func runtimePage(w http.ResponseWriter, q url.Values) *pagination {
	read := func(field string, def int32) (int32, bool) {
		if v, exists := q[field]; exists && len(v) > 0 {
			clean := strings.Join(strings.Fields(v[0]), "")
			n, err := strconv.ParseInt(clean, 10, 32)
			if err != nil {
				auxiliaryError(w, fmt.Sprintf("Failed to convert property value of type 'java.lang.String' to required type 'int' for property '%s'; nested exception is java.lang.NumberFormatException: For input string: %q", field, clean))
				return 0, false
			}
			if n >= 1 {
				return int32(n), true
			}
		}
		return def, true
	}
	number, valid := read("pageNumber", 1)
	if !valid {
		return nil
	}
	size, valid := read("pageSize", 10)
	if !valid {
		return nil
	}
	return &pagination{PageNumber: number, PageSize: size, Start: (number - 1) * size}
}

func (s handlers) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	filters, bad, valid := listFilters(w, q)
	if !valid {
		return
	}
	page := runtimePage(w, q)
	if page == nil {
		return
	}
	if bad {
		write(w, failed(-1, "查找失败"))
		return
	}
	rows, err := s.store.configurations(r.Context(), filters, page)
	if err != nil {
		write(w, failed(-1, "查找失败"))
		return
	}
	write(w, ok(rows, len(rows), page))
}

func (s handlers) download(w http.ResponseWriter, r *http.Request) {
	filters, bad, valid := listFilters(w, r.URL.Query())
	if !valid {
		return
	}
	if bad {
		auxiliaryError(w, "elasticSearch operation exception")
		return
	}
	rows, err := s.store.configurations(r.Context(), filters, nil)
	if err != nil {
		auxiliaryError(w, "elasticSearch operation exception")
		return
	}
	payload := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		var plain map[string]any
		raw, err := json.Marshal(row)
		if err != nil {
			auxiliaryError(w, "系统错误！")
			return
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&plain); err != nil {
			auxiliaryError(w, "系统错误！")
			return
		}
		for _, field := range configStrings {
			if _, exists := plain[field]; !exists {
				plain[field] = nil
			}
		}
		for _, field := range []string{"authAppids", "isLimit", "limit", "needAuthorize", "parameters", "uriVariables"} {
			if _, exists := plain[field]; !exists {
				plain[field] = nil
			}
		}
		if params, ok := plain["parameters"].([]any); ok {
			for _, param := range params {
				if value, ok := param.(map[string]any); ok {
					for _, field := range []string{"type", "name", "value", "source", "target", "desc"} {
						if _, exists := value[field]; !exists {
							value[field] = nil
						}
					}
				}
			}
		}
		payload = append(payload, plain)
	}
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	enc.SetIndent("", "\t")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(payload); err != nil {
		auxiliaryError(w, "系统错误！")
		return
	}
	filename := fmt.Sprintf("data-%d.json", s.Now().UnixMilli())
	w.Header().Set("Content-Disposition", fmt.Sprintf("form-data; name=%q; filename=%q", "attachment", filename))
	w.Header().Set("Content-Type", "application/octet-stream")
	s.AuditExport(r, len(rows))
	_, _ = io.Copy(w, bytes.NewReader(bytes.TrimSuffix(body.Bytes(), []byte("\n"))))
}
