// Package legacyconfigcenter serves the legacy ops-config HTTP contracts.
package configcenter

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"hiops/internal/httpx"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

const Prefix = httpx.LegacyPrefix + "/config"
const ManagerPrefix = Prefix + "/api/config"
const MonitorPath = Prefix + "/api/monitorData/manMonitorView"
const MetadataPrefix = Prefix + "/api/metasource"

// IsRead identifies legacy reads for authorization. Monitor views multiplex
// reads and writes on a single path and put the operation in the JSON body.
func IsRead(r *http.Request) bool {
	path := strings.TrimSuffix(r.URL.Path, "/")
	switch r.Method {
	case http.MethodOptions:
		for _, route := range routes {
			if path == route.path {
				return true
			}
		}
		return false
	case http.MethodGet, http.MethodHead:
		return path == MetadataPrefix+"/projectList"
	case http.MethodPost:
	default:
		return false
	}
	switch path {
	case ManagerPrefix + "/queryConfigs", ManagerPrefix + "/queryGroup", ManagerPrefix + "/replaceConfigsByHost",
		MetadataPrefix + "/query", MetadataPrefix + "/query2", MetadataPrefix + "/enterpriseList":
		return true
	case MonitorPath:
		if r.Body == nil {
			return false
		}
		original := r.Body
		var recorded bytes.Buffer
		r.Body = replayBody{Reader: io.TeeReader(original, &recorded), Closer: original}
		body, problem := readRequest(r, http.MethodPost)
		r.Body = replayBody{Reader: io.MultiReader(bytes.NewReader(recorded.Bytes()), original), Closer: original}
		return problem == nil && strings.EqualFold(text(body["optType"]), "query")
	default:
		return false
	}
}

type replayBody struct {
	io.Reader
	io.Closer
}

type Options struct {
	PushCMDB          func(context.Context, string, string, map[string]any) error
	DefaultAppID      string
	DefaultEnterprise string
	WorkKey           string
	External          MetadataIntegration
	Audit             func(*http.Request, string, string)
}

type route struct {
	method, path, operation string
	mutation                bool
	handle                  func(*request) document
}

var routes = append([]route{
	{"POST", ManagerPrefix + "/addLabelConfig", "add config data", true, addLabelConfig},
	{"POST", ManagerPrefix + "/deleteConfigs", "delete config data", true, deleteConfigs},
	{"POST", ManagerPrefix + "/queryConfigs", "get config data", false, queryConfigs},
	{"POST", ManagerPrefix + "/deleteGroup", "get config", true, deleteGroup},
	{"POST", ManagerPrefix + "/addNewGroup", "add config group", true, addGroup},
	{"POST", ManagerPrefix + "/queryGroup", "get config group", false, queryGroups},
	{"POST", ManagerPrefix + "/replaceConfigsByHost", "", false, replaceConfigsByHost},
	{"POST", DeploymentConfigUpdatePath, "", true, updateConfByApp},
	{"POST", MonitorPath, "", true, monitorView},
}, metadataRoutes()...)

// Register mounts the controller routes behind the platform's identity/authorization wrapper.
// The wrapper supplies trusted userid, appid and optionally x-user-appname.
func Register(mux *http.ServeMux, db *sql.DB, wrap func(http.Handler) http.Handler, optional ...Options) *Store {
	var opts Options
	if len(optional) > 0 {
		opts = optional[0]
	}
	for _, route := range routes {
		var handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodOptions {
				if route.method == http.MethodGet {
					w.Header().Set("Allow", "GET,HEAD,OPTIONS")
				} else {
					w.Header().Set("Allow", "POST,OPTIONS")
				}
				return
			}
			if r.Method != route.method && !(route.method == http.MethodGet && r.Method == http.MethodHead) {
				writeJSON(w, document{"code": "201", "message": "系统错误！"})
				return
			}
			body, problem := readRequest(r, route.method)
			if problem != nil {
				writeJSON(w, problem)
				return
			}
			headers := make(map[string]string, len(r.Header))
			for name, values := range r.Header {
				if len(values) == 0 {
					continue
				}
				val, err := url.QueryUnescape(values[0])
				if err != nil {
					writeJSON(w, document{"code": "201", "message": "系统错误！"})
					return
				}
				headers[strings.ToLower(name)] = val
			}
			actor := headers["userid"]
			app := firstValue(headers["x-user-appid"], headers["appid"])
			if actor == "" || app == "" {
				writeJSON(w, fail("请求header中userid/X-USER-APPNAME/X-USER-APPID不能为空"))
				return
			}
			input := &request{ctx: r.Context(), http: r, db: db, body: body, headers: headers, app: app,
				ownerApp: firstValue(r.Header.Get("appid"), r.Header.Get("ops-appid"), r.Header.Get("X-USER-APPID")),
				appName:  firstValue(headers["x-user-appname"], "--"), actor: actor, now: time.Now().Format("2006-01-02 15:04:05"), options: opts}
			var result document
			if route.mutation && !(route.path == MonitorPath && strings.EqualFold(text(body["optType"]), "query")) {
				result = withWrite(db, input, route.handle)
			} else {
				result = route.handle(input)
			}
			if route.operation != "" && opts.Audit != nil {
				opts.Audit(r, route.operation, text(result["code"]))
			}
			writeJSON(w, result)
		})
		if wrap != nil {
			handler = wrap(handler)
		}
		mux.Handle(route.path, handler)
		mux.Handle(route.path+"/{$}", handler)
	}
	return NewStore(db)
}

