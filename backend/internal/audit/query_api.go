package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/store"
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
	BeforeAt     time.Time
	UpperID      int64
	Limit        int
}

// Pages follow display order. UpperID excludes later inserts, including backdated events.
type auditCursor struct {
	At      time.Time `json:"at"`
	ID      int64     `json:"id"`
	UpperID int64     `json:"upper"`
	Scope   string    `json:"scope"`
}

// A first-page cursor carries the same upper bound and scope as a continuation,
// but no row anchor. Reusing it for export also recomputes the bounded total.
func (c auditCursor) valid() bool {
	return c.UpperID > 0 && c.ID >= 0 && c.ID <= c.UpperID && (c.ID == 0) == c.At.IsZero()
}

func (f auditFilter) cursor(project string, actor httpx.Actor, at time.Time, id int64) string {
	c := auditCursor{At: at.UTC(), ID: id, UpperID: f.UpperID}
	raw, _ := json.Marshal([]any{"audit-logs", project, actor.SubjectType, actor.ID, f.Actor, f.ActorType, f.ResourceType, f.ResourceID, f.Object, f.Action, f.Outcome, f.Query, f.From, f.To, c})
	c.Scope = store.TokenDigest(string(raw))
	return httpx.EncodeCursor(c)
}

func parseAuditTime(raw string) (*time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return nil, err
	}
	u := t.UTC()
	return &u, nil
}

func parseAuditFilter(w http.ResponseWriter, r *http.Request, project string, actor httpx.Actor) (auditFilter, bool) {
	limit, ok := httpx.ReadLimit(w, r, 50, 300)
	if !ok {
		return auditFilter{}, false
	}
	q := r.URL.Query()
	for field, values := range q {
		switch field {
		case "actor", "actorType", "resourceType", "resourceId", "object", "action", "outcome", "q", "limit", "from", "to", "before":
			if len(values) == 1 {
				continue
			}
		}
		httpx.Fail(w, 400, "审计筛选参数无效")
		return auditFilter{}, false
	}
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
	if len(f.Actor) > 256 || len(f.ActorType) > 128 || len(f.Outcome) > 128 || len(f.ResourceType) > 128 || len(f.ResourceID) > 256 ||
		len(f.Object) > 256 || len(f.Action) > 256 || len(f.Query) > 256 {
		httpx.Fail(w, 400, "筛选参数过长")
		return auditFilter{}, false
	}
	var err error
	if f.From, err = parseAuditTime(q.Get("from")); err != nil {
		httpx.Fail(w, 400, "开始时间格式无效")
		return auditFilter{}, false
	}
	if f.To, err = parseAuditTime(q.Get("to")); err != nil {
		httpx.Fail(w, 400, "结束时间格式无效")
		return auditFilter{}, false
	}
	if f.From != nil && f.To != nil && f.From.After(*f.To) {
		httpx.Fail(w, 400, "开始时间不能晚于结束时间")
		return auditFilter{}, false
	}
	if raw := strings.TrimSpace(q.Get("before")); raw != "" {
		var c auditCursor
		if len(raw) > 1024 || httpx.DecodeCursor(raw, &c) != nil || !c.valid() {
			httpx.Fail(w, 400, "审计游标无效")
			return auditFilter{}, false
		}
		f.Before, f.BeforeAt, f.UpperID = c.ID, c.At, c.UpperID
		if f.cursor(project, actor, c.At, c.ID) != raw {
			httpx.Fail(w, 400, "审计游标无效")
			return auditFilter{}, false
		}
	}
	return f, true
}

// Verify the signed event before masking the decoded response.
var auditKeySeparators = strings.NewReplacer("_", "", "-", "", ".", "", " ", "")

func maskDetail(value any) {
	switch v := value.(type) {
	case map[string]any:
		for k, child := range v {
			if isSensitiveLogKey(auditKeySeparators.Replace(k)) {
				v[k] = "******"
			} else {
				maskDetail(child)
			}
		}
	case []any:
		for _, child := range v {
			maskDetail(child)
		}
	}
}

