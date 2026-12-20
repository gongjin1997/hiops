package configcenter

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"hiops/internal/audit"
	"hiops/internal/configcenter/masterdata"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/keyring"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

func init() {
	registerLabelMasterContracts()
	openapi.RegisterFragment(openapi.Fragment{
		Name: "config_center_v1",
		Schemas: map[string]any{
			"ConfigCenterItem": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":          map[string]any{"type": "string"},
					"labelId":     map[string]any{"type": "string"},
					"key":         map[string]any{"type": "string"},
					"value":       map[string]any{"type": "string"},
					"secretValue": map[string]any{"type": "string", "writeOnly": true},
					"sensitive":   map[string]any{"type": "boolean"},
					"hasValue":    map[string]any{"type": "boolean"},
					"revision":    map[string]any{"type": "integer", "minimum": 0, "description": "列表快照中的修订号。更新时可用 If-Match 携带加双引号的修订号。"},
					"description": map[string]any{"type": "string"},
				},
			},
			"MasterDataItem": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":          map[string]any{"type": "string"},
					"sourceType":  map[string]any{"type": "string"},
					"sourceName":  map[string]any{"type": "string"},
					"parentId":    map[string]any{"type": "string"},
					"code":        map[string]any{"type": "string"},
					"description": map[string]any{"type": "string"},
				},
			},
		},
	})
}

// Environment names a target within the project selected by the route.
type ConfigLabelCreateRequest struct {
	Name        string `json:"name" label:"标签名称" required:"true" minLength:"1" pattern:"\\S"`
	Environment string `json:"environment" label:"目标环境"`
	Description string `json:"description" label:"说明"`
}

type ConfigLabelCreateResponse struct {
	ConfigLabelCreateRequest
	ID              string `json:"id" label:"标签编号"`
	ConfID          string `json:"confId" label:"配置标签编号"`
	AppID           string `json:"appId" label:"应用编号"`
	LastUpdatedBy   string `json:"lastUpdatedBy" label:"更新人编号"`
	LastUpdatedDate string `json:"lastUpdatedDate" label:"更新时间"`
}

type MasterDataWriteRequest struct {
	SourceName  string `json:"sourceName" label:"基础数据名称" required:"true" minLength:"1" pattern:"\\S"`
	SourceType  string `json:"sourceType" label:"基础数据类型" required:"true" minLength:"1" pattern:"\\S"`
	ParentID    string `json:"parentId" label:"上级节点编号"`
	Code        string `json:"code" label:"编码"`
	Description string `json:"description" label:"说明"`
}

type MasterDataWriteResponse struct {
	MasterDataWriteRequest
	ID             string `json:"id" label:"节点编号"`
	SourceID       string `json:"sourceId" label:"基础数据编号"`
	SourceParentID string `json:"sourceParentId" label:"上级基础数据编号"`
	AppID          string `json:"appId" label:"应用编号"`
	UpdatedBy      string `json:"updatedBy" label:"更新人编号"`
	CreateDate     string `json:"createDate" label:"写入时间"`
}

// Reflect once so POST and PUT share the same component names and the
// existing read model stays independent of the actual write response.
func registerLabelMasterContracts() {
	schemas := map[string]any{}
	for _, req := range []any{ConfigLabelCreateRequest{}, MasterDataWriteRequest{}} {
		openapi.ReflectSchema(req, schemas)
	}
	// A fresh request decodes null into the zero string. Limit this union
	// to optional inputs: the stored document and response contain strings.
	optionalText := func(model, description string, names ...string) {
		schema := schemas[model].(map[string]any)
		schema["additionalProperties"] = false
		properties := schema["properties"].(map[string]any)
		for _, name := range names {
			field := properties[name].(map[string]any)
			field["type"] = []string{"string", "null"}
			field["description"] = description
		}
	}
	const emptyText = "省略、传入 null 或空字符串时均保存为空字符串。"
	optionalText("ConfigLabelCreateRequest", emptyText, "environment", "description")
	optionalText("MasterDataWriteRequest", emptyText+"PUT 更新时这三种输入都会清空原值。", "parentId", "code", "description")
	openapi.ReflectSchema(ConfigLabelCreateResponse{}, schemas)
	openapi.ReflectSchema(MasterDataWriteResponse{}, schemas)
	for name, date := range map[string]string{"ConfigLabelCreateResponse": "lastUpdatedDate", "MasterDataWriteResponse": "createDate"} {
		model := schemas[name].(map[string]any)
		fields := model["properties"].(map[string]any)
		model["required"] = slices.Sorted(maps.Keys(fields))
		fields[date].(map[string]any)["format"] = "date-time"
	}
	const base = "/environments/{project}"
	openapi.RegisterFragment(openapi.Fragment{
		Name:    "config_label_master_writes",
		Schemas: schemas,
		Operations: map[string]openapi.OperationOverride{
			"POST " + base + "/config-center/labels": {RequestSchema: "ConfigLabelCreateRequest", ResponseSchema: "ConfigLabelCreateResponse", SuccessStatus: "201"},
			"POST " + base + "/master-data":          {RequestSchema: "MasterDataWriteRequest", ResponseSchema: "MasterDataWriteResponse", SuccessStatus: "201"},
			"PUT " + base + "/master-data/{id}":      {RequestSchema: "MasterDataWriteRequest", ResponseSchema: "MasterDataWriteResponse"},
		},
	})
}

// Preserve existing trimming and free-form types. Reject invalid PostgreSQL
// text before it reaches the JSONB write, without reflecting user values.
func labelMasterField(fe *httpx.FieldErrors, field, label, value string, required bool) string {
	value = strings.TrimSpace(value)
	if required && value == "" {
		fe.Add(field, label+"必填")
	} else if !isValidConfigItemPGText(value) {
		fe.Add(field, label+"包含无效字符")
	}
	return value
}

// V1API exposes canonical /api/v1/environments/{project}/config-center/* and /master-data* (P5-08).
type V1API struct {
	ControlDB         *sql.DB
	CredentialKey     string
	Routes            *httpx.RouteRegistry
	LegacyAPIV1Prefix string
	ProjectAuth       func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool)
	OpenEnvDB         func(context.Context, string) (*sql.DB, string, error)
}

