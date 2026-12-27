package configcenter

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"hiops/internal/httpx"
	"hiops/internal/openapi"

	"github.com/lib/pq"
)

type ConfigCenterItem struct {
	ConfigItemWriteResponse
	Revision int `json:"revision" label:"快照修订号" required:"true" minimum:"0" desc:"更新时通过 If-Match 携带加双引号的修订号。"`
}

type ConfigItemListResponse struct {
	Items    []ConfigCenterItem `json:"items" label:"当前页配置项" required:"true"`
	Total    int                `json:"total" label:"符合筛选条件的配置项总数" required:"true"`
	Page     int                `json:"page" label:"当前页码" required:"true"`
	PageSize int                `json:"pageSize" label:"每页条数" required:"true"`
}

type ConfigLabelSummary struct {
	ID          string `json:"id" label:"标签编号" required:"true"`
	Name        string `json:"name" label:"标签名称" required:"true"`
	Description string `json:"description" label:"说明" required:"true"`
	Count       int    `json:"count" label:"本标签下的配置项总数" required:"true"`
}

type ConfigLabelListResponse struct {
	Items        []ConfigLabelSummary `json:"items" label:"配置标签索引" required:"true"`
	Total        int                  `json:"total" label:"自定义标签总数" required:"true"`
	ItemCount    int                  `json:"itemCount" label:"全部配置项数" required:"true"`
	DefaultCount int                  `json:"defaultCount" label:"默认分组的配置项数" required:"true"`
}

func init() {
	const items = "GET /environments/{environment}/config-center/items"
	param := func(name, desc string, schema map[string]any) map[string]any {
		p := openapi.StringParameter("query", name, desc, false)
		p["schema"] = schema
		return p
	}
	openapi.RegisterFragment(openapi.Fragment{Name: "config_center_lists", Operations: map[string]openapi.OperationOverride{
		items: {QueryParameters: []map[string]any{
			param("page", "页码", map[string]any{"type": "integer", "minimum": 1, "maximum": 100000, "default": 1}),
			param("pageSize", "每页条数", map[string]any{"type": "integer", "minimum": 1, "maximum": httpx.MaxPageSize, "default": httpx.DefaultPageSize}),
			param("q", "键名或说明包含的文字，忽略大小写，不检索值", map[string]any{"type": "string", "maxLength": 256}),
			param("id", "精确匹配配置项编号", map[string]any{"type": "string", "maxLength": 128}),
			param("labelId", "精确匹配标签编号，default 表示默认分组", map[string]any{"type": "string", "maxLength": maxConfigItemLabelIDLen}),
			param("key", "精确匹配键名，可重复传入，区分大小写", map[string]any{"type": "array", "maxItems": httpx.MaxPageSize, "items": map[string]any{"type": "string", "minLength": 1, "maxLength": maxConfigItemKeyLen}}),
		}},
		items + "/{id}/history": {QueryParameters: []map[string]any{
			param("limit", "每页修订条数", map[string]any{"type": "integer", "minimum": 1, "maximum": httpx.MaxPageSize, "default": httpx.DefaultPageSize}),
			param("before", "只返回小于该修订号的记录", map[string]any{"type": "string", "pattern": "^[1-9][0-9]{0,9}$"}),
		}},
	}})
}

// $1 is the application and $2 is the environment. Reads, counts and
// the row lock used to merge edits must use the same ownership rules.
const configItemScope = `(i.payload->>'appId'=$1 OR (
   coalesce(i.payload->>'appId','')='' AND NOT (i.payload ? 'secretEncB64')
   AND EXISTS (SELECT 1 FROM config_labels l WHERE l.id=i.payload->>'confId' AND l.payload->>'appId'=$1)))
 AND coalesce(nullif(i.payload->>'appid',''),$1)=$1
 AND coalesce(i.payload->>'envId',$2)=$2 AND coalesce(i.payload->>'environmentId',$2)=$2
 AND coalesce(i.payload->>'projectId',$2)=$2
 AND coalesce(i.payload->>'id',i.id)=i.id AND coalesce(i.payload->>'paramsId',i.id)=i.id
 AND NOT EXISTS (SELECT 1 FROM config_labels l
   WHERE l.id IN (i.payload->>'confId',i.payload->>'labelId')
   AND (l.payload->>'appId' IS DISTINCT FROM $1
     OR coalesce(nullif(l.payload->>'appid',''),$1)<>$1
     OR coalesce(nullif(l.payload->>'envId',''),$2)<>$2
     OR coalesce(nullif(l.payload->>'environmentId',''),$2)<>$2
     OR coalesce(nullif(l.payload->>'projectId',''),$2)<>$2))`

const configBucket = `coalesce(
   nullif(CASE WHEN jsonb_typeof(i.payload->'labelId')='string' THEN btrim(i.payload->>'labelId') ELSE '' END,''),
   nullif(CASE WHEN jsonb_typeof(i.payload->'confId')='string' THEN btrim(i.payload->>'confId') ELSE '' END,''),
   'default'
 )`

const configLabelScope = `l.payload->>'appId'=$1
 AND coalesce(nullif(l.payload->>'appid',''),$1)=$1
 AND coalesce(nullif(l.payload->>'envId',''),$2)=$2
 AND coalesce(nullif(l.payload->>'environmentId',''),$2)=$2
 AND coalesce(nullif(l.payload->>'projectId',''),$2)=$2`

// Read a narrow projection for the whole sidebar. Counts include all pages
// and are independent of the keyword and group selected on the right.
const configLabelName = `coalesce(nullif(l.payload->>'labelName',''),nullif(l.payload->>'name',''),l.id,'')`

