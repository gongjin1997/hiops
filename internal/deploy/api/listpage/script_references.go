package listpage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

const referencesPath = "/environments/{project}/ops/scripts/{scriptId}/template-references"

type ScriptTemplateReference struct {
	TemplateID      string   `json:"templateId" label:"模板编号" required:"true"`
	TemplateName    string   `json:"templateName" label:"模板名称" required:"true"`
	TemplateVersion string   `json:"templateVersion" label:"模板版本" required:"true"`
	Kinds           []string `json:"kinds" label:"直接引用类型" required:"true" desc:"按 step、command、check 顺序列出脚本步骤、运维命令及脚本检查"`
}

type ScriptTemplateReferences struct {
	ScriptID   string                    `json:"scriptId" label:"脚本编号" required:"true"`
	Items      []ScriptTemplateReference `json:"items" label:"直接引用的普通模板版本" required:"true"`
	NextCursor string                    `json:"nextCursor,omitempty" label:"下一页游标"`
}

func init() {
	openapi.RegisterFragment(openapi.Fragment{Name: "script_template_references", Operations: map[string]openapi.OperationOverride{
		"GET " + referencesPath: {Description: "逐页核验运维记录和部署模板读权。仅列显式编号直接引用，不推断同名、同摘要、间接引用或未识别的旧格式。",
			QueryParameters: []map[string]any{
				{"name": "q", "in": "query", "description": "按模板编号或该版名称字面检索", "schema": map[string]any{"type": "string"}},
				{"name": "limit", "in": "query", "description": "每页条数", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": httpx.MaxPageSize, "default": httpx.DefaultPageSize}},
				{"name": "cursor", "in": "query", "description": "同一主体、环境、应用、脚本和查询的续页游标", "schema": map[string]any{"type": "string"}},
			}},
	}})
}

type referenceCursor struct {
	ID           string `json:"t"`
	Version      string `json:"v"`
	Registration string `json:"r"`
	Check        string `json:"c"`
}
type referenceQuery struct {
	env, app, script, search, binding string
	limit                             int
	after                             referenceCursor
}

func (q referenceQuery) cursor(id, v, stamp string) string {
	scope := strings.Join([]string{q.binding, id, v, stamp}, "\x00")
	return httpx.EncodeCursor(referenceCursor{ID: id, Version: v, Registration: stamp, Check: store.TokenDigest(scope)})
}

func parseReferenceQuery(w http.ResponseWriter, r *http.Request, a httpx.Actor, app string) (referenceQuery, bool) {
	q := referenceQuery{env: r.PathValue("project"), app: app, script: r.PathValue("scriptId")}
	bad := func(field string) (referenceQuery, bool) {
		httpx.FailCode(w, 400, httpx.ErrCodeBadRequest, "脚本引用查询参数无效", map[string]any{"field": field})
		return q, false
	}
	if q.script == "" || q.script == "." || q.script == ".." || !utf8.ValidString(q.script) || strings.TrimSpace(q.script) != q.script ||
		strings.ContainsAny(q.script, "/\\") || strings.IndexFunc(q.script, unicode.IsControl) >= 0 || utf8.RuneCountInString(q.script) > 128 {
		return bad("scriptId")
	}
	vals, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return bad("q")
	}
	for k, v := range vals {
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
	q.search, q.limit = strings.ToLower(pg.Query), pg.Limit
	q.binding = store.TokenDigest(strings.Join([]string{referencesPath, a.SubjectType, a.ID, q.env, q.app, q.script, pg.Query}, "\x00"))
	if raw := vals.Get("cursor"); raw != "" {
		c := &q.after
		if len(raw) > 32768 || httpx.DecodeCursor(raw, c) != nil || c.ID == "" || c.Version == "" || strings.ContainsRune(c.ID+c.Version, 0) ||
			len(c.Registration) != 64 || q.cursor(c.ID, c.Version, c.Registration) != raw {
			return bad("cursor")
		}
	}
	return q, true
}

func (q referenceQuery) authorized(w http.ResponseWriter, ctx context.Context, tx *sql.Tx, a httpx.Actor) bool {
	_, member, err := iam.UserEnvLevel(ctx, tx, q.env, a.ID)
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	if !member || a.SubjectType == store.SubjectTypeServiceAccount || store.SubjectTypeFromContext(ctx) == store.SubjectTypeServiceAccount {
		httpx.Fail(w, 404, "环境不存在或尚未授权")
		return false
	}
	for _, grant := range []string{perm.PermOpsRecordRead, perm.PermDeployTemplateRead} {
		d, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectID: a.ID, EnvID: q.env, ScopeType: perm.ScopeEnvironment, Permission: grant})
		if err != nil {
			httpx.InternalError(w, err)
			return false
		}
		if !d.Allowed {
			httpx.Fail(w, 403, "无权查询模板引用")
			return false
		}
	}
	var bound bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM env_storages e JOIN pg_namespace n ON n.nspname=e.namespace
       WHERE e.environment_id=$1 AND e.namespace=current_schema() AND
       (SELECT count(*) FROM pg_class WHERE relnamespace=n.oid AND oid IN
        (to_regclass('ops_scripts'),to_regclass('deploy_templates'),to_regclass('deploy_template_versions'),
         to_regclass('deploy_template_stack_commands'),to_regclass('deploy_template_stack_checks')))=5)`, q.env).Scan(&bound)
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

// History returns only the version headers selected by the existing detail
// reader, in version order. A later bridge can replace an earlier binding.
type History func(env, app, id string, parent, bridge []byte) []ScriptTemplateReference

func (q referenceQuery) read(w http.ResponseWriter, ctx context.Context, tx *sql.Tx, history History) {
	// References remain relevant for a disabled script. Its revision and
	// status bind continuations without treating a digest as a reference.
	var stamp string
	err := tx.QueryRowContext(ctx, `SELECT encode(sha256(convert_to(jsonb_build_array(registry_revision,script_status,sha256)::text,'UTF8')),'hex')
        FROM ops_scripts WHERE appid=$1 AND id=$2`, q.app, q.script).Scan(&stamp)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 404, "脚本不存在或尚未授权")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if q.after.ID != "" && q.after.Registration != stamp {
		httpx.Fail(w, 409, "脚本登记已变化，请重新读取")
		return
	}
	out := ScriptTemplateReferences{ScriptID: q.script, Items: []ScriptTemplateReference{}}
	rows, err := tx.QueryContext(ctx, referenceRows, q.app, q.script, q.after.ID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var parent, bridge, ops []byte
		if err = rows.Scan(&id, &parent, &bridge, &ops); err != nil {
			httpx.InternalError(w, err)
			return
		}
		versions := history(q.env, q.app, id, parent, bridge)
		if len(versions) == 0 {
			continue
		}
		var matches map[string]struct{ Command, Check bool }
		if err = json.Unmarshal(ops, &matches); err != nil {
			httpx.InternalError(w, err)
			return
		}
		for _, row := range versions {
			if id == q.after.ID && row.TemplateVersion <= q.after.Version {
				continue
			}
			if q.search != "" && !strings.Contains(strings.ToLower(id), q.search) && !strings.Contains(strings.ToLower(row.TemplateName), q.search) {
				continue
			}
			m := matches[row.TemplateVersion]
			if m.Command {
				row.Kinds = append(row.Kinds, "command")
			}
			if m.Check {
				row.Kinds = append(row.Kinds, "check")
			}
			if len(row.Kinds) == 0 {
				continue
			}
			if len(out.Items) == q.limit {
				last := out.Items[q.limit-1]
				out.NextCursor = q.cursor(last.TemplateID, last.TemplateVersion, stamp)
				httpx.WriteJSON(w, 200, out)
				return
			}
			out.Items = append(out.Items, row)
		}
	}
	if err = rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, out)
}

func RegisterReferences(reg func(httpx.RouteSpec, http.HandlerFunc),
	auth func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool),
	open func(context.Context, string) (*sql.DB, string, error), history History) {
	spec := httpx.RouteSpec{Method: "GET", Pattern: referencesPath, Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, EnvParam: "project",
		Tag: "ops", OperationID: "listOpsScriptTemplateReferences", Summary: "查询直接引用脚本的普通模板版本", Response: ScriptTemplateReferences{}}
	reg(spec, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		a, ok := auth(w, r, "viewer")
		if !ok {
			return
		}
		ctx := r.Context()
		db, app, err := open(ctx, r.PathValue("project"))
		if err != nil || db == nil || strings.TrimSpace(app) == "" {
			httpx.InternalError(w, err)
			return
		}
		q, ok := parseReferenceQuery(w, r, a, app)
		if !ok {
			return
		}
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		defer tx.Rollback()
		if q.authorized(w, ctx, tx, a) {
			q.read(w, ctx, tx, history)
		}
	})
}

// One stream ordered by template ID. Keep only fields used to establish
// identity, ownership, precedence and the name of each version. Compute
// the step match in PostgreSQL, never accept a stored match flag. Both
// flat legacy steps and canonical config objects must bind a string ID.
const referenceRows = `WITH script_ops AS (
 SELECT template_id, jsonb_object_agg(template_version,jsonb_build_object('command',command,'check',has_check)) AS links
 FROM (
   SELECT template_id,template_version,bool_or(cmd) AS command,bool_or(NOT cmd) AS has_check
   FROM (
     SELECT template_id,template_version,true AS cmd FROM deploy_template_stack_commands
      WHERE app_id=$1 AND script_id=$2 AND template_id COLLATE "C">=$3
     UNION ALL
     SELECT template_id,template_version,false FROM deploy_template_stack_checks
      WHERE app_id=$1 AND check_type='script' AND config->'scriptId'=to_jsonb($2::text) AND template_id COLLATE "C">=$3
   ) AS bindings GROUP BY template_id,template_version
 ) AS kinds GROUP BY template_id
), pairs AS (
 SELECT coalesce(t.id,v.id) AS id,v.payload AS parent,t.payload AS bridge` + templatesFrom + `
 AND coalesce(t.id,v.id) COLLATE "C">=$3
)
SELECT p.id,
 CASE WHEN p.parent IS NOT NULL THEN
   CASE WHEN jsonb_typeof(p.parent->'versions')='array'
          AND (NOT p.parent ? 'v1Revisions' OR jsonb_typeof(p.parent->'v1Revisions')='object')
     THEN h.parent || jsonb_build_object('versions',coalesce(h.versions,'[]'::jsonb))
     ELSE '{}'::jsonb END
 END, h.bridge,coalesce(o.links,'{}'::jsonb)
