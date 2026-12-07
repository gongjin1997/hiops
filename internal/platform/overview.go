package platform

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"time"
)

type releaseCursor struct {
	Time time.Time `json:"t"`
	ID   string    `json:"id"`
}

func encodeReleaseCursor(r releaseRecord) string {
	b, _ := json.Marshal(releaseCursor{r.CreatedAt, r.ID})
	return base64.RawURLEncoding.EncodeToString(b)
}
func parseReleaseCursor(s string) (releaseCursor, error) {
	var c releaseCursor
	b, e := base64.RawURLEncoding.DecodeString(s)
	if e != nil || len(b) > 400 || json.Unmarshal(b, &c) != nil || c.Time.IsZero() || !validReleaseText(c.ID, 128) {
		return c, changeBad("发布分页游标无效")
	}
	return c, nil
}
func readLimit(w http.ResponseWriter, r *http.Request, fallback, max int) (int, bool) {
	v := r.URL.Query().Get("limit")
	if v == "" {
		return fallback, true
	}
	n, e := strconv.Atoi(v)
	if e != nil || n < 1 || n > max {
		fail(w, 400, "分页大小无效")
		return 0, false
	}
	return n, true
}
func (s *Server) projectOverview(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.project(w, r, "viewer"); !ok {
		return
	}
	days := 7
	if v := r.URL.Query().Get("days"); v != "" {
		n, e := strconv.Atoi(v)
		if e != nil || (n != 7 && n != 14) {
			fail(w, 400, "统计周期可选 7 或 14 天")
			return
		}
		days = n
	}
	zone := r.URL.Query().Get("timezone")
	if zone == "" {
		zone = "UTC"
	}
	if _, e := time.LoadLocation(zone); e != nil || len(zone) > 128 {
		fail(w, 400, "时区无效")
		return
	}
	ctx, p := r.Context(), r.PathValue("project")
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if e != nil {
		internalError(w, e)
		return
	}
	defer tx.Rollback()
	var total, active, online, nodes, configs, artifacts int64
	e = tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM relay_releases WHERE project_id=$1),(SELECT count(*) FROM relay_releases WHERE project_id=$1 AND status IN('queued','running')),
 (SELECT count(*) FROM nodes WHERE project_id=$1 AND disabled_at IS NULL AND last_seen>=now()-interval '2 minutes'),(SELECT count(*) FROM nodes WHERE project_id=$1),(SELECT count(*) FROM config_sets WHERE project_id=$1),(SELECT count(*) FROM artifacts WHERE project_id=$1)`, p).Scan(&total, &active, &online, &nodes, &configs, &artifacts)
	if e != nil {
		internalError(w, e)
		return
	}
	daysData, e := projectRows(ctx, tx, `WITH counts AS(SELECT (created_at AT TIME ZONE $2)::date AS day,count(*) AS total,count(*) FILTER(WHERE status='succeeded') AS done FROM relay_releases WHERE project_id=$1 AND created_at>=((((CURRENT_TIMESTAMP AT TIME ZONE $2)::date-($3::int-1))::timestamp) AT TIME ZONE $2) GROUP BY 1)
 SELECT to_char(d.day,'YYYY-MM-DD') AS day,COALESCE(c.total,0) AS total,COALESCE(c.done,0) AS done FROM generate_series((CURRENT_TIMESTAMP AT TIME ZONE $2)::date-($3::int-1),(CURRENT_TIMESTAMP AT TIME ZONE $2)::date,interval '1 day') d(day) LEFT JOIN counts c ON c.day=d.day::date ORDER BY d.day`, p, zone, days)
	if e != nil {
		internalError(w, e)
		return
	}
	if e = tx.Commit(); e != nil {
		internalError(w, e)
		return
	}
	writeJSON(w, 200, map[string]any{"total": total, "active": active, "online": online, "nodes": nodes, "configs": configs, "artifacts": artifacts, "days": daysData, "timezone": zone})
}

type releasePage struct {
	Items []releaseRecord `json:"items"`
	Next  string          `json:"next"`
}

func loadReleasePage(ctx context.Context, tx *sql.Tx, p string, limit int, before releaseCursor, status, term string) (releasePage, error) {
	page := releasePage{Items: []releaseRecord{}}
	var at any
	if !before.Time.IsZero() {
		at = before.Time
	}
	rows, e := tx.QueryContext(ctx, `SELECT `+releaseColumns+` FROM relay_releases WHERE project_id=$1 AND ($2='' OR status=$2)
 AND ($3='' OR strpos(lower(name||' '||application||' '||artifact_name||' '||environment),lower($3))>0)
 AND ($4::timestamptz IS NULL OR (created_at,id)<($4::timestamptz,$5::text))
 ORDER BY created_at DESC,id DESC LIMIT $6`, p, status, term, at, before.ID, limit+1)
	if e != nil {
		return page, e
	}
	defer rows.Close()
	for rows.Next() {
		v, e := readRelease(rows)
		if e != nil {
			return page, e
		}
		page.Items = append(page.Items, v)
	}
	if e = rows.Err(); e != nil {
		return page, e
	}
	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
		page.Next = encodeReleaseCursor(page.Items[limit-1])
	}
	if e = loadReleaseNodes(ctx, tx, page.Items); e != nil {
		return page, e
	}
	return page, nil
}
