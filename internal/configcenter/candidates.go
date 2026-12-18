package configcenter

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/lib/pq"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/keyring"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

const (
	configLabelCandidatesPath = "/environments/{project}/config-center/labels/candidates"
	configItemCandidatesPath  = "/environments/{project}/config-center/items/candidates"
	configLabelCandidateKind  = "config-center-labels"
	configItemCandidateKind   = "config-center-items"
)

// ConfigLabelCandidateItem is one safe G03 dropdown option for a config label
// owned by the current environment's application. ID maps directly to confId / labelId.
type ConfigLabelCandidateItem struct {
	ID             string `json:"id" label:"配置标签标识" required:"true"`
	Name           string `json:"name" label:"标签名称" required:"true"`
	Description    string `json:"description" label:"说明"`
	Disabled       bool   `json:"disabled" label:"是否禁选" required:"true"`
	DisabledReason string `json:"disabledReason" label:"禁选原因"`
}

// ConfigLabelCandidateListResponse is the G03 cursor-paginated config label candidate envelope.
type ConfigLabelCandidateListResponse struct {
	Items      []ConfigLabelCandidateItem `json:"items" label:"配置标签候选列表" required:"true"`
	NextCursor string                     `json:"nextCursor" label:"下一页游标"`
}

// ConfigItemCandidateItem is one safe G03 dropdown option for a non-sensitive,
// well-typed config item owned by the current environment's application.
// ID maps directly to pid and LabelID maps directly to confId in updateConfig.
type ConfigItemCandidateItem struct {
	ID             string `json:"id" label:"配置项标识" required:"true"`
	LabelID        string `json:"labelId" label:"所属标签标识" required:"true"`
	LabelName      string `json:"labelName" label:"所属标签名称" required:"true"`
	Key            string `json:"key" label:"配置键" required:"true"`
	Name           string `json:"name" label:"参数名称" required:"true"`
	Type           string `json:"type" label:"参数类型" required:"true"`
	Description    string `json:"description" label:"说明"`
	Disabled       bool   `json:"disabled" label:"是否禁选" required:"true"`
	DisabledReason string `json:"disabledReason" label:"禁选原因"`
}

// ConfigItemCandidateListResponse is the G03 cursor-paginated config item candidate envelope.
type ConfigItemCandidateListResponse struct {
	Items      []ConfigItemCandidateItem `json:"items" label:"配置项候选列表" required:"true"`
	NextCursor string                    `json:"nextCursor" label:"下一页游标"`
}

type configCandidateCursor struct {
	Scope   string `json:"scope"`
	SortKey string `json:"sortKey"`
	ID      string `json:"id"`
}

type configCandidateQuery struct {
	q         string
	labelID   string
	limit     int
	cursor    configCandidateCursor
	hasCursor bool
	scope     string
}

func init() {
	baseParams := func(qDesc string) []map[string]any {
		return []map[string]any{
			{
				"name":        "q",
				"in":          "query",
				"required":    false,
				"description": qDesc,
				"schema":      map[string]any{"type": "string", "maxLength": 256},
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
				"description": "上一页返回的稳定翻页游标",
				"schema":      map[string]any{"type": "string"},
			},
		}
	}
	itemParams := append([]map[string]any{{
		"name":        "labelId",
		"in":          "query",
		"required":    false,
		"description": "按本应用配置标签标识（confId）筛选；传入不存在或外应用标签时返回空列表",
		"schema":      map[string]any{"type": "string", "maxLength": 128},
	}}, baseParams("按参数名称、键名、标签名称、说明或标识关键字筛选（不区分大小写，不匹配配置值）")...)
	openapi.RegisterFragment(openapi.Fragment{
		Name: "config_center_candidates",
		Operations: map[string]openapi.OperationOverride{
			"GET " + configLabelCandidatesPath: {
				Summary:         "查询本环境应用配置标签安全候选列表",
				Description:     "仅返回当前环境所属应用的配置标签安全显示元数据，候选 id 映射 confId / labelId，不包含配置值或敏感字段。",
				QueryParameters: baseParams("按标签名称、说明或标识关键字筛选（不区分大小写）"),
			},
			"GET " + configItemCandidatesPath: {
				Summary:         "查询本环境应用配置项安全候选列表",
				Description:     "仅返回当前环境所属应用、已关联本应用标签且具备明确 name/type 的非敏感普通配置项安全元数据；候选 id 映射 pid，labelId 映射 confId，不读取也不暴露配置值。",
				QueryParameters: itemParams,
			},
		},
	})
}

