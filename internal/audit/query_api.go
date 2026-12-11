package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hiops/internal/httpx"
)

// SearchService serves the unified signed platform and environment audit search endpoints (方案 6.3).
type SearchService struct {
	DB           *sql.DB
	PlatformAuth func(http.ResponseWriter, *http.Request) (httpx.Actor, bool)
	ProjectAuth  func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool)
}

type auditFilter struct {
	Actor        string
	ActorType    string
	ResourceType string
	ResourceID   string
	Object       string
	Action       string
	Outcome      string
	Query        string
	From         *time.Time
	To           *time.Time
	Before       int64
	Limit        int
}

func parseAuditTime(raw string) (*time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05",
		"2006-01-02",
	} {
		if t, err := time.Parse(layout, raw); err == nil {
			u := t.UTC()
			return &u, nil
		}
	}
	return nil, fmt.Errorf("时间格式无效：%s", raw)
}

func parseAuditFilter(w http.ResponseWriter, r *http.Request) (auditFilter, bool) {
	limit, ok := httpx.ReadLimit(w, r, 50, 300)
	if !ok {
		return auditFilter{}, false
	}
	q := r.URL.Query()
	f := auditFilter{
		Actor:        strings.TrimSpace(q.Get("actor")),
		ActorType:    strings.TrimSpace(q.Get("actorType")),
		ResourceType: strings.TrimSpace(q.Get("resourceType")),
		ResourceID:   strings.TrimSpace(q.Get("resourceId")),
		Object:       strings.TrimSpace(q.Get("object")),
		Action:       strings.TrimSpace(q.Get("action")),
		Outcome:      strings.TrimSpace(q.Get("outcome")),
		Query:        strings.TrimSpace(q.Get("q")),
		Limit:        limit,
	}
	if len(f.Actor) > 256 || len(f.ResourceType) > 128 || len(f.ResourceID) > 256 ||
		len(f.Object) > 256 || len(f.Action) > 256 || len(f.Query) > 256 {
		httpx.Fail(w, 400, "筛选参数过长")
		return auditFilter{}, false
	}
	if raw := strings.TrimSpace(q.Get("before")); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n <= 0 {
			httpx.Fail(w, 400, "审计游标无效")
			return auditFilter{}, false
		}
		f.Before = n
	}
	fromRaw := q.Get("from")
	if fromRaw == "" {
		fromRaw = q.Get("startTime")
	}
	if t, err := parseAuditTime(fromRaw); err != nil {
		httpx.Fail(w, 400, err.Error())
		return auditFilter{}, false
	} else {
		f.From = t
	}
	toRaw := q.Get("to")
	if toRaw == "" {
		toRaw = q.Get("endTime")
	}
	if t, err := parseAuditTime(toRaw); err != nil {
		httpx.Fail(w, 400, err.Error())
		return auditFilter{}, false
	} else {
		f.To = t
	}
	return f, true
}

