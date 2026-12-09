// Package legacycmdb serves the released CMDB modeling routes.
package cmdb

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/httpx"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
)

const Prefix = httpx.LegacyPrefix + "/cmdb/api"

type service struct {
	db                *sql.DB
	permissions       bool
	authorizeResource func(ctx context.Context, r *http.Request, resourceID, action string) (bool, error)
	transferTarget    HostTransferTarget
	provisionAgent    HostAgentProvision
	enrollAgent       HostAgentEnrollment
	saltScanner       HostSaltScanner
}
type Options struct {
	DisableInstancePermissions bool
	// AuthorizeResource replaces the retired CMDB instance role check (ISS-17) with
	// IAM resource-scope evaluation. When set, the legacy /authority/role API is not mounted.
	AuthorizeResource func(ctx context.Context, r *http.Request, resourceID, action string) (bool, error)
	TransferTarget    HostTransferTarget
	ProvisionAgent    HostAgentProvision
	EnrollAgent       HostAgentEnrollment
	SaltScanner       HostSaltScanner
	Audit             func(*http.Request, int, string)
}
type auditKey struct{}
type auditOutcome struct {
	status  int
	message string
	reply   func()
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

func (e rejected) Error() string     { return e.message }
func IsBusinessError(err error) bool { var r rejected; return errors.As(err, &r) }
func invalid(msg string) error       { return rejected{-1, msg} }

func failure(err error) result {
	e := rejected{-1, "CMDB storage operation failed."}
	_ = errors.As(err, &e)
	return result{Status: e.status, Ret: -1, Message: e.message}
}

func success(data any) result {
	out := result{Status: 200, Message: "success", Data: data}
	switch d := data.(type) {
	case doc:
		out.Total = 1
	case []doc:
		out.Total = int64(len(d))
	}
	return out
}

func writeJSON(w http.ResponseWriter, r *http.Request, out result) {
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
		// Run the audit after the handler releases its transaction, before
		// sending the reply. The next request can then read the log entry.
		outcome.status = out.Status
		outcome.message = safeAuditMessage(out)
		outcome.reply = reply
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

func bind(kind string, input doc) (doc, error) {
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

func decodeJSON(w http.ResponseWriter, r *http.Request, out any) error {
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

func hasText(value string) bool {
	for _, char := range value {
		if !unicode.IsSpace(char) || char == '\u00a0' || char == '\u2007' || char == '\u202f' {
			return true
		}
	}
	return false
}
func javaLength(value string) int { return len(utf16.Encode([]rune(value))) }

func requestApp(r *http.Request) string {
	for _, name := range []string{"ops-appid", "X-USER-APPID", "appid"} {
		if v := r.Header.Get(name); v != "" {
			return v
		}
	}
	return ""
}

func stamp() string { return time.Now().Format("2006-01-02 15:04:05") }

// IsRead identifies the original POST endpoints that only return results.
func IsRead(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	switch strings.TrimSuffix(r.URL.Path, "/") {
	case Prefix + "/process/find", Prefix + "/dynamicgroup/preview", Prefix + "/business/statistics/chartdata",
		Prefix + "/host/fine-header-rows", Prefix + "/host/fine-template-headers", Prefix + "/host/downloadDetail":
		return true
	}
	return false
}

// RequiresAdmin identifies configuration, account-catalog and audit mutations.
func RequiresAdmin(r *http.Request) bool {
	path := strings.TrimSuffix(r.URL.Path, "/")
	switch path {
	case Prefix + "/init", Prefix + "/init/resetsyncstatus", Prefix + "/process/scan", Prefix + "/systemuserhost/scan":
		return r.Method == http.MethodGet || r.Method == http.MethodHead
	case Prefix + "/log":
		return r.Method == http.MethodDelete
	case Prefix + "/businessmodel/add", Prefix + "/modeltableshow/apply", Prefix + "/host/save-header-rows", Prefix + "/host/installAgent", Prefix + "/migrationhost/receive", Prefix + "/migrationhost/push", Prefix + "/migrationhost/regionSync", Prefix + "/transferhost":
		return r.Method == http.MethodPost
	case Prefix + "/modeltopology":
		return r.Method == http.MethodPut
	case Prefix + "/systemuser", Prefix + "/systemuserhost":
		return r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodDelete
	}
	return false
}

// Register mounts the legacy public paths. The wrapper supplies platform authorization.
func Register(mux *http.ServeMux, db *sql.DB, wrap func(http.Handler) http.Handler, options ...Options) {
	s := service{db: db, permissions: len(options) == 0 || !options[0].DisableInstancePermissions}
	if len(options) > 0 {
		s.authorizeResource = options[0].AuthorizeResource
		s.transferTarget = options[0].TransferTarget
		s.provisionAgent = options[0].ProvisionAgent
		s.enrollAgent = options[0].EnrollAgent
		s.saltScanner = options[0].SaltScanner
	}

	if len(options) > 0 && options[0].Audit != nil {
		original := wrap
		audit := options[0].Audit
		wrap = func(next http.Handler) http.Handler {
			var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				route, catalogAudit := cmdbLogRoute(r)
				systemAudit := (r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodDelete) &&
					!IsRead(r) && strings.TrimSuffix(r.URL.Path, "/") != HostListPath
				if !catalogAudit && !systemAudit {
					next.ServeHTTP(w, r)
					return
				}
				outcome := &auditOutcome{}
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), auditKey{}, outcome)))
				if outcome.reply == nil {
					return
				}
				if systemAudit {
					audit(r, outcome.status, outcome.message)
				}
				if catalogAudit {
					if err := s.recordAssetAudit(r, route, *outcome); err != nil {
						log.Print("CMDB operation audit could not be stored")
					}
				}
				outcome.reply()
			})
			if original != nil {
				h = original(h)
			}
			return h
		}
	}
	if s.authorizeResource == nil {
		s.registerRoles(mux, wrap)
	} else {
		retiredRole := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			httpx.Fail(w, http.StatusNotFound, "资产实例权限角色接口已下线，请改用 IAM 资源作用域绑定")
		})
		mux.Handle(RolePath, retiredRole)
		mux.Handle(RolePath+"/{$}", retiredRole)
		mux.Handle(RolePath+"/updatePerm", retiredRole)
		mux.Handle(RolePath+"/updatePerm/{$}", retiredRole)
	}
	s.registerInstances(mux, wrap)
	register := func(path, allow string, f http.HandlerFunc) {
		var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodOptions {
				w.Header().Set("Allow", allow)
				w.WriteHeader(http.StatusOK)
				return
			}
			if !strings.Contains(","+allow+",", ","+r.Method+",") {
				w.Header().Set("Allow", allow)
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			f(w, r)
		})
		if wrap != nil {
			h = wrap(h)
		}
		mux.Handle(Prefix+path, h)
		mux.Handle(Prefix+path+"/{$}", h)
	}
	for _, kind := range []string{groups, models, columns, types, associations} {
		register("/"+kind+"/list", "GET,HEAD,OPTIONS", func(w http.ResponseWriter, r *http.Request) { s.serve(kind, w, r) })
		register("/"+kind, "POST,PUT,DELETE,OPTIONS", func(w http.ResponseWriter, r *http.Request) { s.serve(kind, w, r) })
	}
	register("/modelcolumns/update/order", "POST,OPTIONS", s.reorder)
	register("/host/list", "POST,OPTIONS", s.hostList)
	register("/host/fine-header-rows", "POST,OPTIONS", s.hostHeaderView)
	register("/host/fine-template-headers", "POST,OPTIONS", s.hostHeaderView)
	register("/host/save-header-rows", "POST,OPTIONS", s.hostHeaderView)
	register("/host/download", "GET,HEAD,OPTIONS", s.hostWorkbook)
	register("/host/downloadModel", "GET,HEAD,OPTIONS", s.hostWorkbook)
	register("/host/downloadDetail", "POST,OPTIONS", s.hostWorkbook)
	register("/host/upload", "POST,OPTIONS", s.importHostWorkbook)

	register("/host", "POST,PUT,DELETE,OPTIONS", s.managedHost)
	register("/host/report", "POST,OPTIONS", s.reportHosts)
	register("/host/rescan", "POST,OPTIONS", s.rescanHosts)
	register("/host/installAgent", "POST,OPTIONS", s.prepareHostAgent)
	register("/process/scan", "GET,HEAD,OPTIONS", s.rescanProcesses)
	register("/process/businessScan", "POST,OPTIONS", s.rescanProcesses)
	register("/systemuserhost/scan", "GET,HEAD,OPTIONS", s.rescanHostAccounts)
	register("/migrationhost/receive", "POST,OPTIONS", s.migrationReceive)
	register("/migrationhost/push", "POST,OPTIONS", s.migrationPush)
	register("/migrationhost/regionSync", "POST,OPTIONS", s.syncMigratedHostRegions)
	register("/transferhost", "POST,OPTIONS", s.transferHosts)
	register("/init/resetsyncstatus", "GET,HEAD,OPTIONS", s.resetAssetInitialization)
	register("/init", "GET,HEAD,OPTIONS", s.initializeAssets)
	register("/host/batchDelete", "POST,OPTIONS", s.batchManagedHosts)
	register("/host/batchUpdate", "POST,OPTIONS", s.batchManagedHosts)
	register("/host/serviceBind", "POST,OPTIONS", s.batchManagedHosts)
	register("/host/deleteByIpAndHostname", "POST,OPTIONS", s.removeHostByIdentity)

	register("/sourcemanager", "GET,HEAD,OPTIONS", s.sourceManager)
	register("/businessmanager", "GET,HEAD,OPTIONS", s.businessManager)
	register("/business/statistics/dropMenu", "GET,HEAD,OPTIONS", s.businessStatistics)
	register("/business/statistics/chartdata", "POST,OPTIONS", s.businessStatistics)

	register("/bizgroup", "POST,PUT,DELETE,OPTIONS", s.bizGroup)
	register("/bizgroup/list", "GET,HEAD,OPTIONS", s.bizGroup)
	register("/dynamicgroup", "POST,PUT,DELETE,OPTIONS", s.dynamicGroup)
	register("/dynamicgroup/list", "GET,HEAD,OPTIONS", s.dynamicGroup)
	register("/dynamicgroup/preview", "POST,OPTIONS", s.groupPreview)
	register("/sourcemanager/machineView", "GET,HEAD,OPTIONS", s.machineView)

	register("/businessmodel", "GET,HEAD,OPTIONS", s.businessModel)
	register("/businessmodel/add", "POST,OPTIONS", s.businessModelAdd)
	register("/modeltopology", "GET,HEAD,PUT,OPTIONS", s.modelTopology)
	register("/process/find", "POST,OPTIONS", s.processFind)
	register("/process/bind", "POST,OPTIONS", s.processBinding)
	register("/process/unbind", "POST,OPTIONS", s.processBinding)
	register("/processhost/list", "GET,HEAD,OPTIONS", s.processHosts)
	register("/processhost/findHostProcess", "GET,HEAD,OPTIONS", s.processHosts)
	register("/log", "GET,HEAD,DELETE,OPTIONS", s.auditLog)
	register("/modeltableshow", "GET,HEAD,OPTIONS", s.tableView)
	register("/modeltableshow/apply", "POST,OPTIONS", s.tableView)
	register("/dynamicmenu/list/{model}", "GET,HEAD,OPTIONS", s.dynamicMenu)
	register("/dynamicmenu/save/{model}", "POST,OPTIONS", s.dynamicMenu)
	register("/dynamicmenu/put/{model}", "PUT,OPTIONS", s.dynamicMenu)
	register("/dynamicmenu/del/{model}", "DELETE,OPTIONS", s.dynamicMenu)

	register("/process", "GET,HEAD,POST,PUT,DELETE,OPTIONS", func(w http.ResponseWriter, r *http.Request) { s.namedAsset(processAssets, w, r) })
	register("/systemuser", "GET,HEAD,POST,PUT,DELETE,OPTIONS", func(w http.ResponseWriter, r *http.Request) { s.namedAsset(userAssets, w, r) })
	register("/systemuserhost", "GET,HEAD,POST,PUT,DELETE,OPTIONS", s.userHost)

}

func (s service) serve(kind string, w http.ResponseWriter, r *http.Request) {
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
