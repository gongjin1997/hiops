package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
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
		Name: "cmdb_assets_v1",
		Schemas: map[string]any{
			"CMDBModelItem": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":          map[string]any{"type": "string"},
					"code":        map[string]any{"type": "string"},
					"name":        map[string]any{"type": "string"},
					"groupName":   map[string]any{"type": "string"},
					"description": map[string]any{"type": "string"},
				},
			},
			"CMDBDynamicGroup": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":           map[string]any{"type": "string"},
					"name":         map[string]any{"type": "string"},
					"matchField":   map[string]any{"type": "string"},
					"matchPattern": map[string]any{"type": "string"},
					"matchedHosts": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
				},
			},
			"CMDBSystemAccount": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"id":            map[string]any{"type": "string"},
					"username":      map[string]any{"type": "string"},
					"authType":      map[string]any{"type": "string"},
					"hasCredential": map[string]any{"type": "boolean"},
					"password":      map[string]any{"type": "string", "writeOnly": true},
				},
			},
		},
	})
}

// V1API exposes canonical /api/v1/environments/{project}/cmdb/* asset catalog routes (P5-07).
type V1API struct {
	ControlDB         *sql.DB
	CredentialKey     string
	Routes            *httpx.RouteRegistry
	LegacyAPIV1Prefix string
	ProjectAuth       func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool)
	OpenEnvDB         func(context.Context, string) (*sql.DB, string, error)
}

// RegisterRoutes mounts CMDB models, topology, processes, dynamic groups, and system accounts on /api/v1.
func (a V1API) RegisterRoutes(m *http.ServeMux) {
	if a.Routes == nil {
		return
	}
	p := "/environments/{project}/cmdb"
	reg := func(method, sub, permission, summary string, h http.HandlerFunc) {
		httpx.RegisterAPI(m, a.Routes, a.LegacyAPIV1Prefix, httpx.RouteSpec{
			Method:     method,
			Pattern:    p + sub,
			Permission: permission,
			Scope:      httpx.ScopeEnvironment,
			EnvParam:   "project",
			Tag:        "cmdb",
			Summary:    summary,
		}, h)
	}
	// Models
	reg(http.MethodGet, "/models", perm.PermCMDBAssetRead, "查询环境资产模型列表", a.handleListModels)
	reg(http.MethodPost, "/models", perm.PermCMDBModelWrite, "新建环境资产模型", a.handleUpsertModel)
	reg(http.MethodPut, "/models/{id}", perm.PermCMDBModelWrite, "更新环境资产模型", a.handleUpsertModel)
	reg(http.MethodDelete, "/models/{id}", perm.PermCMDBModelWrite, "删除环境资产模型", a.handleDeleteModel)

	// Business topology
	reg(http.MethodGet, "/topology", perm.PermCMDBAssetRead, "查询环境业务拓扑节点树", a.handleListTopology)
	reg(http.MethodPost, "/topology", perm.PermCMDBAssetWrite, "新建环境业务拓扑节点", a.handleCreateTopologyNode)
	reg(http.MethodDelete, "/topology/{id}", perm.PermCMDBAssetWrite, "删除环境业务拓扑节点", a.handleDeleteTopologyNode)

	// Processes
	reg(http.MethodGet, "/processes", perm.PermCMDBAssetRead, "查询环境进程管理列表", a.handleListProcesses)
	reg(http.MethodPost, "/processes", perm.PermCMDBAssetWrite, "新建进程定义", a.handleUpsertProcess)
	reg(http.MethodPut, "/processes/{id}", perm.PermCMDBAssetWrite, "更新进程定义", a.handleUpsertProcess)
	reg(http.MethodDelete, "/processes/{id}", perm.PermCMDBAssetWrite, "删除进程定义", a.handleDeleteProcess)

	// Dynamic groups
	reg(http.MethodGet, "/dynamic-groups", perm.PermCMDBAssetRead, "查询环境动态分组及匹配主机预览", a.handleListDynamicGroups)
	reg(http.MethodPost, "/dynamic-groups", perm.PermCMDBModelWrite, "新建环境动态分组", a.handleUpsertDynamicGroup)
	reg(http.MethodPut, "/dynamic-groups/{id}", perm.PermCMDBModelWrite, "更新环境动态分组", a.handleUpsertDynamicGroup)
	reg(http.MethodDelete, "/dynamic-groups/{id}", perm.PermCMDBModelWrite, "删除环境动态分组", a.handleDeleteDynamicGroup)

	// System accounts
	reg(http.MethodGet, "/system-accounts", perm.PermCMDBAssetRead, "查询环境资产系统账号（凭据脱敏）", a.handleListSystemAccounts)
	reg(http.MethodPost, "/system-accounts", perm.PermCMDBAssetWrite, "新建资产系统账号（凭据加密只写不读）", a.handleUpsertSystemAccount)
	reg(http.MethodPut, "/system-accounts/{id}", perm.PermCMDBAssetWrite, "更新资产系统账号", a.handleUpsertSystemAccount)
	reg(http.MethodDelete, "/system-accounts/{id}", perm.PermCMDBAssetWrite, "删除资产系统账号", a.handleDeleteSystemAccount)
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
		ResourceType: "cmdb",
		ResourceID:   resourceID,
		Outcome:      "success",
		Detail:       detail,
	})
	_ = tx.Commit()
}

