package configcenter

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/keyring"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

func init() {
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
	reg := func(method, sub, permission, summary string, h http.HandlerFunc) {
		httpx.RegisterAPI(m, a.Routes, a.LegacyAPIV1Prefix, httpx.RouteSpec{
			Method:     method,
			Pattern:    p + sub,
			Permission: permission,
			Scope:      httpx.ScopeEnvironment,
			EnvParam:   "project",
			Tag:        "config",
			Summary:    summary,
		}, h)
	}
	// Config Center labels
	reg(http.MethodGet, "/config-center/labels", perm.PermConfigItemRead, "查询配置中心标签分组", a.handleListLabels)
	reg(http.MethodPost, "/config-center/labels", perm.PermConfigItemWrite, "新建配置中心标签分组", a.handleCreateLabel)
	reg(http.MethodDelete, "/config-center/labels/{id}", perm.PermConfigItemWrite, "删除配置中心标签分组", a.handleDeleteLabel)

	// Config Center items, history & encrypted reveal
	reg(http.MethodGet, "/config-center/items", perm.PermConfigItemRead, "查询配置中心配置项（密文自动脱敏）", a.handleListItems)
	reg(http.MethodPost, "/config-center/items", perm.PermConfigItemWrite, "新建配置项并写入不可变版本历史", a.handleUpsertItem)
	reg(http.MethodPut, "/config-center/items/{id}", perm.PermConfigItemWrite, "更新配置项并写入不可变版本历史", a.handleUpsertItem)
	reg(http.MethodDelete, "/config-center/items/{id}", perm.PermConfigItemWrite, "删除配置项", a.handleDeleteItem)
	reg(http.MethodGet, "/config-center/items/{id}/history", perm.PermConfigItemRead, "查询配置项历史修订记录", a.handleListItemHistory)
	reg(http.MethodPost, "/config-center/items/{id}/reveal", perm.PermConfigItemReveal, "按权限解密查看单个敏感配置项明文并写审计", a.handleRevealItem)
	a.registerCandidateRoutes(m)

	// Master Data (single source: config_master_data)
	reg(http.MethodGet, "/master-data", perm.PermConfigItemRead, "查询环境基础数据（企业/区域/安全域）", a.handleListMasterData)
	reg(http.MethodPost, "/master-data", perm.PermConfigMasterdataWrite, "新建基础数据节点", a.handleUpsertMasterData)
	reg(http.MethodPut, "/master-data/{id}", perm.PermConfigMasterdataWrite, "更新基础数据节点", a.handleUpsertMasterData)
	reg(http.MethodDelete, "/master-data/{id}", perm.PermConfigMasterdataWrite, "删除基础数据节点", a.handleDeleteMasterData)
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
	var in struct {
		Name        string `json:"name"`
		Environment string `json:"environment"`
		Description string `json:"description"`
	}
	if !httpx.DecodeLimit(w, r, &in, 32<<10) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "配置标签名称必填")
		return
	}
	id := store.UID()
	payload := map[string]any{
		"confId":          id,
		"id":              id,
		"name":            in.Name,
		"environment":     strings.TrimSpace(in.Environment),
		"description":     strings.TrimSpace(in.Description),
		"appId":           appID,
		"lastUpdatedBy":   actor.ID,
		"lastUpdatedDate": time.Now().UTC().Format(time.RFC3339),
	}
	raw, _ := json.Marshal(payload)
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
	envDB, _, err := a.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	res, err := envDB.ExecContext(r.Context(), `DELETE FROM config_labels WHERE id=$1`, id)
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

