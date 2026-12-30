package version

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

const candidatePath = "/environments/{environment}/product-versions/candidates"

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

type versionCursor struct {
	At    *time.Time `json:"at"`
	ID    string     `json:"id"`
	Scope string     `json:"scope"`
}

type versionQuery struct {
	env, actor, product, versionID, text, scope string
	limit                                       int
	candidates                                  bool
	after                                       versionCursor
}

func (q versionQuery) cursor(id string, at time.Time) string {
	at = at.UTC()
	scope := store.TokenDigest(strings.Join([]string{q.scope, at.Format(time.RFC3339Nano), id}, "\x00"))
	return httpx.EncodeCursor(versionCursor{At: &at, ID: id, Scope: scope})
}

func (s *Service) handleVersionCandidates(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := s.ProjectAuth(w, r, perm.LevelRead)
	if !ok {
		return
	}
	if r.PathValue("environment") == "" || actor.ID == "" {
		httpx.Fail(w, 404, "环境不存在或尚未授权")
		return
	}
	s.writeVersionPage(w, r, actor, true)
}

func (s *Service) writeVersionPage(w http.ResponseWriter, r *http.Request, actor httpx.Actor, candidates bool) {
	size := httpx.DefaultPageSize
	var filters []string
	if !candidates {
		size, filters = versionPageSize, []string{"product", "versionId"}
	}
	pg, ok := httpx.ReadCandidateParams(w, r, size, filters...)
	if !ok {
		return
	}
	q := versionQuery{env: r.PathValue("environment"), actor: actor.ID, product: strings.TrimSpace(pg.Values.Get("product")),
		versionID: strings.TrimSpace(pg.Values.Get("versionId")), text: pg.Query, candidates: candidates, limit: pg.Limit}
	// Bind the seek position to this view. It never grants access to inventory.
	q.scope = strings.Join([]string{r.URL.Path, actor.SubjectType, q.actor, q.env, q.product, q.versionID, q.text}, "\x00")
	if raw := pg.Cursor; raw != "" {
		if httpx.DecodeCursor(raw, &q.after) != nil || q.after.At == nil || !validVersionID(q.after.ID) || q.cursor(q.after.ID, *q.after.At) != raw {
			httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, "产品版本翻页游标无效", map[string]any{"field": "cursor"})
			return
		}
	}
	page, err := s.versionPage(r.Context(), q)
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

// Each page evaluates permissions and reads version state in one snapshot.
// A platform request only needs metadata and never touches environment tables.
func (s *Service) versionPage(ctx context.Context, q versionQuery) (any, error) {
	var db store.Queryer = s.DB
	var inventoryEnv string
	var runs bool
	if q.env != "" && q.actor != "" {
		tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		db = tx
		allowed := func(permission string) (bool, error) {
			d, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectID: q.actor, EnvID: q.env, ScopeType: perm.ScopeEnvironment, Permission: permission})
			return d.Allowed, err
		}
		inventory, err := allowed(perm.PermDeliveryProjectRead)
		if err != nil {
			return nil, err
		}
		if q.candidates {
			if !inventory {
				return nil, sql.ErrNoRows
			}
			return versionCandidates(ctx, db, q)
		}
		if inventory {
			inventoryEnv = q.env
			runs, err = allowed(perm.PermOpsRecordRead)
			if err != nil {
				return nil, err
			}
		}
	}
	const selectPage = `SELECT ` + versionFields + ` FROM delivery_product_versions WHERE ` + readyVersion + versionWindow
	items, err := queryVersions(ctx, db, selectPage, q.args(), inventoryEnv, runs)
	if err != nil {
		return nil, err
	}
	page := ProductVersionList{Items: items, Total: len(items)}
	if len(items) > q.limit {
		last := items[q.limit-1]
		page.Items, page.Total, page.NextCursor = items[:q.limit], q.limit, q.cursor(last.ID, last.CreatedAt)
	}
	return page, nil
}

// Perform visibility, search and seek before counting services or checking deployments.
// The row anchoring the previous page may have disappeared.
const versionWindow = ` AND ($1='' OR product=$1)
 AND ($6='' OR id=$6)
 AND ($2='' OR strpos(lower(product),lower($2))>0 OR strpos(lower(version),lower($2))>0 OR strpos(lower(name),lower($2))>0)
 AND ($3::timestamptz IS NULL OR (created_at,id COLLATE "C")<($3,$4::text COLLATE "C"))
 ORDER BY created_at DESC,id COLLATE "C" DESC LIMIT $5`

func (q versionQuery) args() []any {
	return []any{q.product, q.text, q.after.At, q.after.ID, q.limit + 1, q.versionID}
}

func versionCandidates(ctx context.Context, db store.Queryer, q versionQuery) (ProductVersionCandidates, error) {
	const query = `SELECT id,product,version,name,created_at FROM delivery_product_versions WHERE ` + readyVersion + ` AND id<>'' AND disabled_at IS NULL` + versionWindow
	var at time.Time
	items, next, err := store.CursorPage(ctx, db, q.limit, func(row *sql.Rows, it *ProductVersionCandidate) error {
		return row.Scan(&it.ID, &it.Product, &it.Version, &it.Name, &at)
	}, func(last *ProductVersionCandidate) string { return q.cursor(last.ID, at) }, query, q.args()...)
	return ProductVersionCandidates{Items: items, NextCursor: next}, err
}
