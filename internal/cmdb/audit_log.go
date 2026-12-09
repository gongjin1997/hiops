package cmdb

import (
	"context"
	"database/sql"
	"encoding/json"
	"hiops/internal/audit"
	"hiops/internal/httpx"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const cmdbAuditCatalog = "cmdb_log"
const auditDateFormat = "2006-01-02 15:04:05"
const auditResultWindow = 10000

var auditOperations = map[string]string{
	http.MethodPost: "创建", http.MethodPut: "修改", http.MethodDelete: "删除",
}

// Only fixed, server-owned text can enter the new audit store. Some business
// replies include submitted parameter values or upstream error content.
func safeAuditMessage(out result) string {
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

func (s service) recordAssetAudit(r *http.Request, route auditRoute, outcome auditOutcome) error {
	app, actor := requestApp(r), r.Header.Get("userid")
	if app == "" || actor == "" {
		return nil
	}
	id := newID(false)
	now := time.Now()
	status := "fail"
	if outcome.status == http.StatusOK {
		status = "success"
	}
	path := strings.TrimSuffix(r.URL.Path, "/")
	if strings.HasPrefix(r.Pattern, Prefix+"/dynamicmenu/") {
		path = strings.TrimSuffix(r.Pattern, "/{$}")
	}
	row := doc{
		"id": id, "logId": newID(false), "businessId": newID(false),
		"operation": auditOperations[r.Method], "operationType": r.Method, "resourcePath": path,
		"opsAppid": app, "userAppid": app, "w3Account": actor, "createdBy": actor,
		"className": httpx.LegacyAuditControllerPrefix + route.class, "methodName": route.method,
		"status": status, "resultStatus": outcome.status, "message": outcome.message,
		"createdDate": now.Format(auditDateFormat), "timestamp": strconv.FormatInt(now.UnixMilli(), 10),
	}
	if route.description != "" {
		row["businessDesc"] = route.description
	}
	raw, err := json.Marshal(row)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Second)
	defer cancel()
	_, err = s.db.ExecContext(ctx, "INSERT INTO legacy_cmdb_documents(kind,id,payload) VALUES($1,$2,$3)", cmdbAuditCatalog, id, string(raw))
	if err == nil {
		project := r.PathValue("project")
		if project == "" {
			project = app
		}
		evOutcome := "success"
		if status != "success" {
			evOutcome = "failure"
		}
		_ = audit.RecordEnv(ctx, s.db, audit.Event{
			OccurredAt:   now.UTC(),
			ProjectID:    project,
			ActorID:      actor,
			Action:       "cmdb." + route.method,
			ResourceType: "cmdb." + route.class,
			ResourceID:   path,
			Outcome:      evOutcome,
			Detail: map[string]any{
				"operation":   auditOperations[r.Method],
				"method":      r.Method,
				"description": route.description,
				"message":     outcome.message,
			},
			LegacyRef: "cmdb_log:" + id,
		})
	}
	return err
}

const (
	auditApp          = "coalesce(nullif(payload->>'opsAppid',''),nullif(payload->>'ops_appid',''))"
	auditActor        = "coalesce(payload->>'w3Account',payload->>'w3_account')"
	auditUserApp      = "coalesce(payload->>'userAppid',payload->>'X_USER_APPID')"
	oldAuditOperation = "(payload->>'operation' LIKE '" + httpx.LegacyPrefix + "/cmdb/api/%')"
	auditPath         = "(CASE WHEN " + oldAuditOperation + " THEN payload->>'operation' ELSE payload->>'resourcePath' END)"
	auditOperation    = "(CASE WHEN " + oldAuditOperation + " THEN CASE coalesce(payload->>'operationType',payload->>'operation_type') WHEN 'POST' THEN '创建' WHEN 'PUT' THEN '修改' WHEN 'DELETE' THEN '删除' ELSE payload->>'operation' END ELSE payload->>'operation' END)"
	auditStatus       = "(CASE WHEN payload->>'status'='200' THEN 'success' WHEN payload->>'status' ~ '^-?[0-9]+$' THEN 'fail' ELSE payload->>'status' END)"
	auditResultStatus = "(CASE WHEN jsonb_exists(payload,'resultStatus') THEN payload->>'resultStatus' WHEN payload->>'status'='success' THEN '200' ELSE payload->>'status' END)"
	auditDate         = "coalesce(payload->>'createdDate',payload->>'created_date', CASE WHEN length(payload->>'timestamp')=19 THEN payload->>'timestamp' END)"
)

func auditScope(app string) predicate {
	p := where(cmdbAuditCatalog)
	p.add(auditApp+"=?", app)
	return p
}

func auditPredicate(app string, in url.Values) predicate {
	p := auditScope(app)
	for _, field := range []struct{ key, expr string }{
		{"id", "id"}, {"message", "payload->>'message'"},
		{"operationType", "coalesce(payload->>'operationType',payload->>'operation_type')"},
		{"resourcePath", auditPath}, {"resultStatus", auditResultStatus},
		{"className", "coalesce(payload->>'className',payload->>'class_name')"},
		{"methodName", "coalesce(payload->>'methodName',payload->>'method_name')"},
		{"businessId", "coalesce(payload->>'businessId',payload->>'business_id')"},
		{"logId", "coalesce(payload->>'logId',payload->>'log_id')"},
		{"businessDesc", "coalesce(payload->>'businessDesc',payload->>'business_desc')"},
	} {
		if value := in.Get(field.key); hasText(value) {
			p.add(field.expr+"=?", value)
		}
	}
	if operation := in.Get("operation"); hasText(operation) {
		field := auditOperation
		if strings.HasPrefix(operation, Prefix+"/") {
			field = auditPath
			operation = strings.TrimSuffix(operation, "/")
		}
		p.add(field+"=?", operation)
	}
	if status := in.Get("status"); hasText(status) {
		field := auditStatus
		if _, err := strconv.Atoi(status); err == nil {
			field = auditResultStatus
		}
		p.add(field+"=?", status)
	}
	for _, field := range []struct{ camel, original, expr string }{
		{"opsAppid", "ops_appid", auditApp}, {"w3Account", "w3_account", auditActor}, {"userAppid", "X_USER_APPID", auditUserApp},
	} {
		value := in.Get(field.camel)
		if value == "" {
			value = in.Get(field.original)
		}
		if hasText(value) {
			p.add(field.expr+" LIKE ?", auditContainsPattern(value))
		}
	}
	return p
}

// Elasticsearch wildcard syntax treats * and ? as wildcards. SQL uses % and _.
func auditContainsPattern(value string) string {
	var out strings.Builder
	out.WriteByte('%')
	escaped := false
	for _, char := range value {
		switch {
		case !escaped && char == '\\':
			escaped = true
			continue
		case !escaped && char == '*':
			out.WriteByte('%')
		case !escaped && char == '?':
			out.WriteByte('_')
		default:
			if char == '%' || char == '_' || char == '\\' {
				out.WriteByte('\\')
			}
			out.WriteRune(char)
		}
		escaped = false
	}
	if escaped {
		out.WriteString(`\\`)
	}
	out.WriteByte('%')
	return out.String()
}

func auditPage(in url.Values) (pageInfo, error) {
	page := pageInfo{PageNumber: 1, PageSize: 30}
	for _, field := range []struct {
		key   string
		value *int
	}{{"pageNumber", &page.PageNumber}, {"pageSize", &page.PageSize}} {
		if value := in.Get(field.key); value != "" {
			number, err := strconv.ParseInt(value, 10, 32)
			if err != nil {
				return page, err
			}
			*field.value = int(number)
		}
	}
	if page.PageNumber < 1 || page.PageSize < 1 {
		return page, invalid("pageSize/pageNumber is not valid")
	}
	start := int64(page.PageNumber-1) * int64(page.PageSize)
	if start+int64(page.PageSize) > auditResultWindow {
		return page, invalid("查找失败")
	}
	page.Start = int(start)
	return page, nil
}

func wireAudit(source doc) doc {
	out := doc{"data": "****", "ipAddress": "****"}
	for _, key := range strings.Fields("id operation status resultStatus resourcePath message timestamp") {
		if value, ok := source[key]; ok {
			out[key] = value
		}
	}
	for _, field := range []struct{ name, original string }{
		{"operationType", "operation_type"}, {"opsAppid", "ops_appid"}, {"userAppid", "X_USER_APPID"},
		{"w3Account", "w3_account"}, {"className", "class_name"}, {"methodName", "method_name"},
		{"businessId", "business_id"}, {"businessDesc", "business_desc"}, {"logId", "log_id"},
		{"createdBy", "created_by"}, {"createdDate", "created_date"},
		{"lastUpdatedBy", "last_updated_by"}, {"lastUpdatedDate", "last_updated_date"},
	} {
		if value, ok := source[field.name]; ok {
			out[field.name] = value
		} else if value, ok := source[field.original]; ok {
			out[field.name] = value
		}
	}
	if operation := source.str("operation"); strings.HasPrefix(operation, Prefix+"/") {
		out["resourcePath"] = operation
		if name := auditOperations[out.str("operationType")]; name != "" {
			out["operation"] = name
		}
	}
	if code, err := strconv.Atoi(javaValue(source["status"])); err == nil {
		out["resultStatus"], out["status"] = code, "fail"
		if code == http.StatusOK {
			out["status"] = "success"
		}
	}
	if !hasText(out.str("createdDate")) {
		if _, err := time.Parse(auditDateFormat, out.str("timestamp")); err == nil {
			out["createdDate"] = out["timestamp"]
		}
	}
	if !hasText(out.str("createdBy")) && hasText(out.str("w3Account")) {
		out["createdBy"] = out["w3Account"]
	}
	return out
}

func (s service) auditLog(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodDelete {
		assetHandler(s, w, r, func(in doc) (result, error) {
			return s.deleteAuditLog(r, in.str("id"))
		})
		return
	}
	in := r.URL.Query()
	page, err := auditPage(in)
	if err != nil {
		if IsBusinessError(err) {
			writeJSON(w, r, failure(err))
		} else {
			w.WriteHeader(http.StatusBadRequest)
		}
		return
	}

	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		writeJSON(w, r, failure(invalid("查找失败")))
		return
	}
	defer tx.Rollback()
	out, err := assetList(ctx, tx, auditPredicate(requestApp(r), in),
		auditDate+" DESC NULLS LAST,(payload->>'timestamp') DESC NULLS LAST,seq DESC", &page)
	if err != nil {
		writeJSON(w, r, failure(invalid("查找失败")))
		return
	}
	rows := out.Data.([]doc)
	for index, row := range rows {
		rows[index] = wireAudit(row)
	}
	out.Total = page.TotalSize
	writeJSON(w, r, out)
}

func (s service) deleteAuditLog(r *http.Request, id string) (result, error) {
	if !hasText(id) {
		return result{}, invalid("required params id is blank")
	}
	p := auditScope(requestApp(r))
	p.add("id=?", id)
	deleted, err := s.db.ExecContext(r.Context(), "DELETE FROM legacy_cmdb_documents WHERE "+p.sql(), p.args...)
	if err != nil {
		return result{}, invalid("删除失败")
	}
	if rows, err := deleted.RowsAffected(); err != nil || rows != 1 {
		return result{}, invalid("删除失败")
	}
	return success(nil), nil
}