func (a V1API) registerCandidateRoutes(m *http.ServeMux) {
	httpx.RegisterAPI(m, a.Routes, a.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:      http.MethodGet,
		Pattern:     configLabelCandidatesPath,
		Permission:  perm.PermConfigItemRead,
		Scope:       httpx.ScopeEnvironment,
		EnvParam:    "project",
		Tag:         "config",
		OperationID: "listConfigCenterLabelCandidates",
		Summary:     "查询本环境应用配置标签安全候选列表",
		Response:    ConfigLabelCandidateListResponse{},
	}, a.handleListLabelCandidates)

	httpx.RegisterAPI(m, a.Routes, a.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:      http.MethodGet,
		Pattern:     configItemCandidatesPath,
		Permission:  perm.PermConfigItemRead,
		Scope:       httpx.ScopeEnvironment,
		EnvParam:    "project",
		Tag:         "config",
		OperationID: "listConfigCenterItemCandidates",
		Summary:     "查询本环境应用配置项安全候选列表",
		Response:    ConfigItemCandidateListResponse{},
	}, a.handleListItemCandidates)
}

func decodeStrictCandidateCursor(token string) (configCandidateCursor, bool) {
	var cur configCandidateCursor
	if len(token) > 4096 {
		return cur, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(raw) == 0 || len(raw) > 4096 {
		return cur, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cur); err != nil {
		return cur, false
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return cur, false
	}
	if cur.Scope == "" || cur.SortKey == "" || cur.ID == "" {
		return cur, false
	}
	if !utf8.ValidString(cur.SortKey) || !utf8.ValidString(cur.ID) || strings.ContainsRune(cur.SortKey+cur.ID, 0) {
		return cur, false
	}
	return cur, true
}

func readConfigCandidateQuery(w http.ResponseWriter, r *http.Request, kind string, actor httpx.Actor, envID, appID string, allowLabelID bool) (configCandidateQuery, bool) {
	qMap, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		httpx.FailField(w, "q", "查询参数编码无效")
		return configCandidateQuery{}, false
	}
	var fields httpx.FieldErrors
	out := configCandidateQuery{limit: httpx.DefaultPageSize}

	qValid := true
	if vals, exists := qMap["q"]; exists {
		if len(vals) > 1 {
			fields.Add("q", "搜索词参数不能重复")
			qValid = false
		} else {
			rawQ := vals[0]
			trimmed := strings.TrimSpace(rawQ)
			if !utf8.ValidString(rawQ) || strings.ContainsAny(rawQ, "\x00\r\n") || utf8.RuneCountInString(trimmed) > 256 {
				fields.Add("q", "搜索词不能含控制字符且最长 256 字")
				qValid = false
			} else {
				out.q = trimmed
			}
		}
	}

	labelValid := true
	if allowLabelID {
		if vals, exists := qMap["labelId"]; exists {
			if len(vals) > 1 {
				fields.Add("labelId", "配置标签标识参数不能重复")
				labelValid = false
			} else {
				rawLabel := vals[0]
				trimmed := strings.TrimSpace(rawLabel)
				if !utf8.ValidString(rawLabel) || strings.ContainsAny(rawLabel, "\x00\r\n\t") || utf8.RuneCountInString(trimmed) > 128 {
					fields.Add("labelId", "配置标签标识不能含控制字符且最长 128 字")
					labelValid = false
				} else {
					out.labelID = trimmed
				}
			}
		}
	}

	if vals, exists := qMap["limit"]; exists {
		if len(vals) > 1 {
			fields.Add("limit", "单页条数参数不能重复")
		} else if rawLimit := strings.TrimSpace(vals[0]); rawLimit != "" {
			v, err := strconv.Atoi(rawLimit)
			if err != nil || v < 1 || v > httpx.MaxPageSize {
				fields.Add("limit", "单页条数须为 1 至 "+strconv.Itoa(httpx.MaxPageSize)+" 之间的整数")
			} else {
				out.limit = v
			}
		}
	}

	out.scope = store.TokenDigest(strings.Join([]string{
		kind,
		actor.SubjectType,
		actor.ID,
		envID,
		appID,
		out.labelID,
		out.q,
	}, "\x00"))

	if vals, exists := qMap["cursor"]; exists {
		if len(vals) > 1 {
			fields.Add("cursor", "翻页游标参数不能重复")
		} else if rawCursor := strings.TrimSpace(vals[0]); rawCursor != "" {
			cur, ok := decodeStrictCandidateCursor(rawCursor)
			if !ok || (qValid && labelValid && cur.Scope != out.scope) {
				fields.Add("cursor", "翻页游标无效，请重新查询")
			} else {
				out.cursor = cur
				out.hasCursor = true
			}
		}
	}

	if fields.Any() {
		httpx.FailFields(w, fields.List())
		return configCandidateQuery{}, false
	}
	return out, true
}

