package audit

import (
	"database/sql"
	"net/http"
	"strconv"
	"strings"

	"hiops/internal/httpx"
	"hiops/internal/store"
)

// PageService serves paginated environment audit queries.
type PageService struct {
	DB          *sql.DB
	ProjectAuth func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool)
}

func (s PageService) ProjectAudit(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	q := r.URL.Query()
	limit, ok := httpx.ReadLimit(w, r, 100, 300)
	if !ok {
		return
	}
	var before int64
	if raw := q.Get("before"); raw != "" {
		n, e := strconv.ParseInt(raw, 10, 64)
		if e != nil || n <= 0 {
			httpx.Fail(w, 400, "审计游标无效")
			return
		}
		before = n
	}
	term := strings.TrimSpace(q.Get("q"))
	if len(term) > 256 {
		httpx.Fail(w, 400, "搜索文本过长")
		return
	}
	ctx := r.Context()
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	defer tx.Rollback()
	rows, e := store.ProjectRows(ctx, tx, `SELECT e.id,COALESCE(u.name,nullif(e.actor_name,''),e.actor_id) AS actor,e.action,e.resource_id AS target,e.occurred_at AS "createdAt" FROM audit_env_events e LEFT JOIN iam_users u ON u.id=e.actor_id WHERE e.project_id=$1 AND ($2::bigint=0 OR e.id<$2) AND ($3='' OR strpos(lower(e.action||' '||e.resource_id||' '||COALESCE(u.name,nullif(e.actor_name,''),e.actor_id)),lower($3))>0) ORDER BY e.id DESC LIMIT $4`, r.PathValue("project"), before, term, limit+1)
	if e != nil {
		httpx.InternalError(w, e)
		return
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	httpx.WriteJSON(w, 200, map[string]any{"items": rows, "hasMore": more})
}
