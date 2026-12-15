package k8s

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

const previewRoot = "/environments/{project}/k8s/manifests/{service}/preview"

func previewCatalogOperation(search string) openapi.OperationOverride {
	return openapi.OperationOverride{
		Description: "仅允许本环境实际成员，另需 delivery.project:read 和 delivery.param:read。每页按已存修订重新核验，仅返回选择元数据。",
		QueryParameters: []map[string]any{
			{"name": "revisionId", "in": "query", "required": true, "description": "当前服务已保存且已采用或已被替代的修订编号", "schema": map[string]any{"type": "string", "minLength": 1}},
			{"name": "q", "in": "query", "description": search, "schema": map[string]any{"type": "string"}},
			{"name": "limit", "in": "query", "description": "每页条数", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": httpx.MaxPageSize, "default": httpx.DefaultPageSize}},
			{"name": "cursor", "in": "query", "description": "相同身份和查询条件下上一页的游标", "schema": map[string]any{"type": "string"}},
		},
	}
}

type previewCursor struct {
	At    time.Time `json:"at"`
	ID    string    `json:"id"`
	Check string    `json:"check"`
}

type previewQuery struct {
	env, service, revision, product, version string
	search, binding                          string
	limit                                    int
	before                                   *time.Time
	afterID                                  string
}

func (q previewQuery) cursor(at time.Time, id string) string {
	c := previewCursor{At: at.UTC(), ID: id}
	c.Check = store.TokenDigest(q.binding + "\x00" + c.At.Format(time.RFC3339Nano) + "\x00" + id)
	return httpx.EncodeCursor(c)
}

func catalogText(value string) bool {
	return value != "" && strings.TrimSpace(value) == value && utf8.ValidString(value) && strings.IndexFunc(value, unicode.IsControl) < 0
}

func previewBadQuery(w http.ResponseWriter, field string) {
	httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, "预览候选查询参数无效", map[string]any{"field": field})
}

func parsePreviewQuery(w http.ResponseWriter, r *http.Request, actor httpx.Actor, route string) (previewQuery, bool) {
	q := previewQuery{env: r.PathValue("project"), service: r.PathValue("service")}
	if !catalogText(q.service) {
		previewBadQuery(w, "service")
		return q, false
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		previewBadQuery(w, "q")
		return q, false
	}
	if route == previewSnapshotsPath {
		q.version = values.Get("versionId")
		if len(values["versionId"]) != 1 || !catalogText(q.version) || q.version == "." || q.version == ".." || strings.Contains(q.version, "/") {
			previewBadQuery(w, "versionId")
			return q, false
		}
		delete(values, "versionId")
	}
	for field, v := range values {
		switch field {
		case "revisionId", "q", "limit", "cursor":
			if len(v) != 1 {
				previewBadQuery(w, field)
				return q, false
			}
		default:
			previewBadQuery(w, "query")
			return q, false
		}
	}
	q.revision = values.Get("revisionId")
	if !catalogText(q.revision) {
		previewBadQuery(w, "revisionId")
		return q, false
	}
	pg, ok := httpx.ReadCursorParams(w, r, httpx.DefaultPageSize, httpx.MaxPageSize)
	if !ok {
		return q, false
	}
	if !utf8.ValidString(pg.Query) || strings.ContainsRune(pg.Query, 0) {
		previewBadQuery(w, "q")
		return q, false
	}
	q.search, q.limit = pg.Query, pg.Limit
	scope := []string{route, actor.SubjectType, actor.ID, q.env, q.service, q.revision, q.search}
	if q.version != "" {
		scope = append(scope, q.version)
	}
	q.binding = store.TokenDigest(strings.Join(scope, "\x00"))
	if raw := values.Get("cursor"); raw != "" {
		var c previewCursor
		if len(raw) > 32768 || httpx.DecodeCursor(raw, &c) != nil || !catalogText(c.ID) || q.cursor(c.At, c.ID) != raw {
			previewBadQuery(w, "cursor")
			return q, false
		}
		q.before, q.afterID = &c.At, c.ID
	}
	return q, true
}

