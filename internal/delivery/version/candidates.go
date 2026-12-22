package version

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

const candidatePath = "/environments/{project}/product-versions/candidates"

type ProductVersionCandidate struct {
	ID      string `json:"id" required:"true" label:"产品版本编号"`
	Product string `json:"product" required:"true" label:"产品编码"`
	Version string `json:"version" required:"true" label:"版本号"`
	Name    string `json:"name" required:"true" label:"版本名称"`
}

type ProductVersionCandidates struct {
	Items      []ProductVersionCandidate `json:"items" required:"true" label:"有权选择的就绪版本"`
	NextCursor string                    `json:"nextCursor,omitempty" label:"下一页游标"`
}

type candidateCursor struct {
	At    time.Time `json:"at"`
	ID    string    `json:"id"`
	Scope string    `json:"scope"`
}

// Cursor integrity is independent of access. Authorization and version
// visibility are evaluated again on every page, even after a valid cursor.
func (c candidateCursor) binding(actor httpx.Actor, env, q string) string {
	return store.TokenDigest(strings.Join([]string{candidatePath, actor.SubjectType, actor.ID, env, q, c.At.UTC().Format(time.RFC3339Nano), c.ID}, "\x00"))
}

func (s *Service) handleVersionCandidates(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := s.ProjectAuth(w, r, "viewer")
	if !ok {
		return
	}
	env := r.PathValue("project")
	if env == "" || actor.ID == "" {
		httpx.Fail(w, 404, "环境不存在或尚未授权")
		return
	}
	bad := func(field string) {
		httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, "产品版本查询参数无效", map[string]any{"field": field})
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		bad("q")
		return
	}
	for _, k := range []string{"q", "cursor", "limit"} {
		if len(values[k]) > 1 {
			bad(k)
			return
		}
	}
	params, ok := httpx.ReadCursorParams(w, r, httpx.DefaultPageSize, httpx.MaxPageSize)
	if !ok {
		return
	}
	if !utf8.ValidString(params.Query) || strings.ContainsRune(params.Query, 0) {
		bad("q")
		return
	}
	var cursor candidateCursor
	if raw := values.Get("cursor"); raw != "" {
		if len(raw) > 32768 || httpx.DecodeCursor(raw, &cursor) != nil || !validVersionID(cursor.ID) ||
			cursor.Scope != cursor.binding(actor, env, params.Query) || httpx.EncodeCursor(cursor) != raw {
			bad("cursor")
			return
		}
	}
	page, err := s.versionCandidates(r.Context(), actor, env, params.Query, params.Limit, cursor)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 404, "环境不存在或尚未授权")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, page)
}

// Limit the authorized projection in SQL. The two-part seek also works if
// the previous page's final row disappears between requests.
const candidatesSQL = `SELECT id,product,version,name,created_at
 FROM delivery_product_versions
 WHERE ` + environmentVersionFilter + ` AND id<>'' AND disabled_at IS NULL
 AND ($2='' OR strpos(lower(product),lower($2))>0 OR strpos(lower(version),lower($2))>0 OR strpos(lower(name),lower($2))>0)
 AND ($3::timestamptz IS NULL OR (created_at,id COLLATE "C")<($3,$4::text COLLATE "C"))
 ORDER BY created_at DESC,id COLLATE "C" DESC LIMIT $5`

func (s *Service) versionCandidates(ctx context.Context, actor httpx.Actor, env, q string, limit int, after candidateCursor) (ProductVersionCandidates, error) {
	page := ProductVersionCandidates{Items: make([]ProductVersionCandidate, 0, limit)}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return page, err
	}
	defer tx.Rollback()
	d, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectID: actor.ID, EnvID: env, ScopeType: perm.ScopeEnvironment, Permission: perm.PermDeliveryProjectRead})
	if err != nil {
		return page, err
	}
	if !d.Allowed {
		return page, sql.ErrNoRows
	}
	var before *time.Time
	if after.ID != "" {
		before = &after.At
	}
	rows, err := tx.QueryContext(ctx, candidatesSQL, env, q, before, after.ID, limit+1)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	var last candidateCursor
	for rows.Next() {
		if len(page.Items) == limit {
			last.Scope = last.binding(actor, env, q)
			page.NextCursor = httpx.EncodeCursor(last)
			break
		}
		var item ProductVersionCandidate
		if err = rows.Scan(&item.ID, &item.Product, &item.Version, &item.Name, &last.At); err != nil {
			return page, err
		}
		last.ID, last.At = item.ID, last.At.UTC()
		page.Items = append(page.Items, item)
	}
	if err = rows.Close(); err != nil {
		return page, err
	}
	return page, rows.Err()
}
