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
	scriptCandidatesPath = "/environments/{environment}/ops/scripts/candidates"
	scriptCandidateKind  = "ops-scripts"
	maxScriptQueryRunes  = 512
)

// ScriptCandidateItem represents one lightweight selectable script candidate for
// service-check script pickers (P5-24 G03 / W09). It never includes script content,
// paramRules, outputs, digests, or execution user details.
type ScriptCandidateItem struct {
	ID             string `json:"id" label:"脚本登记编号" required:"true"`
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
						"description": "按登记脚本的名称或说明关键字筛选（不区分大小写）",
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
						"description": "上一页返回的稳定翻页游标（绑定环境、主体及检索条件）",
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
	ID       string `json:"id"`
	Scope    string `json:"s"`
}

func scriptCandidateScope(envID string, actor httpx.Actor, q string, disabled bool, name, id string) string {
	return store.TokenDigest(strings.Join([]string{
		scriptCandidateKind, envID, actor.SubjectType, actor.ID, q, strconv.FormatBool(disabled), name, id,
	}, "\x00"))
}

type scriptCandidateQuery struct {
	env, q string
	limit  int
	cur    scriptCandidateCursor
	hasCur bool
}

func readScriptCandidateQuery(w http.ResponseWriter, r *http.Request, envID string, actor httpx.Actor) (scriptCandidateQuery, bool) {
	bad := func(field, msg string) (scriptCandidateQuery, bool) {
		httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, msg, map[string]any{"field": field})
		return scriptCandidateQuery{}, false
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return bad("q", "脚本候选查询参数无效")
	}
	for key, entries := range values {
		if key != "q" && key != "limit" && key != "cursor" {
			return bad("q", "脚本候选查询参数无效")
		}
		v := values.Get(key)
		if len(entries) > 1 || !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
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
	out := scriptCandidateQuery{env: envID, q: pg.Query, limit: pg.Limit}
	if rawCursor != "" {
		var cur scriptCandidateCursor
		if len(rawCursor) > 32768 ||
			httpx.DecodeCursor(rawCursor, &cur) != nil ||
			cur.Kind != scriptCandidateKind ||
			cur.ID == "" || strings.ContainsRune(cur.ID, 0) || cur.Name == "" ||
			!utf8.ValidString(cur.Name) ||
			strings.ContainsRune(cur.Name, 0) ||
			cur.Scope != scriptCandidateScope(envID, actor, pg.Query, cur.Disabled, cur.Name, cur.ID) ||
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
	if !member {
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
	return scriptScope(w, ctx, tx, envID)
}

// Only read registrations from the environment authorized for this request.
func scriptScope(w http.ResponseWriter, ctx context.Context, tx *sql.Tx, envID string) bool {
	var bound bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM env_storages WHERE environment_id=$1 AND namespace=current_schema())`, envID).Scan(&bound)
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

// Each candidate represents one registration. The name is only a label;
// equal names use the registration ID as the final paging key.
const scriptCandidatesSQL = `
WITH ws AS (
  SELECT chr(32) || chr(9) || chr(13) || chr(10) || chr(12) || chr(11) ||
         U&'\0085\00A0\1680\2000\2001\2002\2003\2004\2005\2006\2007\2008\2009\200A\2028\2029\202F\205F\3000' AS chars
),
candidates AS MATERIALIZED (
SELECT id,script_name,coalesce(script_desc,'') AS description,
 CASE WHEN script_name <> btrim(script_name, ws.chars) THEN '脚本名称含首尾空白，请前往脚本仓库规范名称后再选'
      WHEN script_status = 'revoked' THEN '脚本已撤销，无法用于服务检查'
      WHEN script_status <> 'approved' THEN '脚本尚未登记为可执行，请前往脚本仓库保存登记后再选'
      WHEN coalesce(content,'')='' OR lower(sha256) <> encode(sha256(convert_to(content,'UTF8')),'hex')
           THEN '脚本内容与登记摘要不一致，请前往脚本仓库重新保存登记后再选'
      WHEN lower(coalesce(type,'')) NOT IN ('shell','sh','python','python3') THEN '脚本类型不支持用于节点服务检查'
      ELSE '' END AS reason
FROM ops_scripts CROSS JOIN ws
WHERE btrim(script_name,ws.chars)<>''
 AND ($1='' OR strpos(lower(script_name),lower($1))>0 OR strpos(lower(script_desc),lower($1))>0)
)
SELECT id,script_name,description,reason FROM candidates
WHERE NOT $2::boolean OR (reason<>'',script_name COLLATE "C",id COLLATE "C")>($3::boolean,$4::text COLLATE "C",$5::text COLLATE "C")
ORDER BY (reason<>''), script_name COLLATE "C",id COLLATE "C"
LIMIT $6`

func (q scriptCandidateQuery) list(ctx context.Context, tx *sql.Tx, actor httpx.Actor) (ScriptCandidateListResponse, error) {
	rows, err := tx.QueryContext(ctx, scriptCandidatesSQL, q.q, q.hasCur, q.cur.Disabled, q.cur.Name, q.cur.ID, q.limit+1)
	if err != nil {
		return ScriptCandidateListResponse{}, err
	}
	defer rows.Close()

	items := make([]ScriptCandidateItem, 0, q.limit+1)
	for rows.Next() {
		var item ScriptCandidateItem
		if err := rows.Scan(&item.ID, &item.Name, &item.Description, &item.DisabledReason); err != nil {
			return ScriptCandidateListResponse{}, err
		}
		item.Description = strings.TrimSpace(item.Description)
		item.Disabled = item.DisabledReason != ""
		items = append(items, item)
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
			Name:     last.Name, ID: last.ID,
			Scope: scriptCandidateScope(q.env, actor, q.q, last.Disabled, last.Name, last.ID),
		})
	}
	return ScriptCandidateListResponse{
		Items:      items,
		NextCursor: nextCursor,
	}, nil
}

// RegisterCandidates mounts GET /environments/{environment}/ops/scripts/candidates (P5-24 G03 / W09).
func RegisterCandidates(
	reg func(httpx.RouteSpec, http.HandlerFunc),
	auth httpx.ProjectAuth,
	open func(context.Context, string) (*sql.DB, error),
) {
	spec := httpx.RouteSpec{
		Method:      http.MethodGet,
		Pattern:     scriptCandidatesPath,
		Permission:  perm.PermOpsRecordRead,
		Scope:       httpx.ScopeEnvironment,
		Tag:         "ops",
		OperationID: "listOpsScriptCandidates",
		Summary:     "查询本环境检查脚本候选列表",
		Response:    ScriptCandidateListResponse{},
	}
	reg(spec, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		actor, ok := auth(w, r, perm.LevelRead)
		if !ok {
			return
		}
		ctx := r.Context()
		envID := r.PathValue("environment")
		db, err := open(ctx, envID)
		if err != nil {
			httpx.RespondReleaseError(w, err)
			return
		}
		if db == nil || strings.TrimSpace(envID) == "" {
			httpx.InternalError(w, fmt.Errorf("当前环境脚本仓库作用域缺失"))
			return
		}
		q, ok := readScriptCandidateQuery(w, r, envID, actor)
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