var errPreviewAccess = errors.New("manifest preview membership or read permission missing")

// All three grants and the actual membership must be verified in the same
// read snapshot as the metadata. An administrator alone is not a member.
func (q previewQuery) authorize(ctx context.Context, tx *sql.Tx, actor httpx.Actor) error {
	if q.env == "" || actor.ID == "" || actor.SubjectType == store.SubjectTypeServiceAccount || store.SubjectTypeFromContext(ctx) == store.SubjectTypeServiceAccount {
		return errPreviewAccess
	}
	_, member, err := iam.UserEnvLevel(ctx, tx, q.env, actor.ID)
	if err != nil {
		return err
	}
	if !member {
		return errPreviewAccess
	}
	for _, p := range []string{perm.PermConfigFileRead, perm.PermDeliveryProjectRead, perm.PermDeliveryParamRead} {
		d, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectID: actor.ID, EnvID: q.env, ScopeType: perm.ScopeEnvironment, Permission: p})
		if err != nil {
			return err
		}
		if !d.Allowed {
			return errPreviewAccess
		}
	}
	return nil
}

// Refine containerCatalog with the version library's format and owner rules.
// The source itself need not have this service or appear on the requested page.
const previewVersionScope = `((v.scope='platform' AND v.format_version=2 AND v.env_id='')
 OR (v.scope='env_local' AND v.format_version=1 AND v.env_id=$1 AND v.env_id<>''))
 AND v.status='ready' AND v.product<>'' AND v.product=btrim(v.product) AND v.product !~ '[[:cntrl:]]'`

func (q *previewQuery) revisionProduct(ctx context.Context, tx *sql.Tx) error {
	var source string
	err := tx.QueryRowContext(ctx, `SELECT source_version_id FROM delivery_k8s_manifest_revisions
 WHERE env_id=$1 AND service_name=$2 AND id=$3 AND status IN ($4,$5)
 AND EXISTS(SELECT FROM env_environments WHERE id=$1)`, q.env, q.service, q.revision, RevisionStatusActive, RevisionStatusSuperseded).Scan(&source)
	if err != nil || source == "" {
		return err
	}
	if !catalogText(source) {
		return sql.ErrNoRows
	}
	return tx.QueryRowContext(ctx, `SELECT v.product FROM delivery_product_versions v WHERE v.id=$2 AND `+previewVersionScope, q.env, source).Scan(&q.product)
}

type previewPage func(context.Context, *sql.Tx, previewQuery) (any, error)

func (a API) previewCatalogHandler(route string, page previewPage) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		actor, ok := a.ProjectAuth(w, r, "viewer")
		if !ok {
			return
		}
		q, ok := parsePreviewQuery(w, r, actor, route)
		if !ok {
			return
		}
		result, err := a.readPreviewCatalog(r.Context(), actor, q, page)
		switch {
		case errors.Is(err, errPreviewAccess):
			httpx.Fail(w, 403, "需要本环境成员身份和配置文件、交付工程、工程参数读取权限")
		case errors.Is(err, sql.ErrNoRows):
			httpx.Fail(w, 404, "当前环境没有可用的清单修订或来源版本")
		case err != nil:
			httpx.Fail(w, 500, "无法查询清单预览候选，请稍后重试")
		default:
			httpx.WriteJSON(w, http.StatusOK, result)
		}
	}
}

func (a API) readPreviewCatalog(ctx context.Context, actor httpx.Actor, q previewQuery, page previewPage) (any, error) {
	tx, err := a.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err = q.authorize(ctx, tx, actor); err != nil {
		return nil, err
	}
	if err = q.revisionProduct(ctx, tx); err != nil {
		return nil, err
	}
	return page(ctx, tx, q)
}