// eligibleLabelsCTE selects only safe display metadata for config labels strictly
// owned by the current environment's application, isolating unowned, cross-app,
// cross-env, ID-conflicting, and unnamed/malformed records before pagination.
const eligibleLabelsCTE = `WITH eligible_labels AS (
 SELECT
  l.id,
  coalesce(
   nullif(CASE WHEN jsonb_typeof(l.payload->'labelName')='string' THEN btrim(l.payload->>'labelName') ELSE '' END, ''),
   nullif(CASE WHEN jsonb_typeof(l.payload->'name')='string' THEN btrim(l.payload->>'name') ELSE '' END, ''),
   ''
  ) AS label_name,
  coalesce(
   nullif(CASE WHEN jsonb_typeof(l.payload->'description')='string' THEN btrim(l.payload->>'description') ELSE '' END, ''),
   nullif(CASE WHEN jsonb_typeof(l.payload->'attribute')='string' THEN btrim(l.payload->>'attribute') ELSE '' END, ''),
   ''
  ) AS description
 FROM config_labels l
 WHERE $1::text <> ''
  AND btrim(l.id) <> ''
  AND jsonb_typeof(l.payload->'appId') = 'string'
  AND l.payload->>'appId' = $1::text
  AND (NOT (l.payload ? 'envId') OR (jsonb_typeof(l.payload->'envId') IN ('string','null') AND coalesce(nullif(l.payload->>'envId',''), $2::text) = $2::text))
  AND (NOT (l.payload ? 'environmentId') OR (jsonb_typeof(l.payload->'environmentId') IN ('string','null') AND coalesce(nullif(l.payload->>'environmentId',''), $2::text) = $2::text))
  AND (NOT (l.payload ? 'projectId') OR (jsonb_typeof(l.payload->'projectId') IN ('string','null') AND coalesce(nullif(l.payload->>'projectId',''), $2::text) = $2::text))
  AND (NOT (l.payload ? 'id') OR (jsonb_typeof(l.payload->'id') IN ('string','null') AND coalesce(nullif(l.payload->>'id',''), l.id) = l.id))
  AND (NOT (l.payload ? 'confId') OR (jsonb_typeof(l.payload->'confId') IN ('string','null') AND coalesce(nullif(l.payload->>'confId',''), l.id) = l.id))
  AND (NOT (l.payload ? 'labelName') OR jsonb_typeof(l.payload->'labelName') IN ('string','null'))
  AND (NOT (l.payload ? 'name') OR jsonb_typeof(l.payload->'name') IN ('string','null'))
)`

const labelCandidatesSQL = eligibleLabelsCTE + `
SELECT id, label_name, description, lower(label_name) AS sort_key
FROM eligible_labels
WHERE label_name <> ''
 AND ($3::text = '' OR strpos(lower(label_name), lower($3::text)) > 0 OR strpos(lower(description), lower($3::text)) > 0 OR strpos(lower(id), lower($3::text)) > 0)
 AND (NOT $4::boolean OR (lower(label_name) COLLATE "C", id COLLATE "C") > ($5::text COLLATE "C", $6::text COLLATE "C"))
ORDER BY lower(label_name) COLLATE "C" ASC, id COLLATE "C" ASC
LIMIT $7`