// RegisterRoutes mounts Config Center (labels, items, history, secret reveal) and Master Data on /api/v1.
func (a V1API) RegisterRoutes(m *http.ServeMux) {
	if a.Routes == nil {
		return
	}
	p := "/environments/{project}"
	register := func(method, sub, permission, summary string, h http.HandlerFunc, request, response any) {
		httpx.RegisterAPI(m, a.Routes, a.LegacyAPIV1Prefix, httpx.RouteSpec{
			Method:     method,
			Pattern:    p + sub,
			Permission: permission,
			Scope:      httpx.ScopeEnvironment,
			EnvParam:   "project",
			Tag:        "config",
			Summary:    summary,
			Request:    request, NoRequestBody: sub == "/config-center/items/{id}/reveal",
			Response: response,
		}, h)
	}
	reg := func(method, sub, permission, summary string, h http.HandlerFunc) {
		register(method, sub, permission, summary, h, nil, nil)
	}
	// Config Center labels
	reg(http.MethodGet, "/config-center/labels", perm.PermConfigItemRead, "查询配置中心标签分组", a.handleListLabels)
	register(http.MethodPost, "/config-center/labels", perm.PermConfigItemWrite, "新建配置中心标签分组", a.handleCreateLabel, ConfigLabelCreateRequest{}, ConfigLabelCreateResponse{})
	reg(http.MethodDelete, "/config-center/labels/{id}", perm.PermConfigItemWrite, "删除配置中心标签分组", a.handleDeleteLabel)

	// Config Center items, history & encrypted reveal
	reg(http.MethodGet, "/config-center/items", perm.PermConfigItemRead, "查询配置中心配置项（密文自动脱敏）", a.handleListItems)
	register(http.MethodPost, "/config-center/items", perm.PermConfigItemWrite, "新建配置项并写入不可变版本历史", a.handleUpsertItem, ConfigItemCreateRequest{}, ConfigItemWriteResponse{})
	register(http.MethodPut, "/config-center/items/{id}", perm.PermConfigItemWrite, "更新配置项并写入不可变版本历史（可用 If-Match 指定带双引号的修订号，过期返回 409）", a.handleUpsertItem, ConfigItemUpdateRequest{}, ConfigItemWriteResponse{})
	reg(http.MethodDelete, "/config-center/items/{id}", perm.PermConfigItemWrite, "删除配置项", a.handleDeleteItem)
	reg(http.MethodGet, "/config-center/items/{id}/history", perm.PermConfigItemRead, "查询配置项历史修订记录", a.handleListItemHistory)
	reg(http.MethodPost, "/config-center/items/{id}/reveal", perm.PermConfigItemReveal, "按权限解密查看单个敏感配置项明文并写审计", a.handleRevealItem)
	a.registerCandidateRoutes(m)

	// Master Data (single source: config_master_data)
	reg(http.MethodGet, "/master-data", perm.PermConfigItemRead, "查询环境基础数据（企业/区域/安全域）", func(w http.ResponseWriter, r *http.Request) {
		masterdata.ServePaged(w, r, a.ProjectAuth, a.OpenEnvDB)
	})
	register(http.MethodPost, "/master-data", perm.PermConfigMasterdataWrite, "新建基础数据节点", a.handleUpsertMasterData, MasterDataWriteRequest{}, MasterDataWriteResponse{})
	register(http.MethodPut, "/master-data/{id}", perm.PermConfigMasterdataWrite, "更新基础数据节点", a.handleUpsertMasterData, MasterDataWriteRequest{}, MasterDataWriteResponse{})
	reg(http.MethodDelete, "/master-data/{id}", perm.PermConfigMasterdataWrite, "删除基础数据节点", func(w http.ResponseWriter, r *http.Request) {
		masterdata.ServeDelete(w, r, masterdata.DeleteDeps{
			ControlDB:   a.ControlDB,
			ProjectAuth: a.ProjectAuth,
			OpenEnvDB:   a.OpenEnvDB,
			RecordAudit: a.recordAudit,
		})
	})
}

func (a V1API) recordAudit(ctx context.Context, envID string, actor httpx.Actor, action, resourceID string, detail map[string]any) {
	if a.ControlDB == nil {
		return
	}
	tx, err := a.ControlDB.BeginTx(ctx, nil)
	if err != nil {
		return
	}
	defer tx.Rollback()
	_ = audit.RecordEnv(ctx, tx, audit.Event{
		ProjectID:    envID,
		ActorType:    actor.SubjectType,
		ActorID:      actor.ID,
		ActorName:    actor.Username,
		Action:       action,
		ResourceType: "config",
		ResourceID:   resourceID,
		Outcome:      "success",
		Detail:       detail,
	})
	_ = tx.Commit()
}

