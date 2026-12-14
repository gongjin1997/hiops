package jobsapi

import (
	"fmt"
	"net/http"
	"strings"

	"hiops/internal/httpx"
)

const accountCandidateKind = "ops-accounts"

// AccountCandidateItem represents one selectable execution account option in
// unified G03 dropdown candidate lists.
//
// ID carries the OS execution username accepted directly by existing ops and
// deploy write endpoints (POST /ops/commands executeUser, POST /ops/file-dispatch
// executeUser, and deploy script/sendFile steps). When multiple account records
// in the same environment share a username, results are deduplicated
// deterministically by username so option values stay unique and cursor
// pagination stays stable.
type AccountCandidateItem struct {
	ID             string `json:"id" label:"执行用户名" required:"true"`
	Name           string `json:"name" label:"展示名称" required:"true"`
	Description    string `json:"description" label:"说明"`
	Disabled       bool   `json:"disabled" label:"是否禁用" required:"true"`
	DisabledReason string `json:"disabledReason" label:"禁用原因"`
}

// AccountCandidateListResponse is the unified G03 cursor-paginated execution
// account candidate list envelope.
type AccountCandidateListResponse struct {
	Items      []AccountCandidateItem `json:"items" label:"候选项列表" required:"true"`
	NextCursor string                 `json:"nextCursor" label:"下一页游标"`
}

type accountCandidateCursor struct {
	Kind     string `json:"k"`
	Username string `json:"u"`
}

func accountCandidateQueryParams() []map[string]any {
	return []map[string]any{
		{
			"name":        "q",
			"in":          "query",
			"required":    false,
			"description": "按账号名称、执行用户名或说明关键字筛选（不区分大小写）",
			"schema":      map[string]any{"type": "string"},
		},
		{
			"name":        "limit",
			"in":          "query",
			"required":    false,
			"description": "单页条数（默认 20，最大 200）",
			"schema":      map[string]any{"type": "integer", "minimum": 1, "maximum": 200, "default": httpx.DefaultPageSize},
		},
		{
			"name":        "cursor",
			"in":          "query",
			"required":    false,
			"description": "上一页返回的稳定翻页游标",
			"schema":      map[string]any{"type": "string"},
		},
	}
}

func escapeAccountLikePattern(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(s) + "%"
}

func readAccountCandidatePagination(w http.ResponseWriter, r *http.Request) (q string, limit int, cur accountCandidateCursor, hasCur bool, ok bool) {
	pg, valid := httpx.ReadCursorParams(w, r, httpx.DefaultPageSize, httpx.MaxPageSize)
	if !valid {
		return "", 0, accountCandidateCursor{}, false, false
	}
	rawCursor := strings.TrimSpace(r.URL.Query().Get("cursor"))
	if rawCursor == "" {
		rawCursor = pg.Before
	}
	if rawCursor != "" {
		if err := httpx.DecodeCursor(rawCursor, &cur); err != nil || cur.Kind != accountCandidateKind || strings.TrimSpace(cur.Username) == "" {
			httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, "翻页游标无效", map[string]any{"field": "cursor"})
			return "", 0, accountCandidateCursor{}, false, false
		}
		hasCur = true
	}
	return pg.Query, pg.Limit, cur, hasCur, true
}

func accountCandidateDisplayName(name, username string) string {
	if trimmed := strings.TrimSpace(name); trimmed != "" {
		return trimmed
	}
	return username
}

func (s *Service) handleListAccountCandidates(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	q, limit, cur, hasCur, ok := readAccountCandidatePagination(w, r)
	if !ok {
		return
	}

	envID := r.PathValue("project")
	where := "WHERE env_id=$1"
	args := []any{envID}
	if q != "" {
		args = append(args, escapeAccountLikePattern(q))
		n := len(args)
		where += fmt.Sprintf(` AND (name ILIKE $%d ESCAPE '\' OR username ILIKE $%d ESCAPE '\' OR description ILIKE $%d ESCAPE '\')`, n, n, n)
	}
	if hasCur {
		args = append(args, cur.Username)
		where += fmt.Sprintf(" AND username > $%d", len(args))
	}
	args = append(args, limit+1)

	query := "SELECT DISTINCT ON (username) username, name, description FROM ops_execution_accounts " +
		where +
		fmt.Sprintf(" ORDER BY username ASC, name ASC, id ASC LIMIT $%d", len(args))

	rows, err := s.ControlDB.QueryContext(r.Context(), query, args...)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()

	items := make([]AccountCandidateItem, 0, limit+1)
	for rows.Next() {
		var username, name, desc string
		if err := rows.Scan(&username, &name, &desc); err != nil {
			httpx.InternalError(w, err)
			return
		}
		items = append(items, AccountCandidateItem{
			ID:          username,
			Name:        accountCandidateDisplayName(name, username),
			Description: strings.TrimSpace(desc),
			Disabled:    false,
		})
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}

	nextCursor := ""
	if len(items) > limit {
		items = items[:limit]
		nextCursor = httpx.EncodeCursor(accountCandidateCursor{
			Kind:     accountCandidateKind,
			Username: items[limit-1].ID,
		})
	}

	httpx.WriteJSON(w, http.StatusOK, AccountCandidateListResponse{
		Items:      items,
		NextCursor: nextCursor,
	})
}