// itemCandidatesSQL joins config_items strictly to eligible_labels and projects
// ONLY safe display metadata without ever reading payload->'value', secretEncB64,
// or secretValue. Sensitive, unowned, label-conflicting, unnamed, untyped, or
// unknown-type items are excluded before cursor pagination.
const itemCandidatesSQL = eligibleLabelsCTE + `,
eligible_items AS (
 SELECT
  p.id,
  l.id AS label_id,
  l.label_name,
  btrim(p.payload->>'key') AS item_key,
  btrim(p.payload->>'name') AS item_name,
  lower(btrim(p.payload->>'type')) AS item_type,
  coalesce(
   nullif(CASE WHEN jsonb_typeof(p.payload->'description')='string' THEN btrim(p.payload->>'description') ELSE '' END, ''),
   nullif(CASE WHEN jsonb_typeof(p.payload->'desc')='string' THEN btrim(p.payload->>'desc') ELSE '' END, ''),
   ''
  ) AS description
 FROM config_items p
 JOIN eligible_labels l ON l.label_name <> '' AND l.id = p.payload->>'confId'
 WHERE btrim(p.id) <> ''
  AND jsonb_typeof(p.payload->'confId') = 'string'
  AND p.payload->>'confId' <> ''
  AND ($3::text = '' OR l.id = $3::text)
  AND (NOT (p.payload ? 'labelId') OR (jsonb_typeof(p.payload->'labelId') IN ('string','null') AND coalesce(nullif(p.payload->>'labelId',''), p.payload->>'confId') = p.payload->>'confId'))
  AND (NOT (p.payload ? 'appId') OR (jsonb_typeof(p.payload->'appId') IN ('string','null') AND coalesce(nullif(p.payload->>'appId',''), $1::text) = $1::text))
  AND (NOT (p.payload ? 'envId') OR (jsonb_typeof(p.payload->'envId') IN ('string','null') AND coalesce(nullif(p.payload->>'envId',''), $2::text) = $2::text))
  AND (NOT (p.payload ? 'environmentId') OR (jsonb_typeof(p.payload->'environmentId') IN ('string','null') AND coalesce(nullif(p.payload->>'environmentId',''), $2::text) = $2::text))
  AND (NOT (p.payload ? 'projectId') OR (jsonb_typeof(p.payload->'projectId') IN ('string','null') AND coalesce(nullif(p.payload->>'projectId',''), $2::text) = $2::text))
  AND (NOT (p.payload ? 'id') OR (jsonb_typeof(p.payload->'id') IN ('string','null') AND coalesce(nullif(p.payload->>'id',''), p.id) = p.id))
  AND (NOT (p.payload ? 'paramsId') OR (jsonb_typeof(p.payload->'paramsId') IN ('string','null') AND coalesce(nullif(p.payload->>'paramsId',''), p.id) = p.id))
  AND NOT (p.payload ? 'secretEncB64')
  AND NOT (p.payload ? 'secretValue')
  AND (NOT (p.payload ? 'sensitive') OR (jsonb_typeof(p.payload->'sensitive') = 'boolean' AND p.payload->'sensitive' = 'false'::jsonb))
  AND jsonb_typeof(p.payload->'key') = 'string' AND btrim(p.payload->>'key') <> ''
  AND jsonb_typeof(p.payload->'name') = 'string' AND btrim(p.payload->>'name') <> ''
  AND jsonb_typeof(p.payload->'type') = 'string' AND lower(btrim(p.payload->>'type')) IN ('string', 'json', 'hosts')
)
SELECT id, label_id, label_name, item_key, item_name, item_type, description, lower(item_name) AS sort_key
FROM eligible_items
WHERE ($4::text = '' OR strpos(lower(item_name), lower($4::text)) > 0 OR strpos(lower(item_key), lower($4::text)) > 0 OR strpos(lower(label_name), lower($4::text)) > 0 OR strpos(lower(description), lower($4::text)) > 0 OR strpos(lower(id), lower($4::text)) > 0)
 AND (NOT $5::boolean OR (lower(item_name) COLLATE "C", id COLLATE "C") > ($6::text COLLATE "C", $7::text COLLATE "C"))
ORDER BY lower(item_name) COLLATE "C" ASC, id COLLATE "C" ASC
LIMIT $8`

