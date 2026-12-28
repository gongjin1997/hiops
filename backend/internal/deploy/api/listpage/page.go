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

// 列表和详情读取同一份修订，筛选页码时只读名称和版本号。
const TemplateSelect = `SELECT t.id,t.app_id,coalesce(t.source_version_id,''),v.version,v.revision,
 v.name,v.description,v.parameters,v.steps,v.created_by,v.updated_by,v.updated_at
 FROM deploy_templates t JOIN deploy_template_versions v ON v.template_id=t.id
 WHERE t.app_id=$1`

// 运行组分页和详情按同一范围取版本，不加载历史成员。
const GroupSelect = `SELECT t.id,t.name,t.revision,v.version,v.description,v.members,v.updated_by,v.updated_at
 FROM deploy_run_groups t JOIN deploy_run_group_versions v ON v.group_id=t.id
 WHERE t.app_id=$1 AND t.deleted_at IS NULL`

func (p *Window) TemplateRows(ctx context.Context, tx *sql.Tx, app string, limit int) (*sql.Rows, error) {
	return p.rows(ctx, tx, app, limit, TemplateSelect+" AND v.is_current",
		`SELECT t.id,v.name,v.version FROM deploy_templates t
		JOIN deploy_template_versions v ON v.template_id=t.id AND v.is_current WHERE t.app_id=$1`)
}

func (p *Window) GroupRows(ctx context.Context, tx *sql.Tx, app string) (*sql.Rows, error) {
	return p.rows(ctx, tx, app, 100, GroupSelect+" AND v.version=t.current_version",
		`SELECT t.id,t.name,'' FROM deploy_run_groups t WHERE t.app_id=$1 AND t.deleted_at IS NULL`)
}

// 名称搜索保持与页面一致的大小写和字面量语义，只解码当前页的内容。
func (p *Window) rows(ctx context.Context, tx *sql.Tx, app string, limit int, current, fields string) (*sql.Rows, error) {
	const currentOrder = ` ORDER BY t.seq DESC,t.id COLLATE "C"`
	if p == nil {
		return tx.QueryContext(ctx, current+currentOrder+" LIMIT $2", app, limit)
	}
	rows, err := tx.QueryContext(ctx, fields+currentOrder, app)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := make([]string, 0, p.meta.PageSize)
	for rows.Next() {
		var id, name, version string
		if err := rows.Scan(&id, &name, &version); err != nil {
			return nil, err
		}
		if p.Include(name, version) {
			ids = append(ids, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return tx.QueryContext(ctx, current+` AND t.id=ANY($2::text[])`+currentOrder, app, pq.Array(ids))
}
