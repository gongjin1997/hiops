// Package listpage 按应用在数据库内分页读取当前部署模板和运行组。
package listpage

import (
	"context"
	"database/sql"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"hiops/internal/httpx"
	"hiops/internal/openapi"
)

// Metadata 也随空页返回，区分搜索无结果和当前页超出范围。
type Metadata struct {
	Page     int   `json:"page" label:"页码" minimum:"1" required:"true"`
	PageSize int   `json:"pageSize" label:"单页条数" minimum:"1" maximum:"200" required:"true"`
	Total    int64 `json:"total" label:"搜索匹配的有权总数" minimum:"0" required:"true"`
	TabTotal int64 `json:"tabTotal" label:"未搜索的有权总数" minimum:"0" required:"true"`
}

type Window struct {
	Metadata
	query  string
	offset int64
}

func Operation(search string) openapi.OperationOverride {
	return openapi.OperationOverride{
		Description: "按应用和搜索条件分页。始终返回 page、pageSize、total 和 tabTotal。",
		QueryParameters: []map[string]any{
			{"name": "q", "in": "query", "description": search + "，按字面匹配，忽略大小写及首尾空白", "schema": map[string]any{"type": "string"}},
			{"name": "page", "in": "query", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": 100000, "default": 1}},
			{"name": "pageSize", "in": "query", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": httpx.MaxPageSize, "default": 100}},
		},
	}
}

func Read(w http.ResponseWriter, r *http.Request) (*Window, bool) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, "列表查询参数无效", map[string]any{"field": "query"})
		return nil, false
	}
	for field, values := range q {
		if len(values) != 1 || (field != "page" && field != "pageSize" && field != "q") {
			httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, "列表查询参数无效", map[string]any{"field": field})
			return nil, false
		}
	}
	pg, ok := httpx.ReadPageParams(w, r, 100, httpx.MaxPageSize)
	if !ok {
		return nil, false
	}
	if !utf8.ValidString(pg.Query) || strings.ContainsRune(pg.Query, 0) {
		httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, "搜索内容无效", map[string]any{"field": "q"})
		return nil, false
	}
	return &Window{Metadata: Metadata{Page: pg.Page, PageSize: pg.PageSize}, query: pg.Query, offset: int64(pg.Offset())}, true
}

func (p *Window) Complete(n int) bool {
	return int64(n) == min(int64(p.PageSize), max(0, p.Total-p.offset))
}

const (
	templateFields = `SELECT t.id,t.app_id,coalesce(t.source_version_id,''),v.version,v.revision,
 v.name,v.description,v.parameters,v.steps,v.created_by,v.updated_by,v.updated_at`
	templateRows   = ` FROM deploy_templates t JOIN deploy_template_versions v ON v.template_id=t.id WHERE t.app_id=$1`
	TemplateSelect = templateFields + templateRows

	groupFields = `SELECT t.id,t.name,t.revision,v.version,v.description,v.members,v.updated_by,v.updated_at`
	groupRows   = ` FROM deploy_run_groups t JOIN deploy_run_group_versions v ON v.group_id=t.id WHERE t.app_id=$1 AND t.deleted_at IS NULL`
	GroupSelect = groupFields + groupRows
)

func (p *Window) TemplateRows(ctx context.Context, tx *sql.Tx, app string) (*sql.Rows, error) {
	return p.rows(ctx, tx, app, templateFields, templateRows+" AND v.is_current",
		`($2='' OR strpos(lower(v.name),lower($2))>0 OR strpos(lower(v.version),lower($2))>0)`)
}

func (p *Window) GroupRows(ctx context.Context, tx *sql.Tx, app string) (*sql.Rows, error) {
	return p.rows(ctx, tx, app, groupFields, groupRows+" AND v.version=t.current_version",
		`($2='' OR strpos(lower(t.name),lower($2))>0)`)
}

// 使用同一只读快照和同一筛选条件。即使请求的页已空，总数仍然准确。
func (p *Window) rows(ctx context.Context, tx *sql.Tx, app, fields, source, match string) (*sql.Rows, error) {
	err := tx.QueryRowContext(ctx, "SELECT count(*) FILTER (WHERE "+match+"), count(*)"+source, app, p.query).Scan(&p.Total, &p.TabTotal)
	if err != nil {
		return nil, err
	}
	return tx.QueryContext(ctx, fields+source+" AND "+match+` ORDER BY t.seq DESC,t.id COLLATE "C" LIMIT $3 OFFSET $4`, app, p.query, p.PageSize, p.offset)
}