func (a V1API) handleListLabelCandidates(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := a.ProjectAuth(w, r, "viewer")
	if !ok {
		return
	}
	envID := r.PathValue("project")
	envDB, appID, err := a.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	appID = strings.TrimSpace(appID)
	params, ok := readConfigCandidateQuery(w, r, configLabelCandidateKind, actor, envID, appID, false)
	if !ok {
		return
	}
	if appID == "" {
		httpx.WriteJSON(w, http.StatusOK, ConfigLabelCandidateListResponse{Items: []ConfigLabelCandidateItem{}})
		return
	}
	rows, err := envDB.QueryContext(r.Context(), labelCandidatesSQL,
		appID, envID, params.q, params.hasCursor, params.cursor.SortKey, params.cursor.ID, params.limit+1)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()

	items := make([]ConfigLabelCandidateItem, 0, params.limit)
	nextCursor := ""
	var lastSortKey, lastID string
	for rows.Next() {
		var item ConfigLabelCandidateItem
		var sortKey string
		if err := rows.Scan(&item.ID, &item.Name, &item.Description, &sortKey); err != nil {
			httpx.InternalError(w, err)
			return
		}
		if len(items) == params.limit {
			nextCursor = httpx.EncodeCursor(configCandidateCursor{
				Scope:   params.scope,
				SortKey: lastSortKey,
				ID:      lastID,
			})
			break
		}
		items = append(items, item)
		lastSortKey, lastID = sortKey, item.ID
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, ConfigLabelCandidateListResponse{
		Items:      items,
		NextCursor: nextCursor,
	})
}

func (a V1API) handleListItemCandidates(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := a.ProjectAuth(w, r, "viewer")
	if !ok {
		return
	}
	envID := r.PathValue("project")
	envDB, appID, err := a.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	appID = strings.TrimSpace(appID)
	params, ok := readConfigCandidateQuery(w, r, configItemCandidateKind, actor, envID, appID, true)
	if !ok {
		return
	}
	if appID == "" {
		httpx.WriteJSON(w, http.StatusOK, ConfigItemCandidateListResponse{Items: []ConfigItemCandidateItem{}})
		return
	}
	rows, err := envDB.QueryContext(r.Context(), itemCandidatesSQL,
		appID, envID, params.labelID, params.q, params.hasCursor, params.cursor.SortKey, params.cursor.ID, params.limit+1)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()

	items := make([]ConfigItemCandidateItem, 0, params.limit)
	nextCursor := ""
	var lastSortKey, lastID string
	for rows.Next() {
		var item ConfigItemCandidateItem
		var sortKey string
		if err := rows.Scan(&item.ID, &item.LabelID, &item.LabelName, &item.Key, &item.Name, &item.Type, &item.Description, &sortKey); err != nil {
			httpx.InternalError(w, err)
			return
		}
		if len(items) == params.limit {
			nextCursor = httpx.EncodeCursor(configCandidateCursor{
				Scope:   params.scope,
				SortKey: lastSortKey,
				ID:      lastID,
			})
			break
		}
		items = append(items, item)
		lastSortKey, lastID = sortKey, item.ID
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, ConfigItemCandidateListResponse{
		Items:      items,
		NextCursor: nextCursor,
	})
}

// StackLabel and StackValue are internal projections. Never project a value
// before verifying its label, ownership, ordinary type and protection flags.
type StackLabel struct{ ID, Name, Version string }
type StackValue struct {
	ID, Key, Label, Kind, Version string
	Value                         sql.NullString
}

