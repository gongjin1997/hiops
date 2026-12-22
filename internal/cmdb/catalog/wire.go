package catalog

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/lib/pq"
	"hiops/internal/httpx"
)

const (
	Prefix       = httpx.LegacyPrefix + "/cmdb/api"
	HostListPath = Prefix + "/host/list"
	HostKind     = "cmdb_host_t"
	// DeletedHostKind 是标记删除的主机（P6-09，决策 D59）：行和内容都留着，
	// 按 HostKind 读主机的地方都看不到它，名称和地址可以再用。
	DeletedHostKind = "cmdb_host_deleted"
	SystemUserKind  = "cmdb_system_user_t"
	SystemUserHost  = "cmdb_system_user_host_t"
	SearchLimit     = 9999

	GroupsKind       = groups
	ModelsKind       = models
	ColumnsKind      = columns
	TypesKind        = types
	AssociationsKind = associations
	TopologyKind     = topology
	SystemApp        = systemApp

	ProcessCatalog     = processCatalog
	HostProcessCatalog = hostProcessCatalog
	BizCatalog         = bizCatalog
	TableViewCatalog   = tableViewCatalog

	HostLifecyclePlanned     = "planned"
	HostLifecycleActive      = "active"
	HostLifecycleMaintenance = "maintenance"
	HostLifecycleRetired     = "retired"

	HostChannelAgent = "agent"
	HostChannelSalt  = "salt"
	HostChannelNone  = "none"

	// MaxHostNameLen is the longest host name Linux allows (HOST_NAME_MAX).
	// An enrolled machine keeps its real name, so the asset must hold it (D77).
	MaxHostNameLen = 64

	FieldSourcesKey = fieldSourcesKey

	hostKind       = HostKind
	systemUser     = SystemUserKind
	systemUserHost = SystemUserHost
	searchLimit    = SearchLimit
)

var (
	HostNamePattern      = regexp.MustCompile("^[A-Za-z0-9_.-]+$")
	ProcessAssets        = processAssets
	UserAssets           = userAssets
	HostProcessAssets    = hostProcessAssets
	BusinessAssets       = businessAssets
	BuiltinInstanceNames = builtinInstanceNames
)

type (
	Doc          = doc
	Reader       = reader
	Predicate    = predicate
	Result       = result
	PageInfo     = pageInfo
	Rejected     = rejected
	AuditKey     = auditKey
	AuditOutcome = auditOutcome
	Service      = service
)

type service struct {
	DB                *sql.DB
	Permissions       bool
	AuthorizeResource func(ctx context.Context, r *http.Request, resourceID, action string) (bool, error)
}

// NativeConfig holds dependencies shared by native CMDB routes (region rules, host lifecycle, inventory).
type NativeConfig struct {
	DB     *sql.DB
	Routes *httpx.RouteRegistry

	ProjectAuth     func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool)
	LegacyAppID     func() string
	OpenScopedAppDB func(ctx context.Context, project string) (*sql.DB, string, error)
}

type NativeService = NativeConfig

func (s *NativeConfig) ResolveHostDB(ctx context.Context, project string) (*sql.DB, string, error) {
	if s.OpenScopedAppDB != nil {
		return s.OpenScopedAppDB(ctx, project)
	}
	app := project
	if s.LegacyAppID != nil {
		app = s.LegacyAppID()
	}
	return s.DB, app, nil
}

func (s *NativeConfig) resolveHostDB(ctx context.Context, project string) (*sql.DB, string, error) {
	return s.ResolveHostDB(ctx, project)
}
func (s *NativeConfig) RegisterRegionRuleRoutes(m *http.ServeMux) {
	s.registerRegionRuleRoutes(m)
}

// CMDBInventoryField defines one custom attribute field of an inventory model (P5-24 G01).
type CMDBInventoryField struct {
	Key      string `json:"key" label:"字段键名" desc:"模型内唯一的字段键名" required:"true" minLength:"1" maxLength:"64" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$"`
	Type     string `json:"type" label:"字段类型" desc:"字段数据类型" required:"true" enum:"text,number,boolean"`
	Required bool   `json:"required" label:"是否必填" desc:"资产录入时该字段是否必填"`
}

// InvField preserves backwards compatibility for callers referencing catalog.InvField.
type InvField = CMDBInventoryField