func (a V1API) handleListLabels(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envDB, _, err := a.OpenEnvDB(r.Context(), r.PathValue("project"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	rows, err := envDB.QueryContext(r.Context(), `SELECT id, payload FROM config_labels ORDER BY sequence DESC LIMIT 200`)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			httpx.InternalError(w, err)
			return
		}
		var doc map[string]any
		_ = json.Unmarshal(raw, &doc)
		if doc == nil {
			doc = map[string]any{}
		}
		doc["id"] = id
		items = append(items, doc)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

func (a V1API) handleCreateLabel(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	envID := r.PathValue("project")
	envDB, appID, err := a.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	var in ConfigLabelCreateRequest
	if !httpx.DecodeLimit(w, r, &in, 32<<10) {
		return
	}
	var fe httpx.FieldErrors
	in.Name = labelMasterField(&fe, "name", "配置标签名称", in.Name, true)
	in.Environment = labelMasterField(&fe, "environment", "目标环境", in.Environment, false)
	in.Description = labelMasterField(&fe, "description", "说明", in.Description, false)
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	id := store.UID()
	payload := ConfigLabelCreateResponse{
		ConfigLabelCreateRequest: in, ID: id, ConfID: id, AppID: appID,
		LastUpdatedBy: actor.ID, LastUpdatedDate: time.Now().UTC().Format(time.RFC3339),
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if _, err := envDB.ExecContext(r.Context(), `INSERT INTO config_labels(id, payload) VALUES($1, $2::jsonb)`, id, string(raw)); err != nil {
		httpx.InternalError(w, err)
		return
	}
	a.recordAudit(r.Context(), envID, actor, "config.label.create", id, map[string]any{"name": in.Name})
	httpx.WriteJSON(w, http.StatusCreated, payload)
}

func (a V1API) handleDeleteLabel(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	envID, id := r.PathValue("project"), strings.TrimSpace(r.PathValue("id"))
	envDB, appID, err := a.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	res, err := envDB.ExecContext(r.Context(), `DELETE FROM config_labels WHERE id=$1
 AND coalesce(nullif(payload->>'appId',''),$2)=$2
 AND coalesce(nullif(payload->>'appid',''),$2)=$2
 AND coalesce(nullif(payload->>'envId',''),$3)=$3
 AND coalesce(nullif(payload->>'environmentId',''),$3)=$3
 AND coalesce(nullif(payload->>'projectId',''),$3)=$3`, id, appID, envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		httpx.Fail(w, http.StatusNotFound, "配置标签不存在")
		return
	}
	a.recordAudit(r.Context(), envID, actor, "config.label.delete", id, nil)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func isLegacyPasswordType(raw any) bool {
	s, ok := raw.(string)
	return ok && strings.EqualFold(strings.TrimSpace(s), "pwd")
}

func hasNonEmptyJSONField(doc map[string]any, key string) bool {
	raw, exists := doc[key]
	if !exists || raw == nil {
		return false
	}
	if s, ok := raw.(string); ok {
		return s != ""
	}
	return true
}

func isSensitiveConfigDoc(doc map[string]any) bool {
	if doc == nil {
		return false
	}
	if raw, exists := doc["sensitive"]; exists {
		b, ok := raw.(bool)
		if !ok || b {
			return true
		}
	}
	if isLegacyPasswordType(doc["type"]) {
		return true
	}
	if hasNonEmptyJSONField(doc, "secretEncB64") {
		return true
	}
	if hasNonEmptyJSONField(doc, "secretValue") {
		return true
	}
	return false
}

func sanitizeConfigItem(id string, doc map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range doc {
		if k == "secretEncB64" || k == "secretValue" {
			continue
		}
		if k == "type" {
			if _, ok := v.(string); !ok {
				continue
			}
		}
		out[k] = v
	}
	out["id"] = id
	if lbl, ok := out["labelId"].(string); !ok || strings.TrimSpace(lbl) == "" {
		if conf, ok := doc["confId"].(string); ok && strings.TrimSpace(conf) != "" {
			out["labelId"] = strings.TrimSpace(conf)
		}
	}
	if isSensitiveConfigDoc(doc) {
		out["sensitive"] = true
		out["value"] = ""
		out["hasValue"] = hasNonEmptyJSONField(doc, "secretEncB64") ||
			hasNonEmptyJSONField(doc, "secretValue") ||
			hasNonEmptyJSONField(doc, "value")
	} else {
		v, _ := doc["value"].(string)
		out["hasValue"] = v != ""
	}
	return out
}

func sanitizeConfigItemHistoryBody(body map[string]any, forceSensitive bool) map[string]any {
	if body == nil {
		return nil
	}
	out := make(map[string]any, len(body))
	for k, v := range body {
		if k == "secretEncB64" || k == "secretValue" {
			continue
		}
		if k == "type" {
			if _, ok := v.(string); !ok {
				continue
			}
		}
		out[k] = v
	}
	if forceSensitive || isSensitiveConfigDoc(body) {
		out["sensitive"] = true
		val, _ := body["value"].(string)
		hasVal := hasNonEmptyJSONField(body, "secretEncB64") ||
			hasNonEmptyJSONField(body, "secretValue") ||
			(hasNonEmptyJSONField(body, "value") && val != "未设置")
		if hasVal {
			out["value"] = "已设置"
		} else {
			out["value"] = "未设置"
		}
	}
	return out
}

func (a V1API) handleListItems(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envDB, _, err := a.OpenEnvDB(r.Context(), r.PathValue("project"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	labelID := strings.TrimSpace(r.URL.Query().Get("labelId"))
	rows, err := envDB.QueryContext(r.Context(), `SELECT i.id, i.payload,
 coalesce((SELECT max(h.revision) FROM config_item_histories h
 WHERE h.project_id=$2 AND h.conf_id=i.id),0)
 FROM config_items i
WHERE ($1='' OR payload->>'confId'=$1 OR payload->>'labelId'=$1)
ORDER BY sequence DESC LIMIT 200`, labelID, r.PathValue("project"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var id string
		var raw []byte
		var revision int
		if err := rows.Scan(&id, &raw, &revision); err != nil {
			httpx.InternalError(w, err)
			return
		}
		var doc map[string]any
		_ = json.Unmarshal(raw, &doc)
		if doc == nil {
			doc = map[string]any{}
		}
		item := sanitizeConfigItem(id, doc)
		item["revision"] = revision
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

const (
	maxConfigItemKeyLen     = 256
	maxConfigItemNameLen    = 256
	maxConfigItemLabelIDLen = 128
)

type lockedConfigItem struct {
	sensitive           bool
	invalidSensitive    bool
	invalidSealedSecret bool
	hasSealedSecret     bool
	hasLegacySecret     bool
	hasPlainValue       bool
	labelID             string
	key                 string
	name                string
	hasType             bool
	typeKind            string
	typeStr             string
}

func isValidConfigItemPGText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

func hasConfigItemControlChars(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func normalizeConfigItemType(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "string":
		return "string", true
	case "json":
		return "json", true
	case "hosts":
		return "hosts", true
	case "pwd":
		return "pwd", true
	default:
		return "", false
	}
}

func isOrdinaryConfigItemType(t string) bool {
	return t == "string" || t == "json" || t == "hosts"
}

// Lock the authorized row before merging a blank edit or numbering history.
// Legacy ordinary parameters may be owned through their label. A stored
// sensitive value always requires the item's own application binding.
func lockConfigItem(ctx context.Context, tx *sql.Tx, id, appID, envID string) (lockedConfigItem, error) {
	var cur lockedConfigItem
	err := tx.QueryRowContext(ctx, `SELECT
 coalesce(i.payload->'sensitive'='true'::jsonb,false),
 coalesce(i.payload ? 'sensitive' AND jsonb_typeof(i.payload->'sensitive')<>'boolean',false),
 coalesce(i.payload ? 'secretEncB64' AND jsonb_typeof(i.payload->'secretEncB64') NOT IN ('string','null'),false),
 coalesce(jsonb_typeof(i.payload->'secretEncB64')='string' AND i.payload->>'secretEncB64'<>'',false),
 coalesce(i.payload ? 'secretValue' AND jsonb_typeof(i.payload->'secretValue')<>'null' AND NOT (jsonb_typeof(i.payload->'secretValue')='string' AND i.payload->>'secretValue'=''),false),
 coalesce(i.payload ? 'value' AND jsonb_typeof(i.payload->'value')<>'null' AND NOT (jsonb_typeof(i.payload->'value')='string' AND i.payload->>'value'=''),false),
 coalesce(
   nullif(CASE WHEN jsonb_typeof(i.payload->'labelId')='string' THEN btrim(i.payload->>'labelId') ELSE '' END,''),
   nullif(CASE WHEN jsonb_typeof(i.payload->'confId')='string' THEN btrim(i.payload->>'confId') ELSE '' END,''),
   ''
 ),
 CASE WHEN jsonb_typeof(i.payload->'key')='string' THEN btrim(i.payload->>'key') ELSE '' END,
 CASE WHEN jsonb_typeof(i.payload->'name')='string' THEN btrim(i.payload->>'name') ELSE '' END,
 coalesce(i.payload ? 'type',false),
 coalesce(jsonb_typeof(i.payload->'type'),''),
 CASE WHEN jsonb_typeof(i.payload->'type')='string' THEN i.payload->>'type' ELSE '' END
 FROM config_items i WHERE i.id=$1
 AND (i.payload->>'appId'=$2 OR (
   coalesce(i.payload->>'appId','')='' AND NOT (i.payload ? 'secretEncB64')
   AND EXISTS (SELECT 1 FROM config_labels l WHERE l.id=i.payload->>'confId' AND l.payload->>'appId'=$2)))
 AND coalesce(i.payload->>'envId',$3)=$3 AND coalesce(i.payload->>'environmentId',$3)=$3
 AND coalesce(i.payload->>'projectId',$3)=$3
 AND coalesce(i.payload->>'id',$1)=$1 AND coalesce(i.payload->>'paramsId',$1)=$1
 AND NOT EXISTS (SELECT 1 FROM config_labels l
   WHERE l.id IN (i.payload->>'confId',i.payload->>'labelId')
   AND (l.payload->>'appId' IS DISTINCT FROM $2
     OR coalesce(nullif(l.payload->>'envId',''),$3)<>$3
     OR coalesce(nullif(l.payload->>'environmentId',''),$3)<>$3
     OR coalesce(nullif(l.payload->>'projectId',''),$3)<>$3))
 FOR UPDATE OF i`, id, appID, envID).Scan(
		&cur.sensitive,
		&cur.invalidSensitive,
		&cur.invalidSealedSecret,
		&cur.hasSealedSecret,
		&cur.hasLegacySecret,
		&cur.hasPlainValue,
		&cur.labelID,
		&cur.key,
		&cur.name,
		&cur.hasType,
		&cur.typeKind,
		&cur.typeStr,
	)
	return cur, err
}

func itemWriteError(w http.ResponseWriter, err error) {
	var sqlErr interface{ SQLState() string }
	switch {
	case errors.Is(err, sql.ErrNoRows):
		httpx.Fail(w, http.StatusNotFound, "配置项不存在")
	case errors.As(err, &sqlErr) && sqlErr.SQLState() == "40001":
		httpx.Fail(w, http.StatusConflict, "配置项已被修改，请刷新后重试")
	default:
		httpx.InternalError(w, err)
	}
}

// The two requests share one wire representation. Their defaults differ when
// sensitive or metadata are absent on an update.
type configItemWriteInput struct {
	LabelID     *string `json:"labelId" label:"标签编号" desc:"首尾去空白后最多 128 个字符。空字符串选择默认标签，省略或 null 时创建用默认标签，更新保留原标签。"`
	Key         string  `json:"key" label:"配置项键名" required:"true" minLength:"1" pattern:"\\S" desc:"必填，首尾去空白后最多 256 个字符。"`
	Name        *string `json:"name" label:"配置项名称" minLength:"1" pattern:"\\S" desc:"传入时首尾去空白后为 1 至 256 个字符。省略或 null 时保留原自定义名称，否则跟随键名。"`
	Type        *string `json:"type" label:"配置项类型" desc:"忽略大小写及首尾空白。普通项支持 string、json、hosts，敏感项支持 pwd。省略或 null 时创建使用对应默认类型，更新按原元数据和敏感状态确定。"`
	Value       string  `json:"value" label:"配置项值" desc:"普通项省略或 null 时写入空字符串。敏感项在敏感值为空时兼容从此字段取值，不回传原值。"`
	SecretValue string  `json:"secretValue" label:"敏感配置项值" writeOnly:"true" desc:"仅用于敏感项。省略或 null 按空字符串处理。更新仍为敏感项且两个值均为空时保留原值。"`
	Sensitive   *bool   `json:"sensitive" label:"是否敏感" desc:"创建时省略或 null 按普通项处理，更新时保留原敏感状态。"`
	Description string  `json:"description" label:"说明" desc:"首尾去空白，省略或 null 时保存为空字符串。"`
}

type ConfigItemCreateRequest configItemWriteInput
type ConfigItemUpdateRequest configItemWriteInput

// Only the sanitized write projection is returned. The type may be an
// existing legacy string, so the input type restrictions do not apply here.
type ConfigItemWriteResponse struct {
	ID          string `json:"id" label:"配置项编号"`
	ParamsID    string `json:"paramsId" label:"参数编号"`
	LabelID     string `json:"labelId" label:"标签编号"`
	ConfID      string `json:"confId" label:"配置标签编号"`
	Key         string `json:"key" label:"配置项键名"`
	Name        string `json:"name" label:"配置项名称"`
	Type        string `json:"type" label:"配置项类型"`
	Sensitive   bool   `json:"sensitive" label:"是否敏感"`
	Value       string `json:"value" label:"配置项值" desc:"敏感项固定返回空字符串。"`
	HasValue    bool   `json:"hasValue" label:"是否已设置"`
	Description string `json:"description" label:"说明"`
	AppID       string `json:"appId" label:"应用编号"`
	UpdatedBy   string `json:"updatedBy" label:"更新人编号"`
	UpdatedAt   string `json:"updatedAt" label:"更新时间"`
}

func init() {
	schemas := map[string]any{}
	for _, model := range []any{ConfigItemCreateRequest{}, ConfigItemUpdateRequest{}, ConfigItemWriteResponse{}} {
		openapi.ReflectSchema(model, schemas)
	}
	describeConfigItemInput(schemas["ConfigItemCreateRequest"].(map[string]any), true)
	describeConfigItemInput(schemas["ConfigItemUpdateRequest"].(map[string]any), false)
	response := schemas["ConfigItemWriteResponse"].(map[string]any)
	fields := response["properties"].(map[string]any)
	response["required"] = slices.Sorted(maps.Keys(fields))
	response["additionalProperties"] = false
	response["if"] = configItemSensitivity(true)
	response["then"] = map[string]any{"properties": map[string]any{"value": map[string]any{"const": ""}}}
	fields["updatedAt"].(map[string]any)["format"] = "date-time"
	const base = "/environments/{project}/config-center/items"
	const result = "ConfigItemWriteResponse"
	openapi.RegisterFragment(openapi.Fragment{
		Name:    "config_item_writes",
		Schemas: schemas,
		Operations: map[string]openapi.OperationOverride{
			"POST " + base:          {RequestSchema: "ConfigItemCreateRequest", ResponseSchema: result, SuccessStatus: "201"},
			"PUT " + base + "/{id}": {RequestSchema: "ConfigItemUpdateRequest", ResponseSchema: result},
		},
	})
}

func configItemSensitivity(value bool) map[string]any {
	return map[string]any{
		"required":   []string{"sensitive"},
		"properties": map[string]any{"sensitive": map[string]any{"const": value}},
	}
}

func describeConfigItemInput(schema map[string]any, create bool) {
	schema["additionalProperties"] = false
	props := schema["properties"].(map[string]any)
	field := func(key string) map[string]any { return props[key].(map[string]any) }
	for _, name := range []string{"labelId", "name", "type", "value", "secretValue", "description", "sensitive"} {
		p := field(name)
		p["type"] = []string{p["type"].(string), "null"}
	}
	// Match forbidden characters only in strings. A bare negated pattern
	// would also exclude null under JSON Schema 2020-12.
	for _, key := range []string{"value", "secretValue", "description"} {
		field(key)["not"] = map[string]any{"type": "string", "pattern": `\u0000`}
	}
	for _, key := range []string{"key", "name", "type", "labelId"} {
		field(key)["not"] = map[string]any{"type": "string", "pattern": `[\u0000-\u001f\u007f]`}
	}
	// The handler limits the trimmed text. Padded strings at the exact
	// character limit must also pass schema validation.
	for key, maxLen := range map[string]int{"key": maxConfigItemKeyLen, "name": maxConfigItemNameLen, "labelId": maxConfigItemLabelIDLen} {
		field(key)["anyOf"] = []any{
			map[string]any{"maxLength": maxLen},
			map[string]any{"pattern": fmt.Sprintf(`^\s*(\S[\s\S]{0,%d}\s*)?$`, maxLen-1)},
		}
	}
	// The wire form accepts mixed case and whitespace before normalization.
	const ordinary = `[Ss][Tt][Rr][Ii][Nn][Gg]|[Jj][Ss][Oo][Nn]|[Hh][Oo][Ss][Tt][Ss]`
	const password = `[Pp][Ww][Dd]`
	typeRule := func(pattern string) map[string]any {
		return map[string]any{"properties": map[string]any{"type": map[string]any{"pattern": `^\s*(?:` + pattern + `)\s*$`}}}
	}
	field("type")["pattern"] = `^\s*(?:` + ordinary + "|" + password + `)\s*$`
	schema["if"] = configItemSensitivity(true)
	schema["then"] = typeRule(password)
	if create {
		field("sensitive")["default"] = false
		schema["else"] = typeRule(ordinary)
	} else {
		// With no explicit flag, only the locked row determines the type family.
		schema["else"] = map[string]any{"if": configItemSensitivity(false), "then": typeRule(ordinary)}
	}
}

func (a V1API) handleUpsertItem(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	envID := r.PathValue("project")
	envDB, appID, err := a.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	var in configItemWriteInput
	if !httpx.DecodeLimit(w, r, &in, 64<<10) {
		return
	}
	var fields httpx.FieldErrors
	if !isValidConfigItemPGText(in.Key) || hasConfigItemControlChars(in.Key) {
		fields.Add("key", "配置项键名包含无效字符")
	} else {
		in.Key = strings.TrimSpace(in.Key)
		switch {
		case in.Key == "":
			fields.Add("key", "配置项键名（key）必填")
		case utf8.RuneCountInString(in.Key) > maxConfigItemKeyLen:
			fields.Add("key", "配置项键名长度不能超过 256 个字符")
		}
	}
	var explicitName string
	hasExplicitName := in.Name != nil
	if in.Name != nil {
		rawName := *in.Name
		if !isValidConfigItemPGText(rawName) || hasConfigItemControlChars(rawName) {
			fields.Add("name", "配置项名称包含无效字符")
		} else {
			explicitName = strings.TrimSpace(rawName)
			switch {
			case explicitName == "":
				fields.Add("name", "配置项名称不能为空")
			case utf8.RuneCountInString(explicitName) > maxConfigItemNameLen:
				fields.Add("name", "配置项名称长度不能超过 256 个字符")
			}
		}
	}
	var explicitType string
	hasExplicitType := in.Type != nil
	if in.Type != nil {
		rawType := *in.Type
		if !isValidConfigItemPGText(rawType) || hasConfigItemControlChars(rawType) {
			fields.Add("type", "配置项类型包含无效字符")
		} else if norm, ok := normalizeConfigItemType(rawType); !ok {
			fields.Add("type", "配置项类型仅支持 string、json、hosts（敏感项仅支持 pwd）")
		} else {
			explicitType = norm
		}
	}
	if in.LabelID != nil {
		rawLabel := *in.LabelID
		if !isValidConfigItemPGText(rawLabel) || hasConfigItemControlChars(rawLabel) {
			fields.Add("labelId", "配置标签标识包含无效字符")
		} else if utf8.RuneCountInString(strings.TrimSpace(rawLabel)) > maxConfigItemLabelIDLen {
			fields.Add("labelId", "配置标签标识长度不能超过 128 个字符")
		}
	}
	if !isValidConfigItemPGText(in.Description) {
		fields.Add("description", "配置项说明包含无效字符")
	}
	if !isValidConfigItemPGText(in.Value) {
		fields.Add("value", "配置项值包含无效字符")
	}
	if !isValidConfigItemPGText(in.SecretValue) {
		fields.Add("secretValue", "敏感配置项值包含无效字符")
	}
	if hasExplicitType && explicitType != "" && (r.Method == http.MethodPost || in.Sensitive != nil) {
		knownSensitive := in.Sensitive != nil && *in.Sensitive
		if knownSensitive && explicitType != "pwd" {
			fields.Add("type", "敏感配置项类型仅支持 pwd 或省略")
		} else if !knownSensitive && !isOrdinaryConfigItemType(explicitType) {
			fields.Add("type", "普通配置项类型仅支持 string、json、hosts")
		}
	}
	if fields.Any() {
		httpx.FailFields(w, fields.List())
		return
	}
	// A blank sensitive edit must see the latest committed replacement.
	// Reject an overlapping replacement if the row changes while it waits.
	blank := in.SecretValue == "" && in.Value == ""
	opts := &sql.TxOptions{Isolation: sql.LevelReadCommitted}
	if r.Method == http.MethodPut && (!blank || (in.Sensitive != nil && !*in.Sensitive)) {
		opts.Isolation = sql.LevelRepeatableRead
	}
	tx, err := envDB.BeginTx(r.Context(), opts)
	if err != nil {
		itemWriteError(w, err)
		return
	}
	defer tx.Rollback()

	id := strings.TrimSpace(r.PathValue("id"))
	status := http.StatusOK
	var existing lockedConfigItem
	if r.Method == http.MethodPost {
		id = store.UID()
		status = http.StatusCreated
	} else {
		existing, err = lockConfigItem(r.Context(), tx, id, appID, envID)
		if err != nil {
			itemWriteError(w, err)
			return
		}
	}
	// 和列表取同一修订号。先锁目标行再核对，避免预览或冲突重读后发生的写入被旧稿覆盖。
	var nextRev int
	if err := tx.QueryRowContext(r.Context(), `SELECT coalesce(max(revision),0)+1 FROM config_item_histories WHERE project_id=$1 AND conf_id=$2`, envID, id).Scan(&nextRev); err != nil {
		itemWriteError(w, err)
		return
	}
	if matches := r.Header.Values("If-Match"); r.Method == http.MethodPut && len(matches) > 0 {
		if len(matches) != 1 || matches[0] != fmt.Sprintf(`"%d"`, nextRev-1) {
			httpx.Fail(w, http.StatusConflict, "配置项已被修改，请重新核对后再保存")
			return
		}
	}
	labelID := existing.labelID
	if in.LabelID != nil {
		labelID = strings.TrimSpace(*in.LabelID)
	}
	sensitive := existing.sensitive
	if in.Sensitive != nil {
		sensitive = *in.Sensitive
	}
	if status != http.StatusCreated {
		existingIsPwd := existing.hasType && existing.typeKind == "string" && strings.EqualFold(strings.TrimSpace(existing.typeStr), "pwd")
		if existing.invalidSensitive || existing.invalidSealedSecret {
			httpx.FailFields(w, []httpx.FieldError{{Field: "sensitive", Message: "当前配置项的敏感或密文元数据异常，无法通过原生编辑安全保存"}})
			return
		}
		if existing.hasLegacySecret ||
			(existing.hasSealedSecret && !existing.sensitive) ||
			(existing.sensitive && existing.hasPlainValue) ||
			(existingIsPwd && !existing.sensitive) {
			httpx.FailFields(w, []httpx.FieldError{{Field: "type", Message: "当前配置项包含未对齐的旧敏感或密文数据，无法通过原生编辑安全保留，已拒绝写入"}})
			return
		}
		if !hasExplicitType && existing.hasType {
			if existing.typeKind != "string" {
				httpx.FailFields(w, []httpx.FieldError{{Field: "type", Message: "当前配置项类型字段格式异常，请显式指定受支持的类型后再保存"}})
				return
			}
			if existing.sensitive && !existingIsPwd {
				httpx.FailFields(w, []httpx.FieldError{{Field: "type", Message: "当前敏感配置项类型字段异常，无法通过原生编辑安全保存"}})
				return
			}
			if !sensitive {
				if _, known := normalizeConfigItemType(existing.typeStr); !known {
					if !isValidConfigItemPGText(existing.typeStr) || hasConfigItemControlChars(existing.typeStr) || utf8.RuneCountInString(existing.typeStr) > 64 {
						httpx.FailFields(w, []httpx.FieldError{{Field: "type", Message: "当前配置项类型字段无效，请显式指定受支持的类型后再保存"}})
						return
					}
				}
			}
		}
	}
	if hasExplicitType {
		if sensitive && explicitType != "pwd" {
			httpx.FailFields(w, []httpx.FieldError{{Field: "type", Message: "敏感配置项类型仅支持 pwd 或省略"}})
			return
		}
		if !sensitive && !isOrdinaryConfigItemType(explicitType) {
			httpx.FailFields(w, []httpx.FieldError{{Field: "type", Message: "普通配置项类型仅支持 string、json、hosts"}})
			return
		}
	}
	if labelID == "" {
		labelID = "default"
	}
	if labelID != "default" && in.LabelID != nil {
		// Unregistered tags remain compatible. A registered label cannot
		// transfer the item to another application or environment.
		var owned bool
		err = tx.QueryRowContext(r.Context(), `SELECT (payload->>'appId') IS NOT DISTINCT FROM $2
 AND coalesce(nullif(payload->>'envId',''),$3)=$3
 AND coalesce(nullif(payload->>'environmentId',''),$3)=$3
 AND coalesce(nullif(payload->>'projectId',''),$3)=$3
 FROM config_labels WHERE id=$1 FOR SHARE`, labelID, appID, envID).Scan(&owned)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			itemWriteError(w, err)
			return
		}
		if err == nil && !owned {
			httpx.Fail(w, http.StatusNotFound, "配置标签不存在")
			return
		}
	}
	itemName := in.Key
	if hasExplicitName {
		itemName = explicitName
	} else if status != http.StatusCreated && existing.name != "" && existing.name != existing.key {
		itemName = existing.name
	}
	var itemType string
	switch {
	case hasExplicitType:
		itemType = explicitType
	case sensitive:
		itemType = "pwd"
	case status == http.StatusCreated:
		itemType = "string"
	case existing.hasType:
		if norm, ok := normalizeConfigItemType(existing.typeStr); ok {
			if isOrdinaryConfigItemType(norm) {
				itemType = norm
			} else {
				// Native V1 sensitive item (existing.sensitive == true, type == "pwd") switched to ordinary.
				itemType = "string"
			}
		} else {
			// Preserve clean unknown/empty legacy string type (e.g. boolean/number/"")
			// without coercing it into an eligible ordinary candidate type.
			itemType = existing.typeStr
		}
	default:
		// Pre-existing bare ordinary row with no "type" key at all: fill default "string" on edit.
		itemType = "string"
	}
	doc := map[string]any{
		"paramsId":    id,
		"id":          id,
		"confId":      labelID,
		"labelId":     labelID,
		"key":         in.Key,
		"name":        itemName,
		"type":        itemType,
		"sensitive":   sensitive,
		"description": strings.TrimSpace(in.Description),
		"appId":       appID,
		"updatedBy":   actor.ID,
		"updatedAt":   time.Now().UTC().Format(time.RFC3339),
	}
	if sensitive {
		plain := in.SecretValue
		if plain == "" {
			plain = in.Value
		}
		if plain != "" {
			sealed, serr := keyring.SealCredential(a.CredentialKey, "config_item/"+envID+"/"+id, plain)
			if serr != nil {
				field := "secretValue"
				if in.SecretValue == "" {
					field = "value"
				}
				httpx.FailField(w, field, "加密敏感配置项失败")
				return
			}
			doc["secretEncB64"] = base64.StdEncoding.EncodeToString(sealed)
		}
		doc["value"] = ""
	} else {
		doc["value"] = in.Value
	}
	raw, _ := json.Marshal(doc)
	// Never fetch or re-encrypt the previous secret. The only possible
	// source is the same locked row, never a matching key or a history entry.
	var hasSecret bool
	if status == http.StatusCreated {
		err = tx.QueryRowContext(r.Context(), `INSERT INTO config_items(id,payload) VALUES($1,$2::jsonb)
 RETURNING payload ? 'secretEncB64'`, id, string(raw)).Scan(&hasSecret)
	} else {
		keep := existing.sensitive && sensitive && blank
		err = tx.QueryRowContext(r.Context(), `UPDATE config_items SET payload=$2::jsonb ||
 CASE WHEN $3 AND jsonb_typeof(payload->'secretEncB64')='string' AND payload->>'secretEncB64'<>''
 THEN jsonb_build_object('secretEncB64',payload->'secretEncB64') ELSE '{}'::jsonb END
 WHERE id=$1 RETURNING payload ? 'secretEncB64'`, id, string(raw), keep).Scan(&hasSecret)
	}
	if err != nil {
		itemWriteError(w, err)
		return
	}
	histBody := map[string]any{"key": in.Key, "name": itemName, "type": itemType, "sensitive": sensitive, "description": doc["description"]}
	if sensitive {
		histBody["value"] = "未设置"
		if hasSecret {
			histBody["value"] = "已设置"
		}
	} else {
		histBody["value"] = in.Value
	}
	histRaw, _ := json.Marshal(histBody)
	if _, err := tx.ExecContext(r.Context(), `INSERT INTO config_item_histories(project_id, conf_id, environment, tag, revision, body, actor)
VALUES($1, $2, $3, $4, $5, $6::jsonb, $7)`, envID, id, envID, labelID, nextRev, string(histRaw), actor.ID); err != nil {
		itemWriteError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		itemWriteError(w, err)
		return
	}
	auditDetail := map[string]any{"key": in.Key, "name": itemName, "sensitive": sensitive, "revision": nextRev}
	if _, known := normalizeConfigItemType(itemType); known {
		auditDetail["type"] = itemType
	}
	a.recordAudit(r.Context(), envID, actor, "config.item.save", id, auditDetail)
	saved := sanitizeConfigItem(id, doc)
	if sensitive {
		saved["hasValue"] = hasSecret
	}
	httpx.WriteJSON(w, status, saved)
}

func (a V1API) handleDeleteItem(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	envID, id := r.PathValue("project"), strings.TrimSpace(r.PathValue("id"))
	envDB, appID, err := a.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	res, err := envDB.ExecContext(r.Context(), `DELETE FROM config_items WHERE id=$1
 AND (payload->>'appId'=$2 OR (coalesce(payload->>'appId','')='' AND NOT (payload ? 'secretEncB64')))
 AND coalesce(nullif(payload->>'appid',''),$2)=$2
 AND coalesce(nullif(payload->>'envId',''),$3)=$3
 AND coalesce(nullif(payload->>'environmentId',''),$3)=$3
 AND coalesce(nullif(payload->>'projectId',''),$3)=$3`, id, appID, envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		httpx.Fail(w, http.StatusNotFound, "配置项不存在")
		return
	}
	a.recordAudit(r.Context(), envID, actor, "config.item.delete", id, nil)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (a V1API) handleListItemHistory(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envID, id := r.PathValue("project"), strings.TrimSpace(r.PathValue("id"))
	envDB, appID, err := a.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	// Fail closed unless an active, in-scope ordinary parent row is confirmed;
	// missing (e.g. deleted) or unreadable parent rows never infer ordinary history.
	currentSensitive := true
	var itemRaw []byte
	err = envDB.QueryRowContext(r.Context(), `SELECT payload FROM config_items WHERE id=$1
 AND coalesce(nullif(payload->>'appId',''),$2)=$2
 AND coalesce(nullif(payload->>'envId',''),$3)=$3
 AND coalesce(nullif(payload->>'environmentId',''),$3)=$3
 AND coalesce(nullif(payload->>'projectId',''),$3)=$3`, id, appID, envID).Scan(&itemRaw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		httpx.InternalError(w, err)
		return
	}
	if err == nil {
		var curDoc map[string]any
		if json.Unmarshal(itemRaw, &curDoc) == nil && curDoc != nil && !isSensitiveConfigDoc(curDoc) {
			currentSensitive = false
		}
	}
	rows, err := envDB.QueryContext(r.Context(), `SELECT revision, body, actor, created_at FROM config_item_histories
WHERE project_id=$1 AND conf_id=$2 ORDER BY revision DESC LIMIT 100`, envID, id)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var rev int
		var bodyRaw []byte
		var actorID string
		var createdAt time.Time
		if err := rows.Scan(&rev, &bodyRaw, &actorID, &createdAt); err != nil {
			httpx.InternalError(w, err)
			return
		}
		var body map[string]any
		_ = json.Unmarshal(bodyRaw, &body)
		items = append(items, map[string]any{
			"revision":  rev,
			"body":      sanitizeConfigItemHistoryBody(body, currentSensitive),
			"actor":     actorID,
			"createdAt": createdAt.UTC(),
		})
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

func (a V1API) handleRevealItem(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "admin")
	if !ok {
		return
	}
	envID, id := r.PathValue("project"), strings.TrimSpace(r.PathValue("id"))
	envDB, appID, err := a.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	var raw []byte
	err = envDB.QueryRowContext(r.Context(), `SELECT payload FROM config_items WHERE id=$1
 AND (payload->>'appId'=$2 OR (coalesce(payload->>'appId','')='' AND NOT (payload ? 'secretEncB64')))
 AND coalesce(nullif(payload->>'appid',''),$2)=$2
 AND coalesce(nullif(payload->>'envId',''),$3)=$3
 AND coalesce(nullif(payload->>'environmentId',''),$3)=$3
 AND coalesce(nullif(payload->>'projectId',''),$3)=$3`, id, appID, envID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "配置项不存在")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	plain, _ := doc["value"].(string)
	if b64, ok := doc["secretEncB64"].(string); ok && b64 != "" {
		cipherBytes, derr := base64.StdEncoding.DecodeString(b64)
		if derr != nil {
			httpx.InternalError(w, derr)
			return
		}
		opened, oerr := keyring.OpenCredential(a.CredentialKey, "config_item/"+envID+"/"+id, cipherBytes)
		if oerr != nil {
			httpx.Fail(w, http.StatusInternalServerError, "无法解密敏感配置项")
			return
		}
		plain = opened
	}
	a.recordAudit(r.Context(), envID, actor, "config.item.reveal", id, map[string]any{"key": doc["key"]})
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"id": id, "key": doc["key"], "value": plain})
}

func (a V1API) handleUpsertMasterData(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	envID := r.PathValue("project")
	envDB, appID, err := a.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	var in MasterDataWriteRequest
	if !httpx.DecodeLimit(w, r, &in, 64<<10) {
		return
	}
	var fe httpx.FieldErrors
	in.SourceName = labelMasterField(&fe, "sourceName", "基础数据名称", in.SourceName, true)
	in.SourceType = labelMasterField(&fe, "sourceType", "基础数据类型", in.SourceType, true)
	in.ParentID = labelMasterField(&fe, "parentId", "上级节点编号", in.ParentID, false)
	in.Code = labelMasterField(&fe, "code", "编码", in.Code, false)
	in.Description = labelMasterField(&fe, "description", "说明", in.Description, false)
	id := labelMasterField(&fe, "id", "基础数据编号", r.PathValue("id"), r.Method == http.MethodPut)
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	status := http.StatusOK
	if r.Method == http.MethodPost {
		id = store.UID()
		status = http.StatusCreated
	}
	payload := MasterDataWriteResponse{
		MasterDataWriteRequest: in, SourceID: id, ID: id, SourceParentID: in.ParentID,
		AppID: appID, UpdatedBy: actor.ID, CreateDate: time.Now().UTC().Format(time.RFC3339),
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	// Enforce explicit ownership in the upsert itself. Older local rows may
	// lack ownership fields or use the alternate application spelling.
	result, err := envDB.ExecContext(r.Context(), `INSERT INTO config_master_data AS current_node(id, payload) VALUES($1, $2::jsonb)
ON CONFLICT(id) DO UPDATE SET payload=EXCLUDED.payload
 WHERE COALESCE(current_node.payload->'appId','null') IN ('null','""',EXCLUDED.payload->'appId')
 AND COALESCE(current_node.payload->'appid','null') IN ('null','""',EXCLUDED.payload->'appId')
 AND COALESCE(current_node.payload->'envId','null') IN ('null','""',to_jsonb($3::text))
 AND COALESCE(current_node.payload->'environmentId','null') IN ('null','""',to_jsonb($3::text))
 AND COALESCE(current_node.payload->'projectId','null') IN ('null','""',to_jsonb($3::text))`, id, string(raw), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if n, err := result.RowsAffected(); err != nil {
		httpx.InternalError(w, err)
		return
	} else if n == 0 {
		httpx.Fail(w, http.StatusNotFound, "基础数据节点不存在")
		return
	}
	a.recordAudit(r.Context(), envID, actor, "config.master_data.save", id, map[string]any{"sourceType": in.SourceType, "sourceName": in.SourceName})
	httpx.WriteJSON(w, status, payload)
}
