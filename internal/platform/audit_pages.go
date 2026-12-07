package platform

import (
	"database/sql"
	"net/http"
	"strconv"
	"strings"
)

func (s *Server) projectAudit(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.project(w, r, "viewer"); !ok {
		return
	}
	q := r.URL.Query()
	limit, ok := readLimit(w, r, 100, 300)
	if !ok {
		return
	}
	var before int64
	if raw := q.Get("before"); raw != "" {
		n, e := strconv.ParseInt(raw, 10, 64)
		if e != nil || n <= 0 {
			fail(w, 400, "审计游标无效")
			return
		}
		before = n
	}
	term := strings.TrimSpace(q.Get("q"))
	if len(term) > 256 {
		fail(w, 400, "搜索文本过长")
		return
	}
	ctx := r.Context()
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if e != nil {
		internalError(w, e)
		return
	}
	defer tx.Rollback()
	rows, e := projectRows(ctx, tx, `SELECT e.id,COALESCE(u.name,e.actor) AS actor,e.action,e.target,e.created_at AS "createdAt" FROM audit_events e LEFT JOIN users u ON u.id=e.actor WHERE e.project_id=$1 AND ($2::bigint=0 OR e.id<$2) AND ($3='' OR strpos(lower(e.action||' '||e.target||' '||COALESCE(u.name,e.actor)),lower($3))>0) ORDER BY e.id DESC LIMIT $4`, r.PathValue("project"), before, term, limit+1)
	if e != nil {
		internalError(w, e)
		return
	}
	more := len(rows) > limit
	if more {
		rows = rows[:limit]
	}
	writeJSON(w, 200, map[string]any{"items": rows, "hasMore": more})
}