func sanitizeConfigItem(id string, doc map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range doc {
		if k == "secretEncB64" || k == "secretValue" {
			continue
		}
		out[k] = v
	}
	out["id"] = id
	sens, _ := doc["sensitive"].(bool)
	if sens {
		out["value"] = ""
		_, hasEnc := doc["secretEncB64"]
		out["hasValue"] = hasEnc
	} else {
		v, _ := doc["value"].(string)
		out["hasValue"] = v != ""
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
	rows, err := envDB.QueryContext(r.Context(), `SELECT id, payload FROM config_items
WHERE ($1='' OR payload->>'confId'=$1 OR payload->>'labelId'=$1)
ORDER BY sequence DESC LIMIT 200`, labelID)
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
		items = append(items, sanitizeConfigItem(id, doc))
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

// Lock the authorized row before merging a blank edit or numbering history.
// Legacy ordinary parameters may be owned through their label. A stored
// sensitive value always requires the item's own application binding.
func lockConfigItem(ctx context.Context, tx *sql.Tx, id, appID, envID string) (bool, string, error) {
	var sensitive bool
	var labelID string
	err := tx.QueryRowContext(ctx, `SELECT coalesce(i.payload->'sensitive'='true'::jsonb,false),
 coalesce(i.payload->>'labelId',i.payload->>'confId','')
 FROM config_items i WHERE i.id=$1
 AND (i.payload->>'appId'=$2 OR (
   coalesce(i.payload->>'appId','')='' AND NOT (i.payload ? 'secretEncB64')
   AND EXISTS (SELECT 1 FROM config_labels l WHERE l.id=i.payload->>'confId' AND l.payload->>'appId'=$2)))
 AND coalesce(i.payload->>'envId',$3)=$3 AND coalesce(i.payload->>'environmentId',$3)=$3
 AND coalesce(i.payload->>'projectId',$3)=$3
 AND coalesce(i.payload->>'id',$1)=$1 AND coalesce(i.payload->>'paramsId',$1)=$1
 AND NOT EXISTS (SELECT 1 FROM config_labels l
   WHERE l.id IN (i.payload->>'confId',i.payload->>'labelId')
   AND l.payload->>'appId' IS DISTINCT FROM $2)
 FOR UPDATE OF i`, id, appID, envID).Scan(&sensitive, &labelID)
	return sensitive, labelID, err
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
	var in struct {
		LabelID     *string `json:"labelId"`
		Key         string  `json:"key"`
		Value       string  `json:"value"`
		SecretValue string  `json:"secretValue"`
		Sensitive   *bool   `json:"sensitive"`
		Description string  `json:"description"`
	}
	if !httpx.DecodeLimit(w, r, &in, 64<<10) {
		return
	}
	in.Key = strings.TrimSpace(in.Key)
	if in.Key == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "配置项键名（key）必填")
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
	var wasSensitive bool
	var labelID string
	if r.Method == http.MethodPost {
		id = store.UID()
		status = http.StatusCreated
	} else {
		wasSensitive, labelID, err = lockConfigItem(r.Context(), tx, id, appID, envID)
		if err != nil {
			itemWriteError(w, err)
			return
		}
	}
	if in.LabelID != nil {
		labelID = strings.TrimSpace(*in.LabelID)
	}
	sensitive := wasSensitive
	if in.Sensitive != nil {
		sensitive = *in.Sensitive
	}
	if labelID == "" {
		labelID = "default"
	}
	if labelID != "default" && in.LabelID != nil {
		// Unregistered tags remain compatible. A registered label cannot
		// transfer the item to another application.
		var owned bool
		err = tx.QueryRowContext(r.Context(), `SELECT (payload->>'appId') IS NOT DISTINCT FROM $2
 FROM config_labels WHERE id=$1 FOR SHARE`, labelID, appID).Scan(&owned)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			itemWriteError(w, err)
			return
		}
		if err == nil && !owned {
			httpx.Fail(w, http.StatusNotFound, "配置标签不存在")
			return
		}
	}
	doc := map[string]any{
		"paramsId":    id,
		"id":          id,
		"confId":      labelID,
		"labelId":     labelID,
		"key":         in.Key,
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
				httpx.Fail(w, http.StatusUnprocessableEntity, "加密敏感配置项失败")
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
		keep := wasSensitive && sensitive && blank
		err = tx.QueryRowContext(r.Context(), `UPDATE config_items SET payload=$2::jsonb ||
 CASE WHEN $3 AND jsonb_typeof(payload->'secretEncB64')='string' AND payload->>'secretEncB64'<>''
 THEN jsonb_build_object('secretEncB64',payload->'secretEncB64') ELSE '{}'::jsonb END
 WHERE id=$1 RETURNING payload ? 'secretEncB64'`, id, string(raw), keep).Scan(&hasSecret)
	}
	if err != nil {
		itemWriteError(w, err)
		return
	}
	var nextRev int
	if err := tx.QueryRowContext(r.Context(), `SELECT coalesce(max(revision),0)+1 FROM config_item_histories WHERE project_id=$1 AND conf_id=$2`, envID, id).Scan(&nextRev); err != nil {
		itemWriteError(w, err)
		return
	}
	histBody := map[string]any{"key": in.Key, "sensitive": sensitive, "description": doc["description"]}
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
	a.recordAudit(r.Context(), envID, actor, "config.item.save", id, map[string]any{"key": in.Key, "sensitive": sensitive, "revision": nextRev})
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
	envDB, _, err := a.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	res, err := envDB.ExecContext(r.Context(), `DELETE FROM config_items WHERE id=$1`, id)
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
	envDB, _, err := a.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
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
			"body":      body,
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
	envDB, _, err := a.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	var raw []byte
	err = envDB.QueryRowContext(r.Context(), `SELECT payload FROM config_items WHERE id=$1`, id).Scan(&raw)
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

func (a V1API) handleListMasterData(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envDB, _, err := a.OpenEnvDB(r.Context(), r.PathValue("project"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	srcType := strings.TrimSpace(r.URL.Query().Get("sourceType"))
	rows, err := envDB.QueryContext(r.Context(), `SELECT id, payload FROM config_master_data
WHERE ($1='' OR payload->>'sourceType'=$1)
ORDER BY sequence ASC, id ASC LIMIT 200`, srcType)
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
	var in struct {
		SourceType  string `json:"sourceType"`
		SourceName  string `json:"sourceName"`
		ParentID    string `json:"parentId"`
		Code        string `json:"code"`
		Description string `json:"description"`
	}
	if !httpx.DecodeLimit(w, r, &in, 64<<10) {
		return
	}
	in.SourceName = strings.TrimSpace(in.SourceName)
	in.SourceType = strings.TrimSpace(in.SourceType)
	if in.SourceName == "" || in.SourceType == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "基础数据类型（sourceType）与名称（sourceName）必填")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	status := http.StatusOK
	if id == "" {
		id = store.UID()
		status = http.StatusCreated
	}
	payload := map[string]any{
		"sourceId":       id,
		"id":             id,
		"sourceType":     in.SourceType,
		"sourceName":     in.SourceName,
		"sourceParentId": strings.TrimSpace(in.ParentID),
		"parentId":       strings.TrimSpace(in.ParentID),
		"code":           strings.TrimSpace(in.Code),
		"description":    strings.TrimSpace(in.Description),
		"appId":          appID,
		"updatedBy":      actor.ID,
		"createDate":     time.Now().UTC().Format(time.RFC3339),
	}
	raw, _ := json.Marshal(payload)
	if _, err := envDB.ExecContext(r.Context(), `INSERT INTO config_master_data(id, payload) VALUES($1, $2::jsonb)
ON CONFLICT(id) DO UPDATE SET payload=EXCLUDED.payload`, id, string(raw)); err != nil {
		httpx.InternalError(w, err)
		return
	}
	a.recordAudit(r.Context(), envID, actor, "config.master_data.save", id, map[string]any{"sourceType": in.SourceType, "sourceName": in.SourceName})
	httpx.WriteJSON(w, status, payload)
}

func (a V1API) handleDeleteMasterData(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	envID, id := r.PathValue("project"), strings.TrimSpace(r.PathValue("id"))
	envDB, _, err := a.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	res, err := envDB.ExecContext(r.Context(), `DELETE FROM config_master_data WHERE id=$1`, id)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		httpx.Fail(w, http.StatusNotFound, "基础数据节点不存在")
		return
	}
	a.recordAudit(r.Context(), envID, actor, "config.master_data.delete", id, nil)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}