func queryAuditTable(ctx context.Context, db *sql.DB, scope, projectID string, f auditFilter) ([]UnifiedAuditEntry, bool, int64, bool, error) {
	keyIDExpr := "''::text"
	if auditSignKeyIDColumnPresent.Load() {
		keyIDExpr = "coalesce(e.sign_key_id,'')"
	}
	table := "audit_platform_logs"
	selectCols := `e.id, ''::text, e.occurred_at, e.actor_type, e.actor_id,
 COALESCE(NULLIF(e.actor_name,''), u.name, e.actor_id),
 e.action, e.resource_type, e.resource_id, e.outcome, e.source_ip, e.request_id,
 e.detail, e.signature, e.sign_algorithm, ` + keyIDExpr
	conds := []string{"true"}
	args := []any{}
	add := func(expr string, val any) {
		args = append(args, val)
		conds = append(conds, strings.ReplaceAll(expr, "?", fmt.Sprintf("$%d", len(args))))
	}
	if scope == "environment" {
		table = "audit_env_events"
		selectCols = `e.id, e.project_id, e.occurred_at, e.actor_type, e.actor_id,
 COALESCE(NULLIF(e.actor_name,''), u.name, e.actor_id),
 e.action, e.resource_type, e.resource_id, e.outcome, e.source_ip, e.request_id,
 e.detail, e.signature, e.sign_algorithm, ` + keyIDExpr
		add("e.project_id = ?", projectID)
	}
	if f.Actor != "" {
		add("(strpos(lower(e.actor_id), lower(?))>0 OR strpos(lower(coalesce(e.actor_name,'')), lower(?))>0 OR strpos(lower(coalesce(u.name,'')), lower(?))>0 OR strpos(lower(coalesce(u.username,'')), lower(?))>0)", f.Actor)
	}
	if f.ActorType != "" {
		add("e.actor_type = ?", strings.ToLower(f.ActorType))
	}
	if f.ResourceType != "" {
		add("strpos(lower(e.resource_type), lower(?))>0", f.ResourceType)
	}
	if f.ResourceID != "" {
		add("strpos(lower(e.resource_id), lower(?))>0", f.ResourceID)
	}
	if f.Object != "" {
		add("(strpos(lower(e.resource_type), lower(?))>0 OR strpos(lower(e.resource_id), lower(?))>0)", f.Object)
	}
	if f.Action != "" {
		add("strpos(lower(e.action), lower(?))>0", f.Action)
	}
	if f.Outcome != "" {
		add("e.outcome = ?", strings.ToLower(f.Outcome))
	}
	if f.From != nil {
		add("e.occurred_at >= ?", *f.From)
	}
	if f.To != nil {
		add("e.occurred_at <= ?", *f.To)
	}
	if f.Query != "" {
		add("strpos(lower(e.action||' '||e.resource_type||' '||e.resource_id||' '||e.actor_id||' '||coalesce(e.actor_name,'')||' '||coalesce(u.name,'')||' '||e.detail::text), lower(?))>0", f.Query)
	}

	whereSQL := strings.Join(conds, " AND ")
	const auditCountCap int64 = 10000
	var total int64
	var totalCapped bool
	if f.Before == 0 {
		if err := db.QueryRowContext(ctx, fmt.Sprintf("SELECT count(*) FROM (SELECT 1 FROM %s e LEFT JOIN iam_users u ON u.id=e.actor_id WHERE %s LIMIT %d) sub", table, whereSQL, auditCountCap+1), args...).Scan(&total); err != nil {
			return nil, false, 0, false, err
		}
		if total > auditCountCap {
			total = auditCountCap
			totalCapped = true
		}
	}

	pageConds := append([]string(nil), conds...)
	pageArgs := append([]any(nil), args...)
	if f.Before > 0 {
		pageArgs = append(pageArgs, f.Before)
		pageConds = append(pageConds, fmt.Sprintf("e.id < $%d", len(pageArgs)))
	}
	pageArgs = append(pageArgs, f.Limit+1)
	query := fmt.Sprintf("SELECT %s FROM %s e LEFT JOIN iam_users u ON u.id=e.actor_id WHERE %s ORDER BY e.occurred_at DESC, e.id DESC LIMIT $%d", selectCols, table, strings.Join(pageConds, " AND "), len(pageArgs))
	rows, err := db.QueryContext(ctx, query, pageArgs...)
	if err != nil {
		return nil, false, 0, false, err
	}
	defer rows.Close()

	items := make([]UnifiedAuditEntry, 0, f.Limit)
	for rows.Next() {
		var e UnifiedAuditEntry
		var detailRaw []byte
		if err = rows.Scan(&e.ID, &e.ProjectID, &e.OccurredAt, &e.ActorType, &e.ActorID, &e.ActorName,
			&e.Action, &e.ResourceType, &e.ResourceID, &e.Outcome, &e.SourceIP, &e.RequestID,
			&detailRaw, &e.Signature, &e.SignAlgorithm, &e.SignKeyID); err != nil {
			return nil, false, 0, false, err
		}
		if len(detailRaw) > 0 {
			_ = json.Unmarshal(detailRaw, &e.Detail)
		}
		if e.Detail == nil {
			e.Detail = map[string]any{}
		}
		e.VerificationStatus = VerifyEntryStatus(scope, e)
		e.Verified = e.VerificationStatus == VerifyStatusVerified
		items = append(items, e)
	}
	if err = rows.Err(); err != nil {
		return nil, false, 0, false, err
	}
	hasMore := len(items) > f.Limit
	if hasMore {
		items = items[:f.Limit]
	}
	return items, hasMore, total, totalCapped, nil
}

// ListPlatformAuditLogs handles GET /api/v1/system/audit-logs.
func (s SearchService) ListPlatformAuditLogs(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.PlatformAuth(w, r); !ok {
		return
	}
	f, ok := parseAuditFilter(w, r)
	if !ok {
		return
	}
	items, hasMore, total, totalCapped, err := queryAuditTable(r.Context(), s.DB, "platform", "", f)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	resp := map[string]any{
		"items":   items,
		"hasMore": hasMore,
		"total":   total,
	}
	if totalCapped {
		resp["totalCapped"] = true
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}

// ListEnvAuditLogs handles GET /api/v1/environments/{project}/audit-logs.
func (s SearchService) ListEnvAuditLogs(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	f, ok := parseAuditFilter(w, r)
	if !ok {
		return
	}
	project := r.PathValue("project")
	items, hasMore, total, totalCapped, err := queryAuditTable(r.Context(), s.DB, "environment", project, f)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	resp := map[string]any{
		"items":   items,
		"hasMore": hasMore,
		"total":   total,
	}
	if totalCapped {
		resp["totalCapped"] = true
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}