func (a V1API) handleListModels(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envDB, _, err := a.OpenEnvDB(r.Context(), r.PathValue("project"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	pg, ok := httpx.ReadPageParams(w, r, 50, httpx.MaxPageSize)
	if !ok {
		return
	}
	rows, err := envDB.QueryContext(r.Context(), `SELECT id, payload FROM cmdb_models ORDER BY seq DESC LIMIT $1 OFFSET $2`, pg.PageSize, pg.Offset())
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

func (a V1API) handleUpsertModel(w http.ResponseWriter, r *http.Request) {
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
		Code        string `json:"code"`
		Name        string `json:"name"`
		GroupName   string `json:"groupName"`
		Description string `json:"description"`
	}
	if !httpx.DecodeLimit(w, r, &in, 64<<10) {
		return
	}
	in.Code = strings.TrimSpace(in.Code)
	in.Name = strings.TrimSpace(in.Name)
	if in.Code == "" || in.Name == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "模型编码（code）与名称（name）必填")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	status := http.StatusOK
	if id == "" {
		id = store.UID()
		status = http.StatusCreated
	}
	payload := map[string]any{
		"id":          id,
		"uniqueId":    in.Code,
		"code":        in.Code,
		"name":        in.Name,
		"groupName":   strings.TrimSpace(in.GroupName),
		"description": strings.TrimSpace(in.Description),
		"appid":       appID,
		"updatedBy":   actor.ID,
		"updatedAt":   time.Now().UTC().Format(time.RFC3339),
	}
	raw, _ := json.Marshal(payload)
	if _, err := envDB.ExecContext(r.Context(), `INSERT INTO cmdb_models(id, payload) VALUES($1, $2::jsonb)
ON CONFLICT(id) DO UPDATE SET payload=EXCLUDED.payload`, id, string(raw)); err != nil {
		httpx.InternalError(w, err)
		return
	}
	a.recordAudit(r.Context(), envID, actor, "cmdb.model.save", id, map[string]any{"code": in.Code, "name": in.Name})
	httpx.WriteJSON(w, status, payload)
}

func (a V1API) handleDeleteModel(w http.ResponseWriter, r *http.Request) {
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
	res, err := envDB.ExecContext(r.Context(), `DELETE FROM cmdb_models WHERE id=$1`, id)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		httpx.Fail(w, http.StatusNotFound, "资产模型不存在")
		return
	}
	a.recordAudit(r.Context(), envID, actor, "cmdb.model.delete", id, nil)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (a V1API) handleListTopology(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envDB, _, err := a.OpenEnvDB(r.Context(), r.PathValue("project"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	rows, err := envDB.QueryContext(r.Context(), `SELECT id, payload FROM cmdb_topology_nodes ORDER BY seq ASC LIMIT 200`)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	nodes := []map[string]any{}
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
		nodes = append(nodes, doc)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": nodes, "total": len(nodes)})
}

func (a V1API) handleCreateTopologyNode(w http.ResponseWriter, r *http.Request) {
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
		Name        string   `json:"name"`
		ParentID    string   `json:"parentId"`
		Level       string   `json:"level"`
		HostIDs     []string `json:"hostIds"`
		Description string   `json:"description"`
	}
	if !httpx.DecodeLimit(w, r, &in, 64<<10) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "拓扑节点名称必填")
		return
	}
	id := store.UID()
	payload := map[string]any{
		"id":          id,
		"name":        in.Name,
		"parentId":    strings.TrimSpace(in.ParentID),
		"level":       strings.TrimSpace(in.Level),
		"hostIds":     in.HostIDs,
		"description": strings.TrimSpace(in.Description),
		"appid":       appID,
		"updatedBy":   actor.ID,
		"updatedAt":   time.Now().UTC().Format(time.RFC3339),
	}
	raw, _ := json.Marshal(payload)
	if _, err := envDB.ExecContext(r.Context(), `INSERT INTO cmdb_topology_nodes(id, payload) VALUES($1, $2::jsonb)`, id, string(raw)); err != nil {
		httpx.InternalError(w, err)
		return
	}
	a.recordAudit(r.Context(), envID, actor, "cmdb.topology.create", id, map[string]any{"name": in.Name})
	httpx.WriteJSON(w, http.StatusCreated, payload)
}

