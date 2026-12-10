package catalog

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	Prefix         = httpx.LegacyPrefix + "/cmdb/api"
	HostListPath   = Prefix + "/host/list"
	HostKind       = "cmdb_host_t"
	SystemUserKind = "cmdb_system_user_t"
	SystemUserHost = "cmdb_system_user_host_t"
	SearchLimit    = 9999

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

	MasterDataKind  = masterDataKind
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
	UserHostAssets       = userHostAssets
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
	AssetCatalog = assetCatalog
	Service      = service
)

type service struct {
	DB                *sql.DB
	Permissions       bool
	AuthorizeResource func(ctx context.Context, r *http.Request, resourceID, action string) (bool, error)
}

func (s service) dbConn() *sql.DB { return s.DB }

// NativeConfig holds dependencies shared by native CMDB routes (region rules, host lifecycle, inventory).
type NativeConfig struct {
	DB                *sql.DB
	Routes            *httpx.RouteRegistry
	LegacyAPIV1Prefix string
	ProjectAuth       func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool)
	LegacyAppID       func() string
	OpenScopedAppDB   func(ctx context.Context, project string) (*sql.DB, string, error)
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

type InvField struct {
	Key      string `json:"key"`
	Type     string `json:"type"`
	Required bool   `json:"required"`
}

func InventoryError(w http.ResponseWriter, e error) {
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
func Invalid(msg string) error                 { return rejected{-1, msg} }
func invalid(msg string) error                 { return rejected{-1, msg} }

func Failure(err error) result {
	e := rejected{-1, "CMDB storage operation failed."}
	_ = errors.As(err, &e)
	return result{Status: e.status, Ret: -1, Message: e.message}
}
func failure(err error) result { return Failure(err) }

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
func success(data any) result { return Success(data) }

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
func writeJSON(w http.ResponseWriter, r *http.Request, out result) { WriteJSON(w, r, out) }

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
				problem = errors.New("invalid string")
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
				problem = errors.New("invalid object")
			}
			out[key] = v
		case "a":
			if _, ok := v.([]any); !ok {
				problem = errors.New("invalid array")
			}
			out[key] = v
		}
		if problem != nil {
			return nil, problem
		}
	}
	return out, nil
}
func bind(kind string, input doc) (doc, error) { return Bind(kind, input) }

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
	return bind(kind, in)
}

func DecodeJSON(w http.ResponseWriter, r *http.Request, out any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
	decoder.UseNumber()
	if err := decoder.Decode(out); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("extra input")
	}
	return nil
}
func decodeJSON(w http.ResponseWriter, r *http.Request, out any) error { return DecodeJSON(w, r, out) }

func HasText(value string) bool {
	for _, char := range value {
		if !unicode.IsSpace(char) || char == '\u00a0' || char == '\u2007' || char == '\u202f' {
			return true
		}
	}
	return false
}
func hasText(value string) bool   { return HasText(value) }
func JavaLength(value string) int { return len(utf16.Encode([]rune(value))) }
func javaLength(value string) int { return JavaLength(value) }
func JavaValue(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}
func javaValue(v any) string { return JavaValue(v) }

func RequestApp(r *http.Request) string {
	for _, name := range []string{"ops-appid", "X-USER-APPID", "appid"} {
		if v := r.Header.Get(name); v != "" {
			return v
		}
	}
	return ""
}
func requestApp(r *http.Request) string { return RequestApp(r) }
func Stamp() string                     { return time.Now().Format("2006-01-02 15:04:05") }
func stamp() string                     { return Stamp() }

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
	if strings.EqualFold(strings.TrimSpace(host.str("lifecycle_status")), HostLifecycleRetired) {
		return true
	}
	return strings.TrimSpace(host.str("retired_at")) != ""
}