func isStandardSQLState(code string) bool {
	if len(code) != 5 {
		return false
	}
	for i := 0; i < 5; i++ {
		c := code[i]
		if !((c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z')) {
			return false
		}
	}
	return true
}

func InventoryError(w http.ResponseWriter, e error) {
	var p *pq.Error
	if errors.As(e, &p) {
		switch p.Code {
		case "23505":
			id := httpx.SetRequestID(w.Header(), w.Header())
			if isStandardSQLState(string(p.Code)) {
				log.Printf("request failed id=%s op=cmdb.inventory status=409 (type=%T sqlstate=%s)", id, e, p.Code)
			}
			httpx.Fail(w, 409, "名称、资产标识或独占分配发生冲突")
			return
		case "23503", "23514":
			id := httpx.SetRequestID(w.Header(), w.Header())
			if isStandardSQLState(string(p.Code)) {
				log.Printf("request failed id=%s op=cmdb.inventory status=422 (type=%T sqlstate=%s)", id, e, p.Code)
			}
			httpx.Fail(w, 422, "引用的对象、拓扑树或输入无效")
			return
		}
	}
	httpx.ChangeHTTP(w, e)
}

type auditKey struct{}

type auditOutcome struct {
	Status  int
	Message string
	Reply   func()
}

type result struct {
	Code     int       `json:"code,omitempty"`
	Status   int       `json:"status"`
	Ret      int       `json:"ret"`
	Message  string    `json:"msg"`
	Data     any       `json:"data"`
	PageInfo *pageInfo `json:"pageInfo"`
	Total    int64     `json:"total"`
}

type pageInfo struct {
	TotalSize  int64 `json:"totalSize"`
	PageSize   int   `json:"pageSize"`
	PageNumber int   `json:"pageNumber"`
	Start      int   `json:"start"`
}

type rejected struct {
	status  int
	message string
}

func (e rejected) Error() string               { return e.message }
func NewRejected(status int, msg string) error { return rejected{status: status, message: msg} }
func IsBusinessError(err error) bool           { var r rejected; return errors.As(err, &r) }

// BusinessErrorMessage extracts the trusted business rejection message from err
// without forwarding any outer wrapped error context.
func BusinessErrorMessage(err error) (string, bool) {
	var r rejected
	if errors.As(err, &r) {
		return r.message, true
	}
	return "", false
}
func Invalid(msg string) error { return rejected{-1, msg} }
func invalid(msg string) error { return rejected{-1, msg} }

func Failure(err error) result {
	e := rejected{-1, "CMDB storage operation failed."}
	_ = errors.As(err, &e)
	return result{Status: e.status, Ret: -1, Message: e.message}
}

func Success(data any) result {
	out := result{Status: 200, Message: "success", Data: data}
	switch d := data.(type) {
	case doc:
		out.Total = 1
	case []doc:
		out.Total = int64(len(d))
	}
	return out
}

// SafeAuditMessage returns only fixed, server-owned text for audit entries.
func SafeAuditMessage(out result) string {
	switch out.Message {
	case "success", "required params id is blank", "删除失败", "查找失败",
		"required param name is blank", "required param process_rule is blank",
		"invalid params, process is not exists.", "进程id不能为空",
		"CMDB storage operation failed.", "暂无修改权限!":
		return out.Message
	}
	if out.Status == http.StatusOK {
		return "success"
	}
	return "operation rejected"
}

func WriteJSON(w http.ResponseWriter, r *http.Request, out result) {
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	if encoder.Encode(out) != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	payload := bytes.TrimSuffix(body.Bytes(), []byte("\n"))
	reply := func() {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		if r.Method != http.MethodHead {
			_, _ = w.Write(payload)
		}
	}
	if outcome, ok := r.Context().Value(auditKey{}).(*auditOutcome); ok {
		outcome.Status = out.Status
		outcome.Message = SafeAuditMessage(out)
		outcome.Reply = reply
		return
	}
	reply()
}

var fields = map[string]map[string]string{
	groups: {"uniqueId": "s", "groupName": "s", "appid": "s", "type": "i"},
	models: {"uniqueId": "s", "modelName": "s", "appid": "s", "type": "i", "modelGroup": "s", "scope": "i", "icon": "s", "positionX": "s", "positionY": "s"},
	columns: {"uniqueId": "s", "propertyId": "s", "propertyName": "s", "propertyGroup": "a", "fieldType": "i", "unit": "s", "required": "b",
		"readonly": "b", "display": "b", "appid": "s", "type": "i", "source": "s", "mappingTable": "o", "script": "s", "order": "i"},
	types:        {"appId": "s", "asstId": "s", "asstName": "s", "supplierAccount": "s", "destDes": "s", "srcDes": "s", "direction": "s", "edit": "b"},
	associations: {"uniqueId": "s", "modelAssociationDesc": "s", "appId": "s", "asstType": "s", "mapping": "s", "srcModel": "s", "destModel": "s", "edit": "b"},
}

func properties(kind string) map[string]string {
	m := map[string]string{"id": "s", "createdBy": "s", "lastUpdatedBy": "s", "createdDate": "s", "lastUpdatedDate": "s"}
	for k, v := range fields[kind] {
		m[k] = v
	}
	return m
}

func Bind(kind string, input doc) (doc, error) {
	out := make(doc)
	if kind == types || kind == associations {
		out["edit"] = false
	}
	for key, spec := range properties(kind) {
		v, exists := input[key]
		if !exists {
			continue
		}
		if v == nil {
			out[key] = nil
			continue
		}
		var problem error
		switch spec {
		case "s":
			switch value := v.(type) {
			case string:
				out[key] = value
			case json.Number:
				out[key] = value.String()
			case bool:
				out[key] = strconv.FormatBool(value)
			default:
				problem = errors.New("字符串无效")
			}
		case "i":
			if v == "" {
				out[key] = nil
				continue
			}
			var n int64
			n, problem = strconv.ParseInt(strings.TrimSpace(toString(v)), 10, 32)
			out[key] = n
		case "b":
			var b bool
			b, problem = strconv.ParseBool(toString(v))
			out[key] = b
		case "o":
			if _, ok := v.(map[string]any); !ok {
				problem = errors.New("对象格式无效")
			}
			out[key] = v
		case "a":
			if _, ok := v.([]any); !ok {
				problem = errors.New("数组格式无效")
			}
			out[key] = v
		}
		if problem != nil {
			return nil, problem
		}
	}
	return out, nil
}

func toString(v any) string {
	switch value := v.(type) {
	case string:
		return value
	case json.Number:
		return value.String()
	case bool:
		return strconv.FormatBool(value)
	}
	return ""
}

func wire(kind string, d doc) doc {
	out := make(doc)
	for key := range properties(kind) {
		out[key] = d[key]
	}
	return out
}

func queryDoc(kind string, r *http.Request) (doc, error) {
	in := make(doc)
	for key, values := range r.URL.Query() {
		if len(values) > 0 {
			in[key] = values[0]
		}
	}
	return Bind(kind, in)
}

func DecodeJSON(w http.ResponseWriter, r *http.Request, out any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
	decoder.UseNumber()
	if err := decoder.Decode(out); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("存在多余输入")
	}
	return nil
}