type request struct {
	ctx                                context.Context
	http                               *http.Request
	db                                 dbRunner
	body                               document
	headers                            map[string]string
	app, ownerApp, appName, actor, now string
	options                            Options
}

func (s *request) defaultApp() string { return firstValue(s.options.DefaultAppID, s.app) }

func withWrite(db *sql.DB, s *request, handle func(*request) document) document {
	tx, err := db.BeginTx(s.ctx, nil)
	if err != nil {
		return daoFailure("业务", "保存")
	}
	defer tx.Rollback()
	if err := lockConfigCenterWrites(s.ctx, tx); err != nil {
		return daoFailure("业务", "保存")
	}
	s.db = tx
	result := handle(s)
	if err := tx.Commit(); err != nil && result["code"] == "200" {
		return daoFailure("业务", "保存")
	}
	return result
}

const configTableLockID = "('legacy_config_center_docs'::regclass::oid::bigint-2147483648)::integer"
const configCompatibilityLock = "785821901659"
const configLockNamespace = "659"

func lockConfigCenterWrites(ctx context.Context, tx *sql.Tx) error {
	// Existing binaries still take this key exclusively. Share it first,
	// then serialize writers to the physical table resolved by search_path.
	const writeLock = `WITH compatibility AS MATERIALIZED (SELECT pg_advisory_xact_lock_shared(` + configCompatibilityLock + `))
 SELECT pg_advisory_xact_lock(` + configLockNamespace + `,` + configTableLockID + `)
 FROM compatibility`
	_, err := tx.ExecContext(ctx, writeLock)
	return err
}

func readRequest(r *http.Request, method string) (document, document) {
	if method == http.MethodGet {
		body := document{}
		for k, v := range r.URL.Query() {
			if len(v) > 0 {
				body[k] = v[0]
			}
		}
		return body, nil
	}
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "application/json" && !(strings.HasPrefix(media, "application/") && strings.HasSuffix(media, "+json")) {
		return nil, document{"code": "201", "message": "系统错误！"}
	}
	var body document
	d := json.NewDecoder(r.Body)
	d.UseNumber()
	if err := d.Decode(&body); err != nil || body == nil {
		return nil, document{"code": "201", "message": "api请求数据解析失败"}
	}
	return body, nil
}

func writeJSON(w http.ResponseWriter, object any) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(compact(object))
}

func compact(item any) []byte {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(item); err != nil {
		return []byte("null")
	}
	return bytes.TrimSuffix(b.Bytes(), []byte{'\n'})
}

func decodeDocument(raw []byte) (document, error) {
	var doc document
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	err := d.Decode(&doc)
	return doc, err
}

func success() document           { return document{"code": "200"} }
func withData(value any) document { return document{"code": "200", "data": value} }
func fail(msg string) document    { return document{"code": "201", "msg": msg} }
func daoFailure(stage, operation string) document {
	prefix := map[string]string{"业务": "业务执行失败!", "初始化": "初始化数据执行异常!", "校验": "校验参数执行异常!", "before": "befor业务执行失败!", "after": "after业务执行失败!"}[stage]
	return fail(prefix + operation + "失败")
}
func nullFailure(stage string) document {
	return fail(map[string]string{"业务": "业务执行失败!", "初始化": "初始化数据执行异常!", "校验": "校验参数执行异常!", "before": "befor业务执行失败!"}[stage] + "null")
}

func text(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case json.Number:
		return v.String()
	case bool:
		return strconv.FormatBool(v)
	default:
		return string(compact(v))
	}
}
func javaText(value any) string {
	if value == nil {
		return "null"
	}
	return text(value)
}

func stringField(value any) any {
	if value == nil {
		return nil
	}
	return text(value)
}

func firstValue(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
func array(value any) []any {
	if arr, ok := value.([]any); ok {
		return arr
	}
	if s, ok := value.(string); ok {
		var arr []any
		decoder := json.NewDecoder(strings.NewReader(s))
		decoder.UseNumber()
		if decoder.Decode(&arr) == nil {
			return arr
		}
	}
	return nil
}
func object(value any) document {
	if obj, ok := value.(map[string]any); ok {
		return obj
	}
	if s, ok := value.(string); ok {
		obj, err := decodeDocument([]byte(s))
		if err == nil {
			return obj
		}
	}
	return nil
}
func normalized(row document) document {
	out := make(document, len(row))
	for k, v := range row {
		if v != nil {
			out[k] = v
		}
	}
	return out
}
func utf16Len(s string) int { return len(utf16.Encode([]rune(s))) }
func uuid() string {
	var secret [16]byte
	if _, err := io.ReadFull(rand.Reader, secret[:]); err != nil {
		panic("random source unavailable")
	}
	secret[6] = secret[6]&15 | 64
	secret[8] = secret[8]&63 | 128
	return hex.EncodeToString(secret[:])
}