func ComputeHostChannelType(host doc) string {
	if host == nil {
		return HostChannelNone
	}
	if strings.TrimSpace(host.str("go_node_id")) != "" {
		return HostChannelAgent
	}
	if strings.TrimSpace(host.str("salt_minion_id")) != "" && HostInt64(host["salt_master_id"]) > 0 {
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

// Exported methods on Doc & Predicate.
func (d doc) Str(key string) string   { return d.str(key) }
func (d doc) Shown(key string) string { return d.shown(key) }

func Where(kind string) predicate               { return where(kind) }
func (p *predicate) Add(expr string, value any) { p.add(expr, value) }
func (p *predicate) Match(key, value string)    { p.match(key, value) }
func (p *predicate) Optional(key, value string) { p.optional(key, value) }
func (p predicate) SQL() string                 { return p.sql() }

func Count(ctx context.Context, q reader, p predicate) (int64, error) {
	return countRows(ctx, q, p)
}
func Many(ctx context.Context, q reader, p predicate, sort string, limit, offset int) ([]doc, error) {
	return many(ctx, q, p, sort, limit, offset)
}
func ScanDocument(row interface{ Scan(...any) error }) (doc, error) { return scanDocument(row) }
func First(ctx context.Context, q reader, p predicate) (doc, error) { return first(ctx, q, p) }
func ByID(ctx context.Context, q reader, kind, id string) (doc, error) {
	return byID(ctx, q, kind, id)
}
func Persist(ctx context.Context, tx *sql.Tx, kind string, d doc, replace bool) error {
	return persist(ctx, tx, kind, d, replace)
}
func Remove(ctx context.Context, tx *sql.Tx, kind, id string) error { return remove(ctx, tx, kind, id) }
func NewID(compact bool) string                                     { return newID(compact) }
func InstanceKind(model string) string                              { return instanceKind(model) }

// Exported asset catalog helpers.
func NewAssetCatalog(kind, label, appKey, queryKeys, fuzzyKeys string, bodyFields map[string]string) assetCatalog {
	return assetCatalog{kind: kind, label: label, appKey: appKey, queryKeys: queryKeys, fuzzyKeys: fuzzyKeys, bodyFields: bodyFields}
}
func AssetPage(r *http.Request, input doc) pageInfo { return assetPage(r, input) }
func AssetQuery(r *http.Request) doc                { return assetQuery(r) }
func AssetPredicate(c assetCatalog, app string, params doc) predicate {
	return assetPredicate(c, app, params)
}
func AssetList(ctx context.Context, q reader, p predicate, order string, pg *pageInfo) (result, error) {
	return assetList(ctx, q, p, order, pg)
}
func CatalogRow(ctx context.Context, q reader, c assetCatalog, app, id string) (doc, error) {
	return catalogRow(ctx, q, c, app, id)
}
func CatalogLockKey(app string) string { return catalogLockKey(app) }
func CatalogLock(ctx context.Context, tx *sql.Tx, app string) error {
	return catalogLock(ctx, tx, app)
}
func AssetWriteDB(db *sql.DB, r *http.Request, call func(context.Context, *sql.Tx, string, string) (result, error)) (result, error) {
	return assetWrite(service{DB: db}, r, call)
}
func AssetHandler(w http.ResponseWriter, r *http.Request, call func(doc) (result, error)) {
	assetHandler(service{}, w, r, call)
}
func AssetChanges(target doc, actor string, created bool) { assetChanges(target, actor, created) }
func AssetDocument(c assetCatalog, in doc) doc            { return assetDocument(c, in) }
func AddCoordinates(ctx context.Context, tx *sql.Tx, app, model string) error {
	return addCoordinates(ctx, tx, app, model)
}
func CreateModel(ctx context.Context, tx *sql.Tx, kind string, d doc, app, actor string) error {
	return create(ctx, tx, kind, d, app, actor)
}
func Wildcard(value string) string { return wildcard(value) }

// Exported master-data helpers.
func FindMasterDataNode(ctx context.Context, q reader, model, app, identity, parentID string) (doc, error) {
	return findMasterDataNode(ctx, q, model, app, identity, parentID)
}
func IsMasterDataModel(model string) bool { return isMasterDataModel(model) }
func ReadMasterDataLevels(ctx context.Context, q reader, app string) (map[string][]doc, error) {
	return readMasterDataLevels(ctx, q, app)
}
func MasterDataDescendantIDs(ctx context.Context, q reader, app, id, model string) ([]string, error) {
	return masterDataDescendantIDs(ctx, q, app, id, model)
}
func NormalizeHostMasterDataRefs(ctx context.Context, q reader, app string, host doc) error {
	return normalizeHostMasterDataRefs(ctx, q, app, host)
}
func SeedIdleMasterDataGroup(ctx context.Context, tx *sql.Tx) error {
	return seedIdleMasterDataGroup(ctx, tx)
}
func UpdateMasterDataNodeProps(ctx context.Context, tx *sql.Tx, app, sourceID string, props map[string]any) error {
	return updateMasterDataNodeProps(ctx, tx, app, sourceID, props)
}
func HasMasterDataLevel(ctx context.Context, q reader, app, level string) (bool, error) {
	return hasMasterDataLevel(ctx, q, app, level)
}
func MasterDataTableExists(ctx context.Context, q reader) bool {
	return masterDataTableExists(ctx, q)
}
func ReadMasterDataNodes(ctx context.Context, q reader, app string) ([]MasterDataNode, error) {
	return readMasterDataNodes(ctx, q, app)
}
func ResolveMasterDataNode(ctx context.Context, q reader, app, level, value string) (*MasterDataNode, error) {
	return resolveMasterDataNode(ctx, q, app, level, value)
}
func DeleteTopologyNode(ctx context.Context, tx *sql.Tx, model doc) error {
	return deleteTopologyNode(ctx, tx, model)
}

// Exported Service methods.
func (s service) Serve(kind string, w http.ResponseWriter, r *http.Request) {
	var d doc
	var err error
	if r.Method == http.MethodPost || r.Method == http.MethodPut {
		var input doc
		err = decodeJSON(w, r, &input)
		if err == nil && input != nil {
			d, err = bind(kind, input)
		}
		if err != nil || d == nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
	} else {
		d, err = queryDoc(kind, r)
		if err != nil {
			writeJSON(w, r, failure(rejected{201, err.Error()}))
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
		out = failure(err)
	}
	writeJSON(w, r, out)
}
func (s service) Reorder(w http.ResponseWriter, r *http.Request) { s.reorder(w, r) }
func (s service) RegisterRoles(mux *http.ServeMux, wrap func(http.Handler) http.Handler) {
	s.registerRoles(mux, wrap)
}
func (s service) RegisterInstances(mux *http.ServeMux, wrap func(http.Handler) http.Handler) {
	s.registerInstances(mux, wrap)
}
func (s service) NamedAsset(c assetCatalog, w http.ResponseWriter, r *http.Request) {
	s.namedAsset(c, w, r)
}
func (s service) UserHost(w http.ResponseWriter, r *http.Request)    { s.userHost(w, r) }
func (s service) DynamicMenu(w http.ResponseWriter, r *http.Request) { s.dynamicMenu(w, r) }
func (s service) BusinessStatistics(w http.ResponseWriter, r *http.Request) {
	s.businessStatistics(w, r)
}
func (s service) BeginMutation(ctx context.Context) (*sql.Tx, error) {
	return s.beginMutation(ctx)
}