func (a V1API) handleDeleteTopologyNode(w http.ResponseWriter, r *http.Request) {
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
	res, err := envDB.ExecContext(r.Context(), `DELETE FROM cmdb_topology_nodes WHERE id=$1`, id)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		httpx.Fail(w, http.StatusNotFound, "拓扑节点不存在")
		return
	}
	a.recordAudit(r.Context(), envID, actor, "cmdb.topology.delete", id, nil)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (a V1API) handleListProcesses(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envDB, _, err := a.OpenEnvDB(r.Context(), r.PathValue("project"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	rows, err := envDB.QueryContext(r.Context(), `SELECT id, payload FROM cmdb_processes WHERE kind='cmdb_process_t' ORDER BY seq DESC LIMIT 200`)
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

func (a V1API) handleUpsertProcess(w http.ResponseWriter, r *http.Request) {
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
		Name        string   `json:"name"`
		ProcessName string   `json:"processName"`
		Port        int      `json:"port"`
		WorkDir     string   `json:"workDir"`
		HostNames   []string `json:"hostNames"`
	}
	if !httpx.DecodeLimit(w, r, &in, 64<<10) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "进程名称必填")
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	status := http.StatusOK
	if id == "" {
		id = store.UID()
		status = http.StatusCreated
	}
	payload := map[string]any{
		"id":          id,
		"name":        in.Name,
		"processName": strings.TrimSpace(in.ProcessName),
		"port":        in.Port,
		"workDir":     strings.TrimSpace(in.WorkDir),
		"hostNames":   in.HostNames,
		"appid":       appID,
		"updatedBy":   actor.ID,
		"updatedAt":   time.Now().UTC().Format(time.RFC3339),
	}
	raw, _ := json.Marshal(payload)
	if _, err := envDB.ExecContext(r.Context(), `INSERT INTO cmdb_processes(kind, id, payload) VALUES('cmdb_process_t', $1, $2::jsonb)
ON CONFLICT(kind, id) DO UPDATE SET payload=EXCLUDED.payload`, id, string(raw)); err != nil {
		httpx.InternalError(w, err)
		return
	}
	a.recordAudit(r.Context(), envID, actor, "cmdb.process.save", id, map[string]any{"name": in.Name})
	httpx.WriteJSON(w, status, payload)
}

func (a V1API) handleDeleteProcess(w http.ResponseWriter, r *http.Request) {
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
	res, err := envDB.ExecContext(r.Context(), `DELETE FROM cmdb_processes WHERE kind='cmdb_process_t' AND id=$1`, id)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		httpx.Fail(w, http.StatusNotFound, "进程记录不存在")
		return
	}
	a.recordAudit(r.Context(), envID, actor, "cmdb.process.delete", id, nil)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (a V1API) handleListDynamicGroups(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envID := r.PathValue("project")
	envDB, _, err := a.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	// Load active environment host names from node_agents for live rule preview.
	var hostNames []string
	if a.ControlDB != nil {
		if hRows, herr := a.ControlDB.QueryContext(r.Context(), `SELECT name FROM node_agents WHERE project_id=$1 AND retired_at IS NULL ORDER BY name ASC`, envID); herr == nil {
			for hRows.Next() {
				var hn string
				if hRows.Scan(&hn) == nil {
					hostNames = append(hostNames, hn)
				}
			}
			_ = hRows.Err()
			hRows.Close()
		}
	}
	rows, err := envDB.QueryContext(r.Context(), `SELECT id, payload FROM cmdb_dynamic_groups ORDER BY seq DESC LIMIT 200`)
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
		pat, _ := doc["matchPattern"].(string)
		matched := []string{}
		for _, hn := range hostNames {
			if pat == "" || strings.Contains(strings.ToLower(hn), strings.ToLower(pat)) {
				matched = append(matched, hn)
			}
		}
		doc["matchedHosts"] = matched
		items = append(items, doc)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

func (a V1API) handleUpsertDynamicGroup(w http.ResponseWriter, r *http.Request) {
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
		Name         string `json:"name"`
		MatchField   string `json:"matchField"`
		MatchPattern string `json:"matchPattern"`
		Description  string `json:"description"`
	}
	if !httpx.DecodeLimit(w, r, &in, 64<<10) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "动态分组名称必填")
		return
	}
	if strings.TrimSpace(in.MatchField) == "" {
		in.MatchField = "hostName"
	}
	id := strings.TrimSpace(r.PathValue("id"))
	status := http.StatusOK
	if id == "" {
		id = store.UID()
		status = http.StatusCreated
	}
	payload := map[string]any{
		"id":           id,
		"name":         in.Name,
		"matchField":   strings.TrimSpace(in.MatchField),
		"matchPattern": strings.TrimSpace(in.MatchPattern),
		"description":  strings.TrimSpace(in.Description),
		"appid":        appID,
		"updatedBy":    actor.ID,
		"updatedAt":    time.Now().UTC().Format(time.RFC3339),
	}
	raw, _ := json.Marshal(payload)
	if _, err := envDB.ExecContext(r.Context(), `INSERT INTO cmdb_dynamic_groups(id, payload) VALUES($1, $2::jsonb)
ON CONFLICT(id) DO UPDATE SET payload=EXCLUDED.payload`, id, string(raw)); err != nil {
		httpx.InternalError(w, err)
		return
	}
	a.recordAudit(r.Context(), envID, actor, "cmdb.dynamic_group.save", id, map[string]any{"name": in.Name})
	httpx.WriteJSON(w, status, payload)
}

