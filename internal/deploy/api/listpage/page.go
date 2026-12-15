// Package listpage implements opt-in paging after deployment visibility checks.
package listpage

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/lib/pq"

	"hiops/internal/httpx"
	"hiops/internal/openapi"
)

// Metadata is embedded by pointer so legacy responses omit the entire set.
// Paged empty results must include both zero counts.
type Metadata struct {
	Page     int   `json:"page" label:"页码" minimum:"1"`
	PageSize int   `json:"pageSize" label:"单页条数" minimum:"1" maximum:"200"`
	Total    int64 `json:"total" label:"搜索匹配的有权总数" minimum:"0"`
	TabTotal int64 `json:"tabTotal" label:"未搜索的有权总数" minimum:"0"`
}

type Window struct {
	meta   Metadata
	query  string
	offset int64
}

func Operation(search string) openapi.OperationOverride {
	return openapi.OperationOverride{
		Description: "显式指定 page 或 pageSize 时按权限和搜索条件分页，同时返回 page、pageSize、total 和 tabTotal。未指定时保留原列表行为。",
		QueryParameters: []map[string]any{
			{"name": "q", "in": "query", "description": search + "，分页时按字面匹配，忽略大小写及首尾空白", "schema": map[string]any{"type": "string"}},
			{"name": "page", "in": "query", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": 100000, "default": 1}},
			{"name": "pageSize", "in": "query", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": httpx.MaxPageSize, "default": 100}},
		},
	}
}

func Read(w http.ResponseWriter, r *http.Request) (*Window, bool) {
	q := r.URL.Query()
	if !q.Has("page") && !q.Has("pageSize") {
		return nil, true
	}
	pg, ok := httpx.ReadPageParams(w, r, 100, httpx.MaxPageSize)
	if !ok {
		return nil, false
	}
	if !utf8.ValidString(pg.Query) || strings.ContainsRune(pg.Query, 0) {
		httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, "搜索内容无效", map[string]any{"field": "q"})
		return nil, false
	}
	return &Window{meta: Metadata{Page: pg.Page, PageSize: pg.PageSize}, query: strings.ToLower(pg.Query), offset: int64(pg.Offset())}, true
}

func (p *Window) Metadata() *Metadata {
	if p == nil {
		return nil
	}
	return &p.meta
}

// Include must be called exactly once per authorized row in stable order,
// even after filling the requested page.
func (p *Window) Include(fields ...string) bool {
	if p == nil {
		return true
	}
	p.meta.TabTotal++
	if p.query != "" {
		matched := false
		for _, value := range fields {
			if strings.Contains(strings.ToLower(value), p.query) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	p.meta.Total++
	return p.meta.Total > p.offset && p.meta.Total <= p.offset+int64(p.meta.PageSize)
}

func (p *Window) Complete(n int) bool {
	return p == nil || int64(n) == min(int64(p.meta.PageSize), max(0, p.meta.Total-p.offset))
}

const templatesFrom = `
 FROM (SELECT id,payload,seq FROM deploy_templates WHERE family='dp_appmodel_t') t
 FULL JOIN deploy_template_versions v USING(id)
 WHERE coalesce(t.payload->>'appId','') IN ('',$1) AND coalesce(v.payload->>'appId','') IN ('',$1)`
const templateBodies = `SELECT coalesce(t.id,v.id),v.payload-'v1Revisions',t.payload` + templatesFrom
const templateOrder = ` ORDER BY t.seq DESC NULLS LAST,v.seq DESC`
const stableOrder = templateOrder + `,coalesce(t.id,v.id) COLLATE "C"`

// Keep scope aliases, identity, current-version selection and searchable
// fields. Leave step definitions and parameter bodies in PostgreSQL until
// after the page is selected. Invalid history stays invalid for readHistory.
const omitted = `ARRAY['steps','parameters','stepParams','declaredVars','description','descInfo','v1Revisions']`
const headers = `SELECT coalesce(t.id,v.id),
 CASE WHEN jsonb_typeof(v.payload->'versions')='array' THEN
  jsonb_set(v.payload-` + omitted + `,'{versions}',coalesce((
   SELECT jsonb_agg(CASE WHEN jsonb_typeof(x.doc)='object' THEN x.doc-` + omitted + ` ELSE x.doc END ORDER BY x.n)
   FROM jsonb_array_elements(v.payload->'versions') WITH ORDINALITY AS x(doc,n)
  ),'[]'::jsonb))
 ELSE v.payload-` + omitted + ` END,
 t.payload-` + omitted + templatesFrom + stableOrder

// TemplateRows preserves the legacy pre-filter LIMIT. With explicit paging
// it retains only page IDs and fetches their full records in the same snapshot.
func (p *Window) TemplateRows(ctx context.Context, tx *sql.Tx, app string, limit int,
	selectRow func(id string, parent, bridge []byte) (bool, error)) (*sql.Rows, error) {
	if p == nil {
		return tx.QueryContext(ctx, templateBodies+templateOrder+" LIMIT $2", app, limit)
	}
	rows, err := tx.QueryContext(ctx, headers, app)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make([]string, 0, p.meta.PageSize)
	for rows.Next() {
		var id string
		var parent, bridge []byte
		if err := rows.Scan(&id, &parent, &bridge); err != nil {
			return nil, err
		}
		take, err := selectRow(id, parent, bridge)
		if err != nil {
			return nil, err
		}
		if take {
			ids = append(ids, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return tx.QueryContext(ctx, templateBodies+` AND coalesce(t.id,v.id)=ANY($2::text[])`+stableOrder, app, pq.Array(ids))
}
