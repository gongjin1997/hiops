package cmdb

import (
	"context"
	"database/sql"
	"fmt"
	"hiops/internal/audit"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/httpx"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const AuditCatalog = "cmdb_log"
const auditDateFormat = "2006-01-02 15:04:05"
const auditResultWindow = 10000

var auditOperations = map[string]string{
	http.MethodPost: "创建", http.MethodPut: "修改", http.MethodDelete: "删除",
}

func (s service) recordAssetAudit(r *http.Request, route auditRoute, outcome catalog.AuditOutcome) error {
	app, actor := catalog.RequestApp(r), r.Header.Get("userid")
	if app == "" || actor == "" {
		return nil
	}
	id := catalog.NewID(false)
	now := time.Now()
	status := "fail"
	if outcome.Status == http.StatusOK {
		status = "success"
	}
	path := strings.TrimSuffix(r.URL.Path, "/")
	if strings.HasPrefix(r.Pattern, Prefix+"/dynamicmenu/") {
		path = strings.TrimSuffix(r.Pattern, "/{$}")
	}
	detail := map[string]any{
		"id": id, "logId": catalog.NewID(false), "businessId": catalog.NewID(false),
		"operation": auditOperations[r.Method], "operationType": r.Method, "method": r.Method,
		"resourcePath": path, "opsAppid": app, "userAppid": app,
		"w3Account": actor, "createdBy": actor,
		"className": httpx.LegacyAuditControllerPrefix + route.class, "methodName": route.method,
		"status": status, "resultStatus": outcome.Status, "message": outcome.Message,
		"createdDate": now.Format(auditDateFormat), "timestamp": strconv.FormatInt(now.UnixMilli(), 10),
	}
	if route.description != "" {
		detail["businessDesc"] = route.description
		detail["description"] = route.description
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Second)
	defer cancel()
	project := r.PathValue("project")
	if project == "" {
		project = app
	}
	evOutcome := "success"
	if status != "success" {
		evOutcome = "failure"
	}
	return audit.RecordEnv(ctx, s.db, audit.Event{
		OccurredAt:   now.UTC(),
		ProjectID:    project,
		ActorID:      actor,
		Action:       "cmdb." + route.method,
		ResourceType: "cmdb." + route.class,
		ResourceID:   path,
		Outcome:      evOutcome,
		Detail:       detail,
		LegacyRef:    "cmdb_log:" + id,
	})
}

const (
	auditApp          = "coalesce(nullif(detail->>'opsAppid',''),nullif(detail->>'ops_appid',''))"
	auditActor        = "coalesce(detail->>'w3Account',detail->>'w3_account')"
	auditUserApp      = "coalesce(detail->>'userAppid',detail->>'X_USER_APPID')"
	oldAuditOperation = "(detail->>'operation' LIKE '" + httpx.LegacyPrefix + "/cmdb/api/%')"
	auditPath         = "(CASE WHEN " + oldAuditOperation + " THEN detail->>'operation' ELSE detail->>'resourcePath' END)"
	auditOperation    = "(CASE WHEN " + oldAuditOperation + " THEN CASE coalesce(detail->>'operationType',detail->>'operation_type') WHEN 'POST' THEN '创建' WHEN 'PUT' THEN '修改' WHEN 'DELETE' THEN '删除' ELSE detail->>'operation' END ELSE detail->>'operation' END)"
	auditStatus       = "(CASE WHEN detail->>'status'='200' THEN 'success' WHEN detail->>'status' ~ '^-?[0-9]+$' THEN 'fail' ELSE detail->>'status' END)"
	auditResultStatus = "(CASE WHEN jsonb_exists(detail,'resultStatus') THEN detail->>'resultStatus' WHEN detail->>'status'='success' THEN '200' ELSE detail->>'status' END)"
	auditDate         = "coalesce(detail->>'createdDate',detail->>'created_date', CASE WHEN length(detail->>'timestamp')=19 THEN detail->>'timestamp' END)"
)

func auditScope(app string) catalog.Predicate {
	p := catalog.Predicate{Table: "audit_env_events", Conditions: []string{"legacy_ref LIKE 'cmdb_log:%'"}}
	p.Add(auditApp+"=?", app)
	return p
}

func auditPredicate(app string, in url.Values) catalog.Predicate {
	p := auditScope(app)
	for _, field := range []struct{ key, expr string }{
		{"id", "coalesce(nullif(detail->>'id',''),substr(legacy_ref,10))"}, {"message", "detail->>'message'"},
		{"operationType", "coalesce(detail->>'operationType',detail->>'operation_type')"},
		{"resourcePath", auditPath}, {"resultStatus", auditResultStatus},
		{"className", "coalesce(detail->>'className',detail->>'class_name')"},
		{"methodName", "coalesce(detail->>'methodName',detail->>'method_name')"},
		{"businessId", "coalesce(detail->>'businessId',detail->>'business_id')"},
		{"logId", "coalesce(detail->>'logId',detail->>'log_id')"},
		{"businessDesc", "coalesce(detail->>'businessDesc',detail->>'business_desc')"},
	} {
		if value := in.Get(field.key); catalog.HasText(value) {
			p.Add(field.expr+"=?", value)
		}
	}
	if operation := in.Get("operation"); catalog.HasText(operation) {
		field := auditOperation
		if strings.HasPrefix(operation, Prefix+"/") {
			field = auditPath
			operation = strings.TrimSuffix(operation, "/")
		}
		p.Add(field+"=?", operation)
	}
	if status := in.Get("status"); catalog.HasText(status) {
		field := auditStatus
		if _, err := strconv.Atoi(status); err == nil {
			field = auditResultStatus
		}
		p.Add(field+"=?", status)
	}
	for _, field := range []struct{ camel, original, expr string }{
		{"opsAppid", "ops_appid", auditApp}, {"w3Account", "w3_account", auditActor}, {"userAppid", "X_USER_APPID", auditUserApp},
	} {
		value := in.Get(field.camel)
		if value == "" {
			value = in.Get(field.original)
		}
		if catalog.HasText(value) {
			p.Add(field.expr+" LIKE ?", auditContainsPattern(value))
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

func auditPage(in url.Values) (catalog.PageInfo, error) {
	page := catalog.PageInfo{PageNumber: 1, PageSize: 30}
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
		return page, catalog.Invalid("pageSize/pageNumber is not valid")
	}
	start := int64(page.PageNumber-1) * int64(page.PageSize)
	if start+int64(page.PageSize) > auditResultWindow {
		return page, catalog.Invalid("查找失败")
	}
	page.Start = int(start)
	return page, nil
}

func wireAudit(source catalog.Doc) catalog.Doc {
	out := catalog.Doc{"data": "****", "ipAddress": "****"}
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
	if operation := source.Str("operation"); strings.HasPrefix(operation, Prefix+"/") {
		out["resourcePath"] = operation
		if name := auditOperations[out.Str("operationType")]; name != "" {
			out["operation"] = name
		}
	}
	if code, err := strconv.Atoi(catalog.JavaValue(source["status"])); err == nil {
		out["resultStatus"], out["status"] = code, "fail"
		if code == http.StatusOK {
			out["status"] = "success"
		}
	}
	if !catalog.HasText(out.Str("createdDate")) {
		if _, err := time.Parse(auditDateFormat, out.Str("timestamp")); err == nil {
			out["createdDate"] = out["timestamp"]
		}
	}
	if !catalog.HasText(out.Str("createdBy")) && catalog.HasText(out.Str("w3Account")) {
		out["createdBy"] = out["w3Account"]
	}
	return out
}

func (s service) auditLog(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodDelete {
		catalog.AssetHandler(w, r, func(in catalog.Doc) (catalog.Result, error) {
			return s.deleteAuditLog(r, in.Str("id"))
		})
		return
	}
	in := r.URL.Query()
	page, err := auditPage(in)
	if err != nil {
		if catalog.IsBusinessError(err) {
			catalog.WriteJSON(w, r, catalog.Failure(err))
		} else {
			w.WriteHeader(http.StatusBadRequest)
		}
		return
	}

	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		catalog.WriteJSON(w, r, catalog.Failure(catalog.Invalid("查找失败")))
		return
	}
	defer tx.Rollback()
	p := auditPredicate(catalog.RequestApp(r), in)
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM audit_env_events WHERE "+p.SQL(), p.Args...).Scan(&page.TotalSize); err != nil {
		catalog.WriteJSON(w, r, catalog.Failure(catalog.Invalid("查找失败")))
		return
	}
	p.Args = append(p.Args, page.PageSize, page.Start)
	query := fmt.Sprintf("SELECT detail, actor_type, actor_id, actor_name FROM audit_env_events WHERE %s ORDER BY %s LIMIT $%d OFFSET $%d",
		p.SQL(), auditDate+" DESC NULLS LAST,(detail->>'timestamp') DESC NULLS LAST,id DESC",
		len(p.Args)-1, len(p.Args))
	sqlRows, err := tx.QueryContext(ctx, query, p.Args...)
	if err != nil {
		catalog.WriteJSON(w, r, catalog.Failure(catalog.Invalid("查找失败")))
		return
	}
	rows := make([]catalog.Doc, 0)
	hints := make([]auditActorHint, 0)
	for sqlRows.Next() {
		var detailRaw []byte
		var actorType, actorID, actorName string
		if scanErr := sqlRows.Scan(&detailRaw, &actorType, &actorID, &actorName); scanErr != nil {
			_ = sqlRows.Close()
			catalog.WriteJSON(w, r, catalog.Failure(catalog.Invalid("查找失败")))
			return
		}
		d, parseErr := scanAuditDetailBytes(detailRaw)
		if parseErr != nil {
			_ = sqlRows.Close()
			catalog.WriteJSON(w, r, catalog.Failure(catalog.Invalid("查找失败")))
			return
		}
		wired := wireAudit(d)
		rows = append(rows, wired)
		hints = append(hints, extractLogActorHint(d, actorType, actorID, actorName))
	}
	if err := sqlRows.Err(); err != nil {
		_ = sqlRows.Close()
		catalog.WriteJSON(w, r, catalog.Failure(catalog.Invalid("查找失败")))
		return
	}
	_ = sqlRows.Close()
	if err := enrichAuditDocsTx(ctx, tx, rows, hints); err != nil {
		catalog.WriteJSON(w, r, catalog.Failure(catalog.Invalid("查找失败")))
		return
	}
	out := catalog.Success(rows)
	out.PageInfo = &page
	out.Total = page.TotalSize
	catalog.WriteJSON(w, r, out)
}

func (s service) deleteAuditLog(_ *http.Request, id string) (catalog.Result, error) {
	if !catalog.HasText(id) {
		return catalog.Result{}, catalog.Invalid("required params id is blank")
	}
	// Unified audit records in audit_env_events are append-only and tamper-evident (P4-05/P4-12).
	return catalog.Result{}, catalog.Invalid("删除失败")
}