FROM pairs p LEFT JOIN script_ops o ON o.template_id=p.id
CROSS JOIN LATERAL (
 SELECT (jsonb_agg(header) FILTER (WHERE i=-1))->0 AS parent,
        (jsonb_agg(header) FILTER (WHERE i=0))->0 AS bridge,
        jsonb_agg(header ORDER BY i) FILTER (WHERE i>0) AS versions,
        bool_or(header->'directScriptStep'='true'::jsonb) AS matched
 FROM (
   SELECT i,CASE WHEN jsonb_typeof(doc)='object' THEN
     coalesce((SELECT jsonb_object_agg(k,v) FROM jsonb_each(doc) f(k,v)
       WHERE k IN ('id','amId','templateId','appId','appid','envId','projectId','environmentId','name','amName',
                   'version','amVersion','latestVersion','readOnly','sourceVersionId')), '{}'::jsonb)
     || jsonb_build_object('directScriptStep', i>=0 AND EXISTS (
       SELECT FROM jsonb_array_elements(CASE WHEN jsonb_typeof(doc->'steps')='array' THEN doc->'steps' ELSE '[]'::jsonb END) s(step)
       CROSS JOIN LATERAL (SELECT CASE
         WHEN step->>'stepType'='script' AND NOT step ?| ARRAY['type','config'] THEN step
         WHEN step->>'type'='script' AND NOT step ?| ARRAY['stepType','scriptId','scriptContent','script'] THEN step->'config'
       END) b(cfg)
       WHERE cfg->'scriptId'=to_jsonb($2::text)
         AND (NOT cfg ? 'scriptContent' OR cfg->'scriptContent'='""'::jsonb)
         AND (NOT cfg ? 'script' OR cfg->'script'='""'::jsonb)
     )) ELSE 'null'::jsonb END AS header
   FROM (
     SELECT -1 AS i,p.parent AS doc WHERE p.parent IS NOT NULL
     UNION ALL SELECT 0,p.bridge WHERE p.bridge IS NOT NULL
     UNION ALL SELECT ord,v FROM jsonb_array_elements(
       CASE WHEN jsonb_typeof(p.parent->'versions')='array' THEN p.parent->'versions' ELSE '[]'::jsonb END
     ) WITH ORDINALITY AS a(v,ord)
   ) docs
 ) projected
) h
WHERE o.links IS NOT NULL OR h.matched
ORDER BY p.id COLLATE "C"`
