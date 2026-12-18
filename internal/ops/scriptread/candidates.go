package scriptread

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

const (
	scriptCandidatesPath = "/environments/{project}/ops/scripts/candidates"
	scriptCandidateKind  = "ops-scripts"
	maxScriptQueryRunes  = 512
)

// ScriptCandidateItem represents one lightweight selectable script candidate for
// service-check script pickers (P5-24 G03 / W09). It never includes script content,
// paramRules, outputs, digests, or execution user details.
type ScriptCandidateItem struct {
	ID             string `json:"id" label:"脚本名称标识" required:"true"`
	Name           string `json:"name" label:"脚本名称" required:"true"`
	Description    string `json:"description" label:"脚本说明"`
	Disabled       bool   `json:"disabled" label:"是否不可选" required:"true"`
	DisabledReason string `json:"disabledReason" label:"不可选原因"`
}

// ScriptCandidateListResponse is the unified G03 cursor-paginated script candidate envelope.
type ScriptCandidateListResponse struct {
	Items      []ScriptCandidateItem `json:"items" label:"检查脚本候选列表" required:"true"`
	NextCursor string                `json:"nextCursor" label:"下一页游标"`
}

func init() {
	openapi.RegisterFragment(openapi.Fragment{
		Name: "ops_script_candidates_g03",
		Operations: map[string]openapi.OperationOverride{
			"GET " + scriptCandidatesPath: {
				Description: "按服务检查实际解析规则校验本环境检查脚本可选性，仅返回轻量标识、名称、说明与不可选原因，不返回正文与参数规则。",
				QueryParameters: []map[string]any{
					{
						"name":        "q",
						"in":          "query",
						"required":    false,
						"description": "按生效脚本的名称或说明关键字筛选（不区分大小写）",
						"schema":      map[string]any{"type": "string", "maxLength": maxScriptQueryRunes},
					},
					{
						"name":        "limit",
						"in":          "query",
						"required":    false,
						"description": "单页条数（默认 20，最大 200）",
						"schema":      map[string]any{"type": "integer", "minimum": 1, "maximum": httpx.MaxPageSize, "default": httpx.DefaultPageSize},
					},
					{
						"name":        "cursor",
						"in":          "query",
						"required":    false,
						"description": "上一页返回的稳定翻页游标（绑定环境、应用、主体及检索条件）",
						"schema":      map[string]any{"type": "string"},
					},
				},
			},
		},
	})
}

type scriptCandidateCursor struct {
	Kind     string `json:"k"`
	Disabled bool   `json:"d"`
	Name     string `json:"n"`
	Scope    string `json:"s"`
}

func scriptCandidateScope(envID, appID string, actor httpx.Actor, q string, disabled bool, name string) string {
	return store.TokenDigest(strings.Join([]string{
		scriptCandidateKind, envID, appID, actor.SubjectType, actor.ID, q, strconv.FormatBool(disabled), name,
	}, "\x00"))
}

func escapeScriptLikePattern(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(s) + "%"
}

type scriptCandidateQuery struct {
	env, app, q string
	limit       int
	cur         scriptCandidateCursor
	hasCur      bool
}

func readScriptCandidateQuery(w http.ResponseWriter, r *http.Request, envID, appID string, actor httpx.Actor) (scriptCandidateQuery, bool) {
	bad := func(field, msg string) (scriptCandidateQuery, bool) {
		httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, msg, map[string]any{"field": field})
		return scriptCandidateQuery{}, false
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return bad("q", "脚本候选查询参数无效")
	}
	for _, key := range []string{"q", "limit", "pageSize", "cursor", "before"} {
		v := values.Get(key)
		if len(values[key]) > 1 || !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
			return bad(key, "脚本候选查询参数无效")
		}
	}
	pg, ok := httpx.ReadCursorParams(w, r, httpx.DefaultPageSize, httpx.MaxPageSize)
	if !ok {
		return scriptCandidateQuery{}, false
	}
	if utf8.RuneCountInString(pg.Query) > maxScriptQueryRunes {
		return bad("q", "搜索关键词过长")
	}
	rawCursor := values.Get("cursor")
	rawBefore := values.Get("before")
	if rawCursor != "" && rawBefore != "" {
		return bad("cursor", "翻页游标无效")
	}
	if rawCursor == "" {
		rawCursor = rawBefore
	}
	out := scriptCandidateQuery{env: envID, app: appID, q: pg.Query, limit: pg.Limit}
	if rawCursor != "" {
		var cur scriptCandidateCursor
		if len(rawCursor) > 32768 ||
			httpx.DecodeCursor(rawCursor, &cur) != nil ||
			cur.Kind != scriptCandidateKind ||
			cur.Name == "" ||
			!utf8.ValidString(cur.Name) ||
			strings.ContainsRune(cur.Name, 0) ||
			cur.Scope != scriptCandidateScope(envID, appID, actor, pg.Query, cur.Disabled, cur.Name) ||
			httpx.EncodeCursor(cur) != rawCursor {
			return bad("cursor", "翻页游标无效")
		}
		out.cur = cur
		out.hasCur = true
	}
	return out, true
}

