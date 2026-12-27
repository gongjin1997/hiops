package configcenter

import (
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"hiops/internal/httpx"
)

// Keep the grouping in the immutable snapshot. A later label deletion must
// not require a lookup against the live label list to explain an old edit.
type ConfigItemRevisionBody struct {
	LabelID     string `json:"labelId" label:"当时的标签编号" required:"true"`
	LabelName   string `json:"labelName" label:"当时的标签名称，默认组为空" required:"true"`
	Key         string `json:"key" label:"配置键" required:"true"`
	Name        string `json:"name" label:"配置项名称" required:"true"`
	Type        string `json:"type" label:"配置类型" required:"true"`
	Description string `json:"description" label:"说明" required:"true"`
	Sensitive   bool   `json:"sensitive" label:"是否已脱敏" required:"true"`
	Value       string `json:"value" label:"普通值或敏感项设置状态" required:"true"`
}

type ConfigItemRevision struct {
	Revision  int                    `json:"revision" label:"修订号" required:"true"`
	Body      ConfigItemRevisionBody `json:"body" label:"修订内容" required:"true"`
	Actor     string                 `json:"actor" label:"操作人编号" required:"true"`
	CreatedAt time.Time              `json:"createdAt" label:"修订时间" required:"true"`
}

type ConfigItemHistoryPage struct {
	Items      []ConfigItemRevision `json:"items" label:"当前页修订" required:"true"`
	NextCursor string               `json:"nextCursor,omitempty" label:"下一页 before 参数"`
}

func historyValue(value string, sensitive, set bool) string {
	if !sensitive {
		return value
	}
	if set {
		return "已设置"
	}
	return "未设置"
}

func (item ConfigItemWriteResponse) historyBody(labelName string) string {
	raw, _ := json.Marshal(ConfigItemRevisionBody{
		LabelID: item.LabelID, LabelName: labelName, Key: item.Key, Name: item.Name, Type: item.Type,
		Description: item.Description, Sensitive: item.Sensitive,
		Value: historyValue(item.Value, item.Sensitive, item.HasValue),
	})
	return string(raw)
}

func revisionBody(body map[string]any, forceSensitive bool) ConfigItemRevisionBody {
	text := func(k string) string { s, _ := body[k].(string); return s }
	sensitive := forceSensitive || isSensitiveConfigDoc(body)
	set := hasNonEmptyJSONField(body, "secretEncB64") || hasNonEmptyJSONField(body, "secretValue") ||
		(hasNonEmptyJSONField(body, "value") && text("value") != "未设置")
	return ConfigItemRevisionBody{
		LabelID: text("labelId"), LabelName: text("labelName"), Key: text("key"), Name: text("name"), Type: text("type"),
		Description: text("description"), Sensitive: sensitive, Value: historyValue(text("value"), sensitive, set),
	}
}

func historyParams(w http.ResponseWriter, r *http.Request) (int64, int, bool) {
	invalid := func(field string) (int64, int, bool) {
		httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, "修订查询参数无效", map[string]any{"field": field})
		return 0, 0, false
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return invalid("query")
	}
	for k, vs := range q {
		if k != "limit" && k != "before" {
			return invalid("query")
		}
		if len(vs) != 1 || vs[0] == "" {
			return invalid(k)
		}
	}
	params, ok := httpx.ReadCursorParams(w, r, httpx.DefaultPageSize, httpx.MaxPageSize)
	if !ok {
		return 0, 0, false
	}
	before := int64(math.MaxInt32) + 1
	if q.Has("before") {
		before, err = strconv.ParseInt(params.Before, 10, 32)
		if err != nil || before < 1 || strconv.FormatInt(before, 10) != q.Get("before") {
			return invalid("before")
		}
	}
	return before, params.Limit, true
}

// The current item and its past revisions must come from one snapshot. Read
// the parent once per page, including when starting midway through history.
// Missing or unreadable parents never imply that a historical value is public.
const configHistoryPage = `SELECT revision,body,actor,created_at,
 CASE WHEN row_number() OVER (ORDER BY revision DESC)=1 THEN
  (SELECT i.payload FROM config_items i WHERE i.id=$3 AND ` + configItemScope + `)
 END
FROM (
 SELECT revision,body,actor,created_at FROM config_item_histories
 WHERE environment_id=$2 AND conf_id=$3 AND revision<$4::bigint
 ORDER BY revision DESC LIMIT $5
) h ORDER BY revision DESC`

func (a V1API) handleListItemHistory(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	before, limit, ok := historyParams(w, r)
	if !ok {
		return
	}
	env, id := r.PathValue("environment"), strings.TrimSpace(r.PathValue("id"))
	db, app, err := a.OpenEnvDB(r.Context(), env)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	rows, err := db.QueryContext(r.Context(), configHistoryPage, app, env, id, before, limit+1)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	result := ConfigItemHistoryPage{Items: make([]ConfigItemRevision, 0, limit)}
	currentSensitive := true
	for rows.Next() {
		if len(result.Items) == limit {
			result.NextCursor = strconv.Itoa(result.Items[limit-1].Revision)
			break
		}
		var entry ConfigItemRevision
		var raw, parent []byte
		if err := rows.Scan(&entry.Revision, &raw, &entry.Actor, &entry.CreatedAt, &parent); err != nil {
			httpx.InternalError(w, err)
			return
		}
		if len(result.Items) == 0 {
			var doc map[string]any
			if json.Unmarshal(parent, &doc) == nil && doc != nil {
				currentSensitive = isSensitiveConfigDoc(doc)
			}
		}
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			httpx.InternalError(w, err)
			return
		}
		entry.Body = revisionBody(body, currentSensitive)
		entry.CreatedAt = entry.CreatedAt.UTC()
		result.Items = append(result.Items, entry)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, result)
}