func HasText(value string) bool {
	for _, char := range value {
		if !unicode.IsSpace(char) || char == '\u00a0' || char == '\u2007' || char == '\u202f' {
			return true
		}
	}
	return false
}
func JavaLength(value string) int { return len(utf16.Encode([]rune(value))) }
func JavaValue(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func RequestApp(r *http.Request) string {
	for _, name := range []string{"ops-appid", "X-USER-APPID", "appid"} {
		if v := r.Header.Get(name); v != "" {
			return v
		}
	}
	return ""
}
func Stamp() string { return time.Now().Format("2006-01-02 15:04:05") }

func NormalizeHostLifecycle(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case HostLifecyclePlanned:
		return HostLifecyclePlanned
	case HostLifecycleMaintenance:
		return HostLifecycleMaintenance
	case HostLifecycleRetired:
		return HostLifecycleRetired
	case "", HostLifecycleActive:
		return HostLifecycleActive
	default:
		return ""
	}
}

func IsHostDocRetired(host doc) bool {
	if host == nil {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(host.Str("lifecycle_status")), HostLifecycleRetired) {
		return true
	}
	return strings.TrimSpace(host.Str("retired_at")) != ""
}

func ComputeHostChannelType(host doc) string {
	if host == nil {
		return HostChannelNone
	}
	if strings.TrimSpace(host.Str("go_node_id")) != "" {
		return HostChannelAgent
	}
	if strings.TrimSpace(host.Str("salt_minion_id")) != "" && HostInt64(host["salt_master_id"]) > 0 {
		return HostChannelSalt
	}
	return HostChannelNone
}

func HostInt64(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n
	}
	return 0
}

func TableExistsIn(ctx context.Context, q reader, name string) bool {
	var ok bool
	if err := q.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, name).Scan(&ok); err != nil {
		return false
	}
	return ok
}

// Exported asset catalog helpers.
func NewAssetCatalog(kind, label, appKey, queryKeys, fuzzyKeys string, bodyFields map[string]string) assetCatalog {
	return assetCatalog{kind: kind, label: label, appKey: appKey, queryKeys: queryKeys, fuzzyKeys: fuzzyKeys, bodyFields: bodyFields}
}
func AssetWriteDB(db *sql.DB, r *http.Request, call func(context.Context, *sql.Tx, string, string) (result, error)) (result, error) {
	return assetWrite(service{DB: db}, r, call)
}
func AssetHandler(w http.ResponseWriter, r *http.Request, call func(doc) (result, error)) {
	assetHandler(service{}, w, r, call)
}

// Exported Service methods.
func (s service) Serve(kind string, w http.ResponseWriter, r *http.Request) {
	var d doc
	var err error
	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		var input doc
		err = DecodeJSON(w, r, &input)
		if err == nil && input != nil {
			d, err = Bind(kind, input)
		}
		if err != nil || d == nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
	} else {
		d, err = queryDoc(kind, r)
		if err != nil {
			WriteJSON(w, r, Failure(rejected{201, err.Error()}))
			return
		}
	}
	var out result
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		out, err = s.list(kind, d, r)
	} else {
		out, err = s.write(kind, d, r)
	}
	if err != nil {
		out = Failure(err)
	}
	WriteJSON(w, r, out)
}
