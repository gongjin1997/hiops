// Package listpage pages the deployment lists and lists which templates use a script.
package listpage

import (
	"net/http"

	"hiops/internal/httpx"
	"hiops/internal/openapi"
)

// Metadata is the paging part of a list response.
type Metadata struct {
	Page     int   `json:"page" label:"页码" required:"true" minimum:"1"`
	PageSize int   `json:"pageSize" label:"单页条数" required:"true" minimum:"1" maximum:"200"`
	Total    int64 `json:"total" label:"搜索匹配的总数" required:"true" minimum:"0"`
	TabTotal int64 `json:"tabTotal" label:"未搜索的总数" required:"true" minimum:"0"`
}

// Page is one requested page. The caller fills in both totals.
type Page struct {
	Metadata
	Query string
	// Order 是放在默认顺序前面的排序，没选时是空的
	Order string
}

// Offset is the number of rows before this page.
func (p Page) Offset() int { return (p.Page - 1) * p.PageSize }

// Operation documents the query parameters.
func Operation(search string) openapi.OperationOverride {
	return openapi.OperationOverride{
		QueryParameters: []map[string]any{
			{"name": "q", "in": "query", "description": search + "，按字面匹配，忽略大小写及首尾空白", "schema": map[string]any{"type": "string"}},
			openapi.StringParameter("query", "sort", "排序字段 name 或 updatedAt，前面加 - 从大到小，不传按新建时间从新到旧", false),
			{"name": "page", "in": "query", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": 100000, "default": 1}},
			{"name": "pageSize", "in": "query", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": httpx.MaxPageSize, "default": 100}},
		},
	}
}

// Read parses the query string, or answers the request with an error.
// Columns are the sort fields and the columns they stand for.
func Read(w http.ResponseWriter, r *http.Request, columns map[string]string) (Page, bool) {
	pg, ok := httpx.ReadPageParams(w, r, 100, "q", "sort")
	if !ok {
		return Page{}, false
	}
	order, ok := httpx.ReadSort(w, pg.Values, columns)
	if !ok {
		return Page{}, false
	}
	return Page{Metadata: Metadata{Page: pg.Page, PageSize: pg.PageSize}, Query: pg.Query, Order: order}, true
}