func authorizeScriptCandidates(w http.ResponseWriter, ctx context.Context, tx *sql.Tx, envID string, a httpx.Actor) bool {
	_, member, err := iam.UserEnvLevel(ctx, tx, envID, a.ID)
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	if !member || a.SubjectType == store.SubjectTypeServiceAccount || store.SubjectTypeFromContext(ctx) == store.SubjectTypeServiceAccount {
		httpx.Fail(w, http.StatusNotFound, "环境不存在或尚未授权")
		return false
	}
	d, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{
		SubjectID:  a.ID,
		EnvID:      envID,
		ScopeType:  perm.ScopeEnvironment,
		Permission: perm.PermOpsRecordRead,
	})
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	if !d.Allowed {
		httpx.Fail(w, http.StatusForbidden, "无权读取本环境检查脚本候选")
		return false
	}
	// Ensure ops_scripts is bound inside the authorized environment schema.
	var bound bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(
  SELECT FROM env_storages e JOIN pg_namespace n ON n.nspname=e.namespace
  WHERE e.environment_id=$1 AND e.namespace=current_schema()
    AND (SELECT count(*) FROM pg_class WHERE relnamespace=n.oid AND oid = to_regclass('ops_scripts'))=1
)`, envID).Scan(&bound)
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	if !bound {
		httpx.Fail(w, http.StatusNotFound, "当前环境脚本仓库不可用")
		return false
	}
	return true
}

// scriptCandidatesSQL resolves the effective row per exact script_name across ALL rows in the
// current application FIRST (matching BuildServiceCheckWork's ORDER BY created_date DESC LIMIT 1),
// computes tie/non-canonical-name/status/digest/type checks inside PostgreSQL without ever
// transferring script content over the wire, and ONLY THEN applies q filtering and keyset paging.
const scriptCandidatesSQL = `
WITH ws AS (
  SELECT chr(32) || chr(9) || chr(13) || chr(10) || chr(12) || chr(11) ||
         U&'\0085\00A0\1680\2000\2001\2002\2003\2004\2005\2006\2007\2008\2009\200A\2028\2029\202F\205F\3000' AS chars
),
ranked AS (
  SELECT
    coalesce(s.script_name, '') AS script_name,
    coalesce(s.script_desc, '') AS script_desc,
    lower(coalesce(s.type, '')) AS script_type,
    lower(btrim(coalesce(s.script_status, ''), ws.chars)) AS raw_status,
    lower(btrim(coalesce(s.sha256, ''), ws.chars)) AS stored_digest,
    encode(sha256(convert_to(coalesce(s.content, ''), 'UTF8')), 'hex') AS actual_digest,
    s.created_date,
    ROW_NUMBER() OVER (PARTITION BY coalesce(s.script_name, '') ORDER BY s.created_date DESC, s.id ASC) AS rn,
    LEAD(s.created_date) OVER (PARTITION BY coalesce(s.script_name, '') ORDER BY s.created_date DESC, s.id ASC) AS next_created_date,
    COUNT(*) OVER (PARTITION BY coalesce(s.script_name, '')) AS name_count,
    ws.chars AS ws_chars
  FROM ops_scripts s
  CROSS JOIN ws
  WHERE s.appid = $1
    AND btrim(coalesce(s.script_name, ''), ws.chars) <> ''
),
effective AS (
  SELECT
    script_name,
    script_desc,
    script_type,
    raw_status,
    stored_digest,
    actual_digest,
    (name_count > 1 AND created_date IS NOT DISTINCT FROM next_created_date) AS ambiguous_tie,
    (script_name <> btrim(script_name, ws_chars)) AS non_canonical_name
  FROM ranked
  WHERE rn = 1
),
evaluated AS (
  SELECT
    script_name,
    script_desc,
    script_type,
    raw_status,
    ambiguous_tie,
    non_canonical_name,
    (stored_digest !~ '^[0-9a-f]{64}$' OR stored_digest <> actual_digest) AS digest_mismatch,
    (
      non_canonical_name
      OR ambiguous_tie
      OR raw_status <> 'approved'
      OR stored_digest !~ '^[0-9a-f]{64}$'
      OR stored_digest <> actual_digest
      OR script_type NOT IN ('shell', 'sh', 'python', 'python3')
    ) AS disabled
  FROM effective
  WHERE ($2 = '' OR script_name ILIKE $3 ESCAPE '\' OR script_desc ILIKE $3 ESCAPE '\')
)
SELECT
  script_name,
  script_desc,
  script_type,
  raw_status,
  ambiguous_tie,
  non_canonical_name,
  digest_mismatch,
  disabled
FROM evaluated
WHERE (
  NOT $4::boolean
  OR (disabled > $5::boolean)
  OR (disabled = $5::boolean AND script_name COLLATE "C" > $6 COLLATE "C")
)
ORDER BY disabled ASC, script_name COLLATE "C" ASC
LIMIT $7
`

func scriptCandidateDisabledReason(nonCanonicalName, ambiguousTie bool, rawStatus string, digestMismatch bool, scriptType string) string {
	switch {
	case nonCanonicalName:
		return "脚本名称含首尾空白，请前往脚本仓库规范名称后再选"
	case ambiguousTie:
		return "存在多条同名脚本且无法唯一确定生效记录，请前往脚本仓库处理重名"
	case rawStatus == "revoked" || rawStatus == "disabled":
		return "脚本已撤销，无法用于服务检查"
	case rawStatus != "approved":
		return "脚本尚未登记为可执行，请前往脚本仓库保存登记后再选"
	case digestMismatch:
		return "脚本内容与登记摘要不一致，请前往脚本仓库重新保存登记后再选"
	case scriptType != "shell" && scriptType != "sh" && scriptType != "python" && scriptType != "python3":
		return "脚本类型不支持用于节点服务检查"
	default:
		return ""
	}
}

func (q scriptCandidateQuery) list(ctx context.Context, tx *sql.Tx, actor httpx.Actor) (ScriptCandidateListResponse, error) {
	likePat := ""
	if q.q != "" {
		likePat = escapeScriptLikePattern(q.q)
	}
	rows, err := tx.QueryContext(ctx, scriptCandidatesSQL,
		q.app, q.q, likePat, q.hasCur, q.cur.Disabled, q.cur.Name, q.limit+1)
	if err != nil {
		return ScriptCandidateListResponse{}, err
	}
	defer rows.Close()

	items := make([]ScriptCandidateItem, 0, q.limit+1)
	for rows.Next() {
		var name, desc, scriptType, rawStatus string
		var ambiguousTie, nonCanonicalName, digestMismatch, disabled bool
		if err := rows.Scan(&name, &desc, &scriptType, &rawStatus, &ambiguousTie, &nonCanonicalName, &digestMismatch, &disabled); err != nil {
			return ScriptCandidateListResponse{}, err
		}
		if strings.TrimSpace(name) != name {
			nonCanonicalName = true
			disabled = true
		}
		reason := ""
		if disabled {
			reason = scriptCandidateDisabledReason(nonCanonicalName, ambiguousTie, rawStatus, digestMismatch, scriptType)
		}
		items = append(items, ScriptCandidateItem{
			ID:             name,
			Name:           name,
			Description:    strings.TrimSpace(desc),
			Disabled:       disabled,
			DisabledReason: reason,
		})
	}
	if err := rows.Err(); err != nil {
		return ScriptCandidateListResponse{}, err
	}

	nextCursor := ""
	if len(items) > q.limit {
		items = items[:q.limit]
		last := items[q.limit-1]
		nextCursor = httpx.EncodeCursor(scriptCandidateCursor{
			Kind:     scriptCandidateKind,
			Disabled: last.Disabled,
			Name:     last.ID,
			Scope:    scriptCandidateScope(q.env, q.app, actor, q.q, last.Disabled, last.ID),
		})
	}
	return ScriptCandidateListResponse{
		Items:      items,
		NextCursor: nextCursor,
	}, nil
}

// RegisterCandidates mounts GET /environments/{project}/ops/scripts/candidates (P5-24 G03 / W09).
func RegisterCandidates(
	reg func(httpx.RouteSpec, http.HandlerFunc),
	auth func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool),
	open func(context.Context, string) (*sql.DB, string, func(), error),
) {
	spec := httpx.RouteSpec{
		Method:      http.MethodGet,
		Pattern:     scriptCandidatesPath,
		Permission:  perm.PermOpsRecordRead,
		Scope:       httpx.ScopeEnvironment,
		EnvParam:    "project",
		Tag:         "ops",
		OperationID: "listOpsScriptCandidates",
		Summary:     "查询本环境检查脚本候选列表",
		Response:    ScriptCandidateListResponse{},
	}
	reg(spec, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		actor, ok := auth(w, r, "viewer")
		if !ok {
			return
		}
		ctx := r.Context()
		envID := r.PathValue("project")
		db, appID, cleanup, err := open(ctx, envID)
		if cleanup != nil {
			defer cleanup()
		}
		if err != nil {
			httpx.RespondReleaseError(w, err)
			return
		}
		if db == nil || strings.TrimSpace(appID) == "" {
			httpx.InternalError(w, fmt.Errorf("missing environment scope"))
			return
		}
		q, ok := readScriptCandidateQuery(w, r, envID, appID, actor)
		if !ok {
			return
		}
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		defer tx.Rollback()
		if !authorizeScriptCandidates(w, ctx, tx, envID, actor) {
			return
		}
		resp, err := q.list(ctx, tx, actor)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, resp)
	})
}
