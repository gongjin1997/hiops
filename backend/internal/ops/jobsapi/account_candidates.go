package jobsapi

import (
	"fmt"
	"hiops/internal/iam/perm"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"hiops/internal/httpx"
	"hiops/internal/store"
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
	Scope    string `json:"s"`
}

func accountCandidateScope(envID string, actor httpx.Actor, q, username string) string {
	return store.TokenDigest(strings.Join([]string{
		accountCandidateKind, envID, actor.SubjectType, actor.ID, q, username,
	}, "\x00"))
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

func readAccountCandidatePagination(w http.ResponseWriter, r *http.Request, envID string, actor httpx.Actor) (q string, limit int, cur accountCandidateCursor, hasCur bool, ok bool) {
	bad := func(field, msg string) {
		httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, msg, map[string]any{"field": field})
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		bad("q", "账号候选查询参数无效")
		return "", 0, accountCandidateCursor{}, false, false
	}
	for _, key := range []string{"q", "limit", "pageSize", "cursor", "before"} {
		v := values.Get(key)
		if len(values[key]) > 1 || !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
			bad(key, "账号候选查询参数无效")
			return "", 0, accountCandidateCursor{}, false, false
		}
	}
	pg, valid := httpx.ReadCursorParams(w, r, httpx.DefaultPageSize, httpx.MaxPageSize)
	if !valid {
		return "", 0, accountCandidateCursor{}, false, false
	}
	rawCursor := values.Get("cursor")
	rawBefore := values.Get("before")
	if rawCursor != "" && rawBefore != "" {
		bad("cursor", "翻页游标无效")
		return "", 0, accountCandidateCursor{}, false, false
	}
	if rawCursor == "" {
		rawCursor = rawBefore
	}
	if rawCursor != "" {
		if len(rawCursor) > 32768 ||
			httpx.DecodeCursor(rawCursor, &cur) != nil ||
			cur.Kind != accountCandidateKind ||
			strings.TrimSpace(cur.Username) == "" ||
			!utf8.ValidString(cur.Username) ||
			strings.ContainsRune(cur.Username, 0) ||
			cur.Scope != accountCandidateScope(envID, actor, pg.Query, cur.Username) ||
			httpx.EncodeCursor(cur) != rawCursor {
			bad("cursor", "翻页游标无效")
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
	actor, ok := s.ProjectAuth(w, r, perm.LevelRead)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	envID := r.PathValue("environment")
	q, limit, cur, hasCur, ok := readAccountCandidatePagination(w, r, envID, actor)
	if !ok {
		return
	}

	where := "WHERE environment_id=$1 AND deleted_at IS NULL"
	args := []any{envID}
	if q != "" {
		args = append(args, escapeAccountLikePattern(q))
		n := len(args)
		where += fmt.Sprintf(` AND (name ILIKE $%d ESCAPE '\' OR username ILIKE $%d ESCAPE '\' OR description ILIKE $%d ESCAPE '\')`, n, n, n)
	}
	if hasCur {
		args = append(args, cur.Username)
		where += fmt.Sprintf(` AND username COLLATE "C" > $%d COLLATE "C"`, len(args))
	}
	args = append(args, limit+1)

	query := `SELECT DISTINCT ON (username COLLATE "C") username, name, description FROM ops_execution_accounts ` +
		where +
		fmt.Sprintf(` ORDER BY username COLLATE "C" ASC, name COLLATE "C" ASC, id COLLATE "C" ASC LIMIT $%d`, len(args))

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
		lastUsername := items[limit-1].ID
		nextCursor = httpx.EncodeCursor(accountCandidateCursor{
			Kind:     accountCandidateKind,
			Username: lastUsername,
			Scope:    accountCandidateScope(envID, actor, q, lastUsername),
		})
	}

	httpx.WriteJSON(w, http.StatusOK, AccountCandidateListResponse{
		Items:      items,
		NextCursor: nextCursor,
	})
}