const configLabelIndex = `WITH counts AS (
 SELECT ` + configBucket + ` AS bucket, count(*) AS n
 FROM config_items i WHERE ` + configItemScope + ` GROUP BY 1
), totals AS (
 SELECT coalesce(sum(n),0) AS total, coalesce(sum(n) FILTER (WHERE bucket='default'),0) AS defaults FROM counts
)
SELECT t.total, t.defaults, l.id, ` + configLabelName + `,
 coalesce(l.payload->>'description',l.payload->>'attribute',''), coalesce(c.n,0)
FROM totals t LEFT JOIN config_labels l
 ON ` + configLabelScope + `
LEFT JOIN counts c ON c.bucket=l.id ORDER BY l.sequence DESC,l.id`

func (a V1API) handleListLabels(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	env := r.PathValue("environment")
	db, app, err := a.OpenEnvDB(r.Context(), env)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	rows, err := db.QueryContext(r.Context(), configLabelIndex, app, env)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	result := ConfigLabelListResponse{Items: []ConfigLabelSummary{}}
	for rows.Next() {
		var label ConfigLabelSummary
		var id sql.NullString
		if err := rows.Scan(&result.ItemCount, &result.DefaultCount, &id, &label.Name, &label.Description, &label.Count); err != nil {
			httpx.InternalError(w, err)
			return
		}
		if id.Valid {
			label.ID = id.String
			result.Items = append(result.Items, label)
		}
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	result.Total = len(result.Items)
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, result)
}

// Materialize only identities, not values. The page, its total (even past
// the last page) and the displayed revisions share one PostgreSQL snapshot.
const configPage = `WITH matches AS (
 SELECT i.id,i.sequence FROM config_items i
 WHERE ` + configItemScope + `
 AND ($3='' OR i.id=$3)
 AND ($4='' OR ` + configBucket + `=$4)
 AND ($5='' OR strpos(lower(i.payload->>'key'),lower($5))>0
            OR strpos(lower(i.payload->>'description'),lower($5))>0)
 AND ($6::text[] IS NULL OR i.payload->>'key'=ANY($6))
), page AS (
 SELECT id,sequence FROM matches ORDER BY sequence DESC,id LIMIT $7 OFFSET $8
)
SELECT t.n,i.id,i.payload,
 coalesce((SELECT max(h.revision) FROM config_item_histories h WHERE h.environment_id=$2 AND h.conf_id=i.id),0)
FROM (SELECT count(*) AS n FROM matches) t
LEFT JOIN page p ON true LEFT JOIN config_items i ON i.id=p.id
ORDER BY p.sequence DESC,p.id`

func validListText(s string, limit int) bool {
	return isValidConfigItemPGText(s) && !hasConfigItemControlChars(s) && utf8.RuneCountInString(s) <= limit
}

func (a V1API) handleListItems(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	params, ok := httpx.ReadPageParams(w, r, httpx.DefaultPageSize, httpx.MaxPageSize)
	if !ok {
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	id, label, keys := strings.TrimSpace(q.Get("id")), strings.TrimSpace(q.Get("labelId")), q["key"]
	if err != nil || !validListText(params.Query, 256) || !validListText(id, 128) || !validListText(label, maxConfigItemLabelIDLen) || len(keys) > httpx.MaxPageSize {
		httpx.Fail(w, http.StatusBadRequest, "配置查询条件无效")
		return
	}
	for _, key := range keys {
		if strings.TrimSpace(key) == "" || !validListText(key, maxConfigItemKeyLen) {
			httpx.Fail(w, http.StatusBadRequest, "配置键无效")
			return
		}
	}
	env := r.PathValue("environment")
	db, app, err := a.OpenEnvDB(r.Context(), env)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	rows, err := db.QueryContext(r.Context(), configPage, app, env, id, label, params.Query, pq.Array(keys), params.PageSize, params.Offset())
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	result := ConfigItemListResponse{Items: []ConfigCenterItem{}, Page: params.Page, PageSize: params.PageSize}
	for rows.Next() {
		var itemID sql.NullString
		var raw []byte
		var revision int
		if err := rows.Scan(&result.Total, &itemID, &raw, &revision); err != nil {
			httpx.InternalError(w, err)
			return
		}
		if !itemID.Valid {
			continue
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			httpx.InternalError(w, err)
			return
		}
		result.Items = append(result.Items, ConfigCenterItem{ConfigItemWriteResponse: sanitizeConfigItem(itemID.String, doc), Revision: revision})
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, result)
}

// Keep only the documented fields. The source document can contain
// internal metadata or encrypted material, including for historical rows.
func sanitizeConfigItem(id string, doc map[string]any) ConfigItemWriteResponse {
	text := func(k string) string { s, _ := doc[k].(string); return s }
	label := strings.TrimSpace(text("labelId"))
	if label == "" {
		label = strings.TrimSpace(text("confId"))
	}
	if label == "" {
		label = "default"
	}
	item := ConfigItemWriteResponse{
		ID: id, ParamsID: id, LabelID: label, ConfID: label, Key: text("key"), Name: text("name"), Type: text("type"), Description: text("description"),
		AppID: text("appId"), UpdatedBy: text("updatedBy"), UpdatedAt: text("updatedAt"),
		Sensitive: isSensitiveConfigDoc(doc),
	}
	if item.Sensitive {
		item.HasValue = hasNonEmptyJSONField(doc, "secretEncB64") || hasNonEmptyJSONField(doc, "secretValue") || hasNonEmptyJSONField(doc, "value")
	} else {
		item.Value = text("value")
		item.HasValue = item.Value != ""
	}
	return item
}
