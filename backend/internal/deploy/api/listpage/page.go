// Package listpage pages the deployment lists and lists which templates use a script.
package listpage

import (
	"net/http"
	"strings"
	"unicode/utf8"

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
}

// Offset is the number of rows before this page.
func (p Page) Offset() int { return (p.Page - 1) * p.PageSize }

// Operation documents the query parameters.
func Operation(search string) openapi.OperationOverride {
	return openapi.OperationOverride{
		QueryParameters: []map[string]any{
			{"name": "q", "in": "query", "description": search + "，按字面匹配，忽略大小写及首尾空白", "schema": map[string]any{"type": "string"}},
			{"name": "page", "in": "query", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": 100000, "default": 1}},
			{"name": "pageSize", "in": "query", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": httpx.MaxPageSize, "default": 100}},
		},
	}
}

// Read parses the query string, or answers the request with an error.
func Read(w http.ResponseWriter, r *http.Request) (Page, bool) {
	pg, ok := httpx.ReadPageParams(w, r, 100, httpx.MaxPageSize)
	if !ok {
		return Page{}, false
	}
	if !utf8.ValidString(pg.Query) || strings.ContainsRune(pg.Query, 0) {
		httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, "搜索内容无效", map[string]any{"field": "q"})
		return Page{}, false
	}
	return Page{Metadata: Metadata{Page: pg.Page, PageSize: pg.PageSize}, Query: pg.Query}, true
}
