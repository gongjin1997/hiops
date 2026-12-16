// Package scriptread serves the last known registry acknowledgements. It
// has no node client and never requests an update or calls a precheck.
package scriptread

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"hiops/internal/agentproto"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

const nodeStatusPath = "/environments/{project}/ops/scripts/{scriptId}/node-status"

type ScriptNodeConfirmation struct {
	NodeID         string `json:"nodeId" label:"节点编号" required:"true"`
	NodeName       string `json:"nodeName" label:"节点名称" required:"true"`
	State          string `json:"state" label:"最后确认状态" required:"true" enum:"included,missing,stale,unknown"`
	SyncedAt       string `json:"syncedAt,omitempty" label:"最后确认时间"`
	SyncedRevision int64  `json:"syncedRevision,omitempty" label:"节点确认的登记包修订"`
}
type ScriptNodeStatusPage struct {
	ScriptID   string                   `json:"scriptId" label:"脚本编号" required:"true"`
	SHA256     string                   `json:"sha256" label:"当前登记摘要" required:"true"`
	Revision   int64                    `json:"revision" label:"脚本登记修订" required:"true"`
	Items      []ScriptNodeConfirmation `json:"items" label:"本环境有效节点" required:"true"`
	NextCursor string                   `json:"nextCursor,omitempty" label:"下一页游标"`
}

