package flow

import (
	"net/http"
	"strings"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/openapi"
)

const historyPageSize = 20
const maxHistoryPageSize = 100

func historyParams() []map[string]any {
	return []map[string]any{
		{"name": "limit", "in": "query", "description": "每页条数", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": maxHistoryPageSize, "default": historyPageSize}},
		openapi.StringParameter("query", "before", "上一页返回的下一页游标", false),
	}
}

type historyCursor struct {
	Environment string    `json:"e"`
	Template    string    `json:"t,omitempty"`
	Schedule    string    `json:"s,omitempty"`
	CreatedAt   time.Time `json:"at"`
	ID          string    `json:"id"`
}

type historyWindow struct {
	limit  int
	before historyCursor
}

func readHistoryWindow(w http.ResponseWriter, r *http.Request) (historyWindow, bool) {
	p, ok := httpx.ReadCursorParams(w, r, "before", historyPageSize, maxHistoryPageSize)
	if !ok {
		return historyWindow{}, false
	}
	scope := historyCursor{Environment: r.PathValue("environment"), Template: r.PathValue("template"), Schedule: r.PathValue("schedule")}
	if p.Cursor == "" {
		return historyWindow{limit: p.Limit, before: scope}, true
	}
	var cursor historyCursor
	if len(p.Cursor) > 1024 || httpx.DecodeCursor(p.Cursor, &cursor) != nil ||
		httpx.EncodeCursor(cursor) != p.Cursor || cursor.Environment != scope.Environment || cursor.Template != scope.Template || cursor.Schedule != scope.Schedule ||
		cursor.CreatedAt.IsZero() || len(cursor.ID) > 128 || strings.TrimSpace(cursor.ID) == "" || strings.IndexByte(cursor.ID, 0) >= 0 {
		httpx.Fail(w, http.StatusBadRequest, "历史记录游标无效")
		return historyWindow{}, false
	}
	return historyWindow{limit: p.Limit, before: cursor}, true
}

func (p historyWindow) next(created time.Time, id string) string {
	c := p.before
	c.CreatedAt = created
	c.ID = id
	return httpx.EncodeCursor(c)
}
