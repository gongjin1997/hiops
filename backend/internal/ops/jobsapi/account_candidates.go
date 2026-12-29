package jobsapi

import (
	"cmp"
	"hiops/internal/iam/perm"
	"net/http"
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

func (s *Service) handleListAccountCandidates(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, perm.LevelRead)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	envID := r.PathValue("environment")
	pg, ok := httpx.ReadCandidateParams(w, r, httpx.DefaultPageSize)
	if !ok {
		return
	}
	var cur accountCandidateCursor
	if raw := pg.Cursor; raw != "" && (httpx.DecodeCursor(raw, &cur) != nil || cur.Kind != accountCandidateKind ||
		strings.TrimSpace(cur.Username) == "" || !utf8.ValidString(cur.Username) || strings.ContainsRune(cur.Username, 0) ||
		cur.Scope != accountCandidateScope(envID, actor, pg.Query, cur.Username) || httpx.EncodeCursor(cur) != raw) {
		httpx.FailCode(w, 400, httpx.ErrCodeBadRequest, "翻页游标无效", map[string]any{"field": "cursor"})
		return
	}
	q, limit := pg.Query, pg.Limit
	rows, err := s.ControlDB.QueryContext(r.Context(), `SELECT DISTINCT ON (username COLLATE "C") username,name,description
 FROM ops_execution_accounts WHERE environment_id=$1 AND deleted_at IS NULL
 AND ($2='' OR strpos(lower(name),lower($2))>0 OR strpos(lower(username),lower($2))>0 OR strpos(lower(description),lower($2))>0)
 AND ($3='' OR username COLLATE "C">$3 COLLATE "C")
 ORDER BY username COLLATE "C",name COLLATE "C",id COLLATE "C" LIMIT $4`, envID, q, cur.Username, limit+1)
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
			Name:        cmp.Or(strings.TrimSpace(name), username),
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