func queryAuditTable(ctx context.Context, db *sql.DB, scope, projectID string, f auditFilter) ([]UnifiedAuditEntry, bool, int64, bool, error) {
	table, envColumn := "audit_platform_logs", "''::text"
	if scope == "environment" {
		table, envColumn = "audit_env_events", "e.environment_id"
	}
	selectCols := `e.id, ` + envColumn + `, e.occurred_at, e.actor_type, e.actor_id,
 COALESCE(NULLIF(NULLIF(e.actor_name,''), e.actor_id), NULLIF(u.name,''), NULLIF(u.username,''), e.actor_id),
 e.action, e.resource_type, e.resource_id, e.outcome, e.source_ip, e.request_id,
 e.detail, e.signature, e.sign_algorithm, e.sign_key_id`
	conds := []string{"e.id <= $1"}
	args := []any{f.UpperID}
	add := func(expr string, val any) {
		args = append(args, val)
		conds = append(conds, strings.ReplaceAll(expr, "?", fmt.Sprintf("$%d", len(args))))
	}
	if scope == "environment" {
		add("e.environment_id = ?", projectID)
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
		// Search only the fields named in the UI. Details are masked after verification.
		fields := "e.action||' '||e.resource_type||' '||e.resource_id||' '||e.actor_id||' '||coalesce(e.actor_name,'')||' '||coalesce(u.name,'')"
		add("strpos(lower("+fields+"), lower(?))>0", f.Query)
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

	if f.Before > 0 {
		args = append(args, f.BeforeAt, f.Before)
		conds = append(conds, fmt.Sprintf("(e.occurred_at,e.id) < ($%d,$%d)", len(args)-1, len(args)))
	}
	args = append(args, f.Limit+1)
	query := fmt.Sprintf("SELECT %s FROM %s e LEFT JOIN iam_users u ON u.id=e.actor_id WHERE %s ORDER BY e.occurred_at DESC, e.id DESC LIMIT $%d", selectCols, table, strings.Join(conds, " AND "), len(args))
	rows, err := db.QueryContext(ctx, query, args...)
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
		maskDetail(e.Detail)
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
	if actor, ok := s.PlatformAuth(w, r); ok {
		s.list(w, r, "platform", "", actor)
	}
}

// ListEnvAuditLogs handles GET /api/v1/environments/{environment}/audit-logs.
func (s SearchService) ListEnvAuditLogs(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "viewer")
	if !ok {
		return
	}
	project := r.PathValue("environment")
	if project == "" {
		httpx.Fail(w, 400, "环境不能为空")
		return
	}
	s.list(w, r, "environment", project, actor)
}

func (s SearchService) list(w http.ResponseWriter, r *http.Request, scope, project string, actor httpx.Actor) {
	f, ok := parseAuditFilter(w, r, project, actor)
	if !ok {
		return
	}
	if f.UpperID == 0 {
		var row *sql.Row
		if scope == "environment" {
			row = s.DB.QueryRowContext(r.Context(), "SELECT coalesce(max(id),0) FROM audit_env_events WHERE environment_id=$1", project)
		} else {
			row = s.DB.QueryRowContext(r.Context(), "SELECT coalesce(max(id),0) FROM audit_platform_logs")
		}
		if err := row.Scan(&f.UpperID); err != nil {
			httpx.InternalError(w, err)
			return
		}
	}
	items, hasMore, total, totalCapped, err := queryAuditTable(r.Context(), s.DB, scope, project, f)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	resp := map[string]any{
		"items":   items,
		"hasMore": hasMore,
		"total":   total,
	}
	if f.UpperID > 0 {
		resp["first"] = f.cursor(project, actor, time.Time{}, 0)
	}
	if hasMore && len(items) > 0 {
		last := items[len(items)-1]
		resp["next"] = f.cursor(project, actor, last.OccurredAt, last.ID)
	}
	w.Header().Set("Cache-Control", "private, no-store")
	if totalCapped {
		resp["totalCapped"] = true
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}