func init() {
	openapi.RegisterFragment(openapi.Fragment{Name: "script_node_status", Operations: map[string]openapi.OperationOverride{
		"GET " + nodeStatusPath: {Description: "需同时具备运维记录与节点读权。只表示节点最后一次确认是否包含当前摘要，不代表在线、可执行或已主动同步。",
			QueryParameters: []map[string]any{
				{"name": "q", "in": "query", "description": "按节点编号或名称字面检索", "schema": map[string]any{"type": "string"}},
				{"name": "limit", "in": "query", "description": "每页条数", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": httpx.MaxPageSize, "default": httpx.DefaultPageSize}},
				{"name": "cursor", "in": "query", "description": "同一主体、环境、应用、脚本和检索条件的续页游标", "schema": map[string]any{"type": "string"}},
			}},
	}})
}

type nodeCursor struct {
	ID           string `json:"id"`
	Registration string `json:"r"`
	Check        string `json:"c"`
}

type nodeQuery struct {
	env, app, script, search, binding string
	limit                             int
	after                             nodeCursor
}

func (q nodeQuery) cursor(id, stamp string) string {
	return httpx.EncodeCursor(nodeCursor{ID: id, Registration: stamp, Check: store.TokenDigest(q.binding + "\x00" + id + "\x00" + stamp)})
}

func readQuery(w http.ResponseWriter, r *http.Request, actor httpx.Actor, app string) (nodeQuery, bool) {
	q := nodeQuery{env: r.PathValue("project"), app: app, script: r.PathValue("scriptId")}
	bad := func(field string) (nodeQuery, bool) {
		httpx.FailCode(w, 400, httpx.ErrCodeBadRequest, "脚本节点查询参数无效", map[string]any{"field": field})
		return q, false
	}
	if q.script == "" || q.script == "." || q.script == ".." || !utf8.ValidString(q.script) || strings.TrimSpace(q.script) != q.script ||
		strings.ContainsAny(q.script, "/\\") || strings.IndexFunc(q.script, unicode.IsControl) >= 0 || utf8.RuneCountInString(q.script) > 128 {
		return bad("scriptId")
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return bad("q")
	}
	for k, v := range values {
		if k != "q" && k != "limit" && k != "cursor" {
			return bad("query")
		}
		if len(v) != 1 {
			return bad(k)
		}
	}
	pg, ok := httpx.ReadCursorParams(w, r, httpx.DefaultPageSize, httpx.MaxPageSize)
	if !ok {
		return q, false
	}
	if !utf8.ValidString(pg.Query) || strings.ContainsRune(pg.Query, 0) {
		return bad("q")
	}
	q.search, q.limit = pg.Query, pg.Limit
	q.binding = store.TokenDigest(strings.Join([]string{nodeStatusPath, actor.SubjectType, actor.ID, q.env, app, q.script, q.search}, "\x00"))
	if raw := values.Get("cursor"); raw != "" {
		c := &q.after
		if len(raw) > 32768 || httpx.DecodeCursor(raw, c) != nil || strings.TrimSpace(c.ID) == "" || strings.ContainsRune(c.ID, 0) ||
			len(c.Registration) != 64 || q.cursor(c.ID, c.Registration) != raw {
			return bad("cursor")
		}
	}
	return q, true
}

func (q nodeQuery) authorize(w http.ResponseWriter, ctx context.Context, tx *sql.Tx, a httpx.Actor) bool {
	_, member, err := iam.UserEnvLevel(ctx, tx, q.env, a.ID)
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	if !member || a.SubjectType == store.SubjectTypeServiceAccount || store.SubjectTypeFromContext(ctx) == store.SubjectTypeServiceAccount {
		httpx.Fail(w, 404, "环境不存在或尚未授权")
		return false
	}
	for _, p := range []string{perm.PermOpsRecordRead, perm.PermNodeAgentRead} {
		d, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectID: a.ID, EnvID: q.env, ScopeType: perm.ScopeEnvironment, Permission: p})
		if err != nil {
			httpx.InternalError(w, err)
			return false
		}
		if !d.Allowed {
			httpx.Fail(w, 403, "无权读取节点登记状态")
			return false
		}
	}
	// A missing environment table must not resolve to a control-plane copy.
	var bound bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM env_storages e JOIN pg_namespace n ON n.nspname=e.namespace
      WHERE e.environment_id=$1 AND e.namespace=current_schema() AND
      (SELECT count(*) FROM pg_class WHERE relnamespace=n.oid AND oid IN
       (to_regclass('ops_scripts'),to_regclass('ops_script_registry_meta'),to_regclass('ops_node_script_sync')))=3)`, q.env).Scan(&bound)
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	if !bound {
		httpx.Fail(w, 404, "当前环境登记不可用")
		return false
	}
	return true
}

type registration struct {
	digest           string
	revision, latest int64
	approved         sql.NullTime
}

var errChanged = errors.New("script registration changed")

func (q nodeQuery) registered(ctx context.Context, tx *sql.Tx) (registration, string, error) {
	var s registration
	var valid bool
	var kind string
	// Check the content in the scoped database. Only the selected digest
	// leaves PostgreSQL, never script contents or an acknowledgement array.
	err := tx.QueryRowContext(ctx, `SELECT lower(coalesce(s.sha256,'')),s.registry_revision,coalesce(m.revision,1),CASE WHEN isfinite(s.approved_at) THEN s.approved_at END,coalesce(s.type,'shell'),
        coalesce(s.script_status='approved' AND s.content ~ '[^[:space:]]' AND lower(s.sha256)=encode(sha256(convert_to(s.content,'UTF8')),'hex')
        AND (s.approved_at IS NULL OR isfinite(s.approved_at) AND s.approved_at<=now()),false)
        FROM ops_scripts s LEFT JOIN ops_script_registry_meta m ON m.app_id=s.appid WHERE s.appid=$1 AND s.id=$2`,
		q.app, q.script).Scan(&s.digest, &s.revision, &s.latest, &s.approved, &kind, &valid)
	if err != nil {
		return s, "", err
	}
	typ := agentproto.CanonicalScriptType(kind)
	if !valid || s.revision < 1 || s.latest < s.revision || (typ != "shell" && typ != "python") {
		return s, "", errChanged
	}
	stamp := store.TokenDigest(s.digest + "\x00" + strconv.FormatInt(s.revision, 10) + "\x00" + s.approved.Time.UTC().Format(time.RFC3339Nano))
	if q.after.ID != "" && q.after.Registration != stamp {
		return s, "", errChanged
	}
	return s, stamp, nil
}

// Page only eligible Go agents and bind the receipt by project, id AND
// current name. Validate array shape before testing membership of a digest.
const nodeStatusQuery = `WITH page AS MATERIALIZED (
 SELECT n.id,n.name,n.script_signing_key_rotated_at FROM node_agents n WHERE n.project_id=$1
 AND n.disabled_at IS NULL AND n.retired_at IS NULL AND btrim(n.name)<>'' AND n.id COLLATE "C">$2
 AND NOT EXISTS(SELECT FROM cmdb_inventory_assets a WHERE a.project_id=n.project_id AND a.node_id=n.id AND a.retired_at IS NOT NULL)
 AND ($3='' OR strpos(lower(n.id),lower($3))>0 OR strpos(lower(n.name),lower($3))>0)
 ORDER BY n.id COLLATE "C" LIMIT $4
)
SELECT p.id,p.name,
 CASE WHEN isfinite(s.synced_at) AND s.synced_at>timestamptz '0001-01-01 UTC' AND s.synced_at<=now() THEN s.synced_at END,
 coalesce(s.synced_revision,0),coalesce(s.synced_at<p.script_signing_key_rotated_at,false),
 CASE WHEN jsonb_typeof(s.synced_digests)='array' THEN
   CASE WHEN jsonb_array_length(s.synced_digests)<=$6 THEN
     (SELECT CASE WHEN count(*)=count(DISTINCT d) FILTER (
       WHERE jsonb_typeof(d)='string' AND (d#>>'{}') ~ '^[a-f0-9]{64}$'
     ) THEN s.synced_digests ? $5 END FROM jsonb_array_elements(s.synced_digests) d) END
 END
 FROM page p LEFT JOIN ops_node_script_sync s ON s.project_id=$1 AND s.node_id=p.id AND s.node_name=p.name
 ORDER BY p.id COLLATE "C"`

func (q nodeQuery) page(ctx context.Context, tx *sql.Tx) (ScriptNodeStatusPage, error) {
	out := ScriptNodeStatusPage{ScriptID: q.script, Items: []ScriptNodeConfirmation{}}
	reg, stamp, err := q.registered(ctx, tx)
	if err != nil {
		return out, err
	}
	out.Revision, out.SHA256 = reg.revision, reg.digest
	rows, err := tx.QueryContext(ctx, nodeStatusQuery, q.env, q.after.ID, q.search, q.limit+1, reg.digest, agentproto.MaxSignedScripts)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(out.Items) == q.limit {
			out.NextCursor = q.cursor(out.Items[q.limit-1].NodeID, stamp)
			break
		}
		row := ScriptNodeConfirmation{State: "unknown"}
		var at sql.NullTime
		var rev int64
		var has sql.NullBool
		var outdated bool
		if err = rows.Scan(&row.NodeID, &row.NodeName, &at, &rev, &outdated, &has); err != nil {
			return out, err
		}
		if at.Valid && has.Valid && rev > 0 && rev <= reg.latest {
			row.SyncedRevision = rev
			row.SyncedAt = at.Time.UTC().Format(time.RFC3339Nano)
			// The acknowledgement revision covers the application. Later
			// unrelated scripts do not invalidate this script's confirmation.
			switch {
			case outdated || rev < reg.revision || reg.approved.Valid && at.Time.Before(reg.approved.Time):
				row.State = "stale"
			case has.Bool:
				row.State = "included"
			default:
				row.State = "missing"
			}
		}
		out.Items = append(out.Items, row)
	}
	return out, rows.Err()
}

func RegisterNodeStatus(reg func(httpx.RouteSpec, http.HandlerFunc),
	auth func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool),
	open func(context.Context, string) (*sql.DB, string, func(), error)) {
	spec := httpx.RouteSpec{Method: "GET", Pattern: nodeStatusPath, Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment,
		EnvParam: "project", Tag: "ops", OperationID: "listOpsScriptNodeStatus", Summary: "查看脚本在有效节点上的最后登记确认", Response: ScriptNodeStatusPage{}}
	reg(spec, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		a, ok := auth(w, r, "viewer")
		if !ok {
			return
		}
		ctx := r.Context()
		db, app, cleanup, err := open(ctx, r.PathValue("project"))
		if cleanup != nil {
			defer cleanup()
		}
		if err != nil || db == nil || strings.TrimSpace(app) == "" {
			httpx.InternalError(w, err)
			return
		}
		q, ok := readQuery(w, r, a, app)
		if !ok {
			return
		}
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		defer tx.Rollback()
		if !q.authorize(w, ctx, tx, a) {
			return
		}
		page, err := q.page(ctx, tx)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			httpx.Fail(w, 404, "脚本不存在或尚未授权")
		case errors.Is(err, errChanged):
			httpx.Fail(w, 409, "脚本登记已变化或不可用，请重新读取")
		case err != nil:
			httpx.InternalError(w, err)
		default:
			httpx.WriteJSON(w, 200, page)
		}
	})
}
