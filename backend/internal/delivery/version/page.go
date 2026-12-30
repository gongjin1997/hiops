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

type versionCursor struct {
	At    *time.Time `json:"at"`
	ID    string     `json:"id"`
	Scope string     `json:"scope"`
}

type versionQuery struct {
	env, actor, product, versionID, text, scope string
	limit                                       int
	after                                       versionCursor
}

func (q versionQuery) cursor(id string, at time.Time) string {
	at = at.UTC()
	scope := store.TokenDigest(strings.Join([]string{q.scope, at.Format(time.RFC3339Nano), id}, "\x00"))
	return httpx.EncodeCursor(versionCursor{At: &at, ID: id, Scope: scope})
}

func (s *Service) writeVersionPage(w http.ResponseWriter, r *http.Request, actor httpx.Actor) {
	pg, ok := httpx.ReadCandidateParams(w, r, versionPageSize, "product", "versionId")
	if !ok {
		return
	}
	q := versionQuery{env: r.PathValue("environment"), actor: actor.ID, product: strings.TrimSpace(pg.Values.Get("product")),
		versionID: strings.TrimSpace(pg.Values.Get("versionId")), text: pg.Query, limit: pg.Limit}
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
func (s *Service) versionPage(ctx context.Context, q versionQuery) (ProductVersionList, error) {
	var db store.Queryer = s.DB
	var inventoryEnv string
	var runs bool
	if q.env != "" && q.actor != "" {
		tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if err != nil {
			return ProductVersionList{}, err
		}
		defer tx.Rollback()
		db = tx
		allowed := func(permission string) (bool, error) {
			d, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectID: q.actor, EnvID: q.env, ScopeType: perm.ScopeEnvironment, Permission: permission})
			return d.Allowed, err
		}
		inventory, err := allowed(perm.PermDeliveryProjectRead)
		if err != nil {
			return ProductVersionList{}, err
		}
		if inventory {
			inventoryEnv = q.env
			runs, err = allowed(perm.PermOpsRecordRead)
			if err != nil {
				return ProductVersionList{}, err
			}
		}
	}
	const selectPage = `SELECT ` + versionFields + ` FROM delivery_product_versions WHERE ` + readyVersion + versionWindow
	items, err := queryVersions(ctx, db, selectPage, q.args(), inventoryEnv, runs)
	if err != nil {
		return ProductVersionList{}, err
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
