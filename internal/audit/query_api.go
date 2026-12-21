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

// An environment audit page follows its display order. UpperID excludes
// later inserts even when the recorded event time is older than this page.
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

func parseAuditFilter(w http.ResponseWriter, r *http.Request, project string, actor httpx.Actor) (auditFilter, bool) {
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
	fromRaw := q.Get("from")
	if fromRaw == "" {
		fromRaw = q.Get("startTime")
	}
	if t, err := parseAuditTime(fromRaw); err != nil {
		httpx.Fail(w, 400, "开始时间格式无效")
		return auditFilter{}, false
	} else {
		f.From = t
	}
	toRaw := q.Get("to")
	if toRaw == "" {
		toRaw = q.Get("endTime")
	}
	if t, err := parseAuditTime(toRaw); err != nil {
		httpx.Fail(w, 400, "结束时间格式无效")
		return auditFilter{}, false
	} else {
		f.To = t
	}
	if len(q["before"]) > 1 && project != "" {
		httpx.Fail(w, 400, "审计游标无效")
		return auditFilter{}, false
	}
	if raw := strings.TrimSpace(q.Get("before")); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
			f.Before = n
		} else {
			var c auditCursor
			if project == "" || len(raw) > 1024 || httpx.DecodeCursor(raw, &c) != nil || !c.valid() {
				httpx.Fail(w, 400, "审计游标无效")
				return auditFilter{}, false
			}
			f.Before, f.BeforeAt, f.UpperID = c.ID, c.At, c.UpperID
			if f.cursor(project, actor, c.At, c.ID) != raw {
				httpx.Fail(w, 400, "审计游标无效")
				return auditFilter{}, false
			}
		}
	}
	return f, true
}

// Some imported events predate write-side redaction. Only mutate the
// decoded response, after verifying the original signed event.
var auditKeySeparators = strings.NewReplacer("_", "", "-", "", ".", "", " ", "")

func maskEnvDetail(value any) {
	switch v := value.(type) {
	case map[string]any:
		for k, child := range v {
			if isSensitiveLogKey(auditKeySeparators.Replace(k)) {
				v[k] = "******"
			} else {
				maskEnvDetail(child)
			}
		}
	case []any:
		for _, child := range v {
			maskEnvDetail(child)
		}
	}
}

func queryAuditTable(ctx context.Context, db *sql.DB, scope, projectID string, f auditFilter) ([]UnifiedAuditEntry, bool, int64, bool, error) {
	keyIDExpr := "''::text"
	if auditSignKeyIDColumnPresent.Load() {
		keyIDExpr = "coalesce(e.sign_key_id,'')"
	}
	table := "audit_platform_logs"
	selectCols := `e.id, ''::text, e.occurred_at, e.actor_type, e.actor_id,
 COALESCE(NULLIF(NULLIF(e.actor_name,''), e.actor_id), NULLIF(u.name,''), NULLIF(u.username,''), e.actor_id),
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
 COALESCE(NULLIF(NULLIF(e.actor_name,''), e.actor_id), NULLIF(u.name,''), NULLIF(u.username,''), e.actor_id),
 e.action, e.resource_type, e.resource_id, e.outcome, e.source_ip, e.request_id,
 e.detail, e.signature, e.sign_algorithm, ` + keyIDExpr
		add("e.project_id = ?", projectID)
		add("e.id <= ?", f.UpperID)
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
		// Match the environment search box (actor, action, object). Counting
		// matches against raw historical detail would reveal masked values.
		fields := "e.action||' '||e.resource_type||' '||e.resource_id||' '||e.actor_id||' '||coalesce(e.actor_name,'')||' '||coalesce(u.name,'')"
		if scope == "platform" {
			fields += "||' '||e.detail::text"
		}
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

	pageConds := append([]string(nil), conds...)
	pageArgs := append([]any(nil), args...)
	if f.Before > 0 {
		pageArgs = append(pageArgs, f.Before)
		if f.BeforeAt.IsZero() {
			pageConds = append(pageConds, fmt.Sprintf("e.id < $%d", len(pageArgs)))
		} else {
			pageArgs = append(pageArgs, f.BeforeAt)
			pageConds = append(pageConds, fmt.Sprintf("(e.occurred_at,e.id) < ($%d,$%d)", len(pageArgs), len(pageArgs)-1))
		}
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
		if scope == "environment" {
			maskEnvDetail(e.Detail)
		}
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
	f, ok := parseAuditFilter(w, r, "", httpx.Actor{})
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
	actor, ok := s.ProjectAuth(w, r, "viewer")
	if !ok {
		return
	}
	project := r.PathValue("project")
	f, ok := parseAuditFilter(w, r, project, actor)
	if !ok {
		return
	}
	if f.UpperID == 0 {
		// Only first pages and legacy numeric links need a new upper bound.
		if err := s.DB.QueryRowContext(r.Context(), "SELECT coalesce(max(id),0) FROM audit_env_events WHERE project_id=$1", project).Scan(&f.UpperID); err != nil {
			httpx.InternalError(w, err)
			return
		}
		if f.Before > 0 {
			// Resolve the old numeric anchor inside this environment. For a missing
			// or purged anchor, retain the original numeric upper-bound behavior.
			err := s.DB.QueryRowContext(r.Context(), "SELECT occurred_at FROM audit_env_events WHERE project_id=$1 AND id=$2 ORDER BY occurred_at DESC LIMIT 1", project, f.Before).Scan(&f.BeforeAt)
			if err != nil && err != sql.ErrNoRows {
				httpx.InternalError(w, err)
				return
			}
		}
	}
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