func (a V1API) handleDeleteDynamicGroup(w http.ResponseWriter, r *http.Request) {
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
	res, err := envDB.ExecContext(r.Context(), `DELETE FROM cmdb_dynamic_groups WHERE id=$1`, id)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		httpx.Fail(w, http.StatusNotFound, "动态分组不存在")
		return
	}
	a.recordAudit(r.Context(), envID, actor, "cmdb.dynamic_group.delete", id, nil)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

func (a V1API) handleListSystemAccounts(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envDB, _, err := a.OpenEnvDB(r.Context(), r.PathValue("project"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	rows, err := envDB.QueryContext(r.Context(), `SELECT id, payload FROM cmdb_accounts ORDER BY seq DESC LIMIT 200`)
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
		// Never expose encrypted or plaintext credentials on read (writeOnly).
		_, hasSealed := doc["credentialSealed"]
		delete(doc, "credentialSealed")
		delete(doc, "password")
		delete(doc, "privateKey")
		doc["id"] = id
		doc["hasCredential"] = hasSealed
		items = append(items, doc)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

func (a V1API) handleUpsertSystemAccount(w http.ResponseWriter, r *http.Request) {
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
		Username    string `json:"username"`
		AuthType    string `json:"authType"`
		Password    string `json:"password"`
		Description string `json:"description"`
	}
	if !httpx.DecodeLimit(w, r, &in, 64<<10) {
		return
	}
	in.Username = strings.TrimSpace(in.Username)
	if in.Username == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "系统账号用户名必填")
		return
	}
	if strings.TrimSpace(in.AuthType) == "" {
		in.AuthType = "ssh_key"
	}
	id := strings.TrimSpace(r.PathValue("id"))
	status := http.StatusOK
	if id == "" {
		id = store.UID()
		status = http.StatusCreated
	}
	payload := map[string]any{
		"id":          id,
		"username":    in.Username,
		"authType":    strings.TrimSpace(in.AuthType),
		"description": strings.TrimSpace(in.Description),
		"appid":       appID,
		"updatedBy":   actor.ID,
		"updatedAt":   time.Now().UTC().Format(time.RFC3339),
	}
	hasCred := false
	if strings.TrimSpace(in.Password) != "" {
		sealed, serr := keyring.SealCredential(a.CredentialKey, "cmdb_account/"+envID+"/"+id, in.Password)
		if serr != nil {
			httpx.Fail(w, http.StatusUnprocessableEntity, "加密系统账号凭据失败")
			return
		}
		payload["credentialSealed"] = sealed
		hasCred = true
	}
	raw, _ := json.Marshal(payload)
	if _, err := envDB.ExecContext(r.Context(), `INSERT INTO cmdb_accounts(id, payload) VALUES($1, $2::jsonb)
ON CONFLICT(id) DO UPDATE SET payload=EXCLUDED.payload`, id, string(raw)); err != nil {
		httpx.InternalError(w, err)
		return
	}
	a.recordAudit(r.Context(), envID, actor, "cmdb.account.save", id, map[string]any{"username": in.Username})
	delete(payload, "credentialSealed")
	payload["hasCredential"] = hasCred
	httpx.WriteJSON(w, status, payload)
}

func (a V1API) handleDeleteSystemAccount(w http.ResponseWriter, r *http.Request) {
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
	res, err := envDB.ExecContext(r.Context(), `DELETE FROM cmdb_accounts WHERE id=$1`, id)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		httpx.Fail(w, http.StatusNotFound, "资产系统账号不存在")
		return
	}
	a.recordAudit(r.Context(), envID, actor, "cmdb.account.delete", id, nil)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}