// ReadStackLabels uses the same label scope as the picker. Do not drop
// unsuitable matching items: the caller must block default substitution.
func ReadStackLabels(ctx context.Context, tx *sql.Tx, app, env string, labels, keys []string) ([]StackLabel, []StackValue, error) {
	rows, err := tx.QueryContext(ctx, eligibleLabelsCTE+`
 SELECT e.id,e.label_name,l.xmin::text FROM eligible_labels e JOIN config_labels l ON e.id=l.id
 WHERE e.label_name<>'' AND e.id=ANY($3::text[]) AND coalesce(nullif(l.payload->>'appid',''),$1)=$1
 ORDER BY e.id COLLATE "C"`, app, env, pq.Array(labels))
	if err != nil {
		return nil, nil, err
	}
	var selected []StackLabel
	for rows.Next() {
		var l StackLabel
		if err = rows.Scan(&l.ID, &l.Name, &l.Version); err != nil {
			rows.Close()
			return nil, nil, err
		}
		selected = append(selected, l)
	}
	if err = rows.Close(); err != nil {
		return nil, nil, err
	}
	if err = rows.Err(); err != nil {
		return nil, nil, err
	}
	if len(selected) != len(labels) {
		return nil, nil, sql.ErrNoRows
	}
	if len(keys) == 0 {
		return selected, nil, nil
	}
	// A conflicting alias is a blocked match even when only labelId names
	// a selected label. Keep all protected fields inside PostgreSQL.
	const read = `WITH chosen AS (
 SELECT id,xmin::text AS ver,payload AS p,btrim(payload->>'key') AS k,
 lower(btrim(payload->>'type')) AS kind FROM config_items
 WHERE (payload->>'confId'=ANY($3::text[]) OR payload->>'labelId'=ANY($3::text[]))
 AND btrim(payload->>'key')=ANY($4::text[])
 )
 SELECT id,k,coalesce(p->>'confId',''),coalesce(kind,''),ver,
 CASE WHEN id<>'' AND jsonb_typeof(p->'key')='string' AND p->>'key'=k
 AND jsonb_typeof(p->'confId')='string' AND p->>'confId'=ANY($3::text[])
 AND coalesce(p->>'labelId',p->>'confId')=p->>'confId'
 AND jsonb_typeof(p->'appId')='string' AND p->>'appId'=$1
 AND coalesce(p->>'appid',$1)=$1
 AND coalesce(p->>'envId',$2)=$2 AND coalesce(p->>'environmentId',$2)=$2 AND coalesce(p->>'projectId',$2)=$2
 AND coalesce(p->>'id',id)=id AND coalesce(p->>'paramsId',id)=id
 AND jsonb_typeof(p->'name')='string' AND btrim(p->>'name')<>''
 AND p->'sensitive'='false'::jsonb AND kind IN ('string','hosts')
 AND NOT (p ?| ARRAY['secretEncB64','secretValue','encryptedValue','ciphertext','encryptTag','encrypt_tag'])
 AND NOT EXISTS (SELECT FROM unnest(ARRAY['labelId','appid','envId','environmentId','projectId','id','paramsId']) f
   WHERE p ? f AND jsonb_typeof(p->f)<>'string')
 AND coalesce(p->'encrypted','false'::jsonb)='false'::jsonb AND coalesce(p->'encrypt','false'::jsonb)='false'::jsonb
 THEN CASE WHEN jsonb_typeof(p->'value')='string' AND NOT starts_with(p->>'value',$5)
 AND NOT starts_with(p->>'value',$6) AND NOT starts_with(p->>'value',$7) THEN p->>'value' END END
 FROM chosen ORDER BY k COLLATE "C",id COLLATE "C"`
	rows, err = tx.QueryContext(ctx, read, app, env, pq.Array(labels), pq.Array(keys), EncryptedPrefix, keyring.SM4ValuePrefix, httpx.LegacySecretPrefix)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var values []StackValue
	for rows.Next() {
		var x StackValue
		if err = rows.Scan(&x.ID, &x.Key, &x.Label, &x.Kind, &x.Version, &x.Value); err != nil {
			return nil, nil, err
		}
		values = append(values, x)
	}
	return selected, values, rows.Err()
}
