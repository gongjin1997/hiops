package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"hiops/internal/audit"
	"hiops/internal/cmdb/catalog/topologywrite"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/keyring"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

func init() {
	registerDefinitionContracts()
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

// These writes describe assets only. Membership is resolved separately on list.
type CMDBProcessRequest struct {
	Name        string   `json:"name" label:"进程名称" required:"true" minLength:"1" pattern:"\\S"`
	ProcessName string   `json:"processName" label:"进程名"`
	Port        int      `json:"port" label:"端口" minimum:"0" maximum:"65535" desc:"未指定时为 0"`
	WorkDir     string   `json:"workDir" label:"工作目录"`
	HostNames   []string `json:"hostNames" label:"主机名列表" desc:"可省略或传空数组，保留主机名顺序"`
}

type CMDBDynamicGroupRequest struct {
	Name         string `json:"name" label:"分组名称" required:"true" minLength:"1" pattern:"\\S"`
	MatchField   string `json:"matchField" label:"匹配字段" desc:"留空按主机名匹配，兼容台账字段别名"`
	MatchPattern string `json:"matchPattern" label:"匹配值" desc:"忽略大小写的包含匹配，留空匹配全部有效主机"`
	Description  string `json:"description" label:"说明"`
}

type CMDBDefinitionMeta struct {
	ID        string `json:"id" label:"记录编号"`
	AppID     string `json:"appid" label:"所属应用编号"`
	UpdatedBy string `json:"updatedBy" label:"更新人编号"`
	UpdatedAt string `json:"updatedAt" label:"更新时间"`
}

type CMDBProcessResult struct {
	CMDBProcessRequest
	CMDBDefinitionMeta
}

type CMDBDynamicGroupResult struct {
	CMDBDynamicGroupRequest
	CMDBDefinitionMeta
}

// Reuse one component per payload for both verbs. The list projection
// (including matchedHosts) is not the response to a group write.
func registerDefinitionContracts() {
	schemas := map[string]any{}
	for _, model := range []any{CMDBProcessRequest{}, CMDBProcessResult{}, CMDBDynamicGroupRequest{}, CMDBDynamicGroupResult{}} {
		openapi.ReflectSchema(model, schemas)
	}
	properties := func(name string) map[string]any { return schemas[name].(map[string]any)["properties"].(map[string]any) }
	for _, model := range []string{"CMDBProcessRequest", "CMDBDynamicGroupRequest"} {
		schemas[model].(map[string]any)["additionalProperties"] = false
	}
	process := properties("CMDBProcessRequest")
	process["port"].(map[string]any)["default"] = 0
	host := process["hostNames"].(map[string]any)["items"].(map[string]any)
	host["minLength"], host["pattern"] = 1, `\S`
	// An omitted list has always been returned as JSON null. An explicit
	// empty list stays an array.
	properties("CMDBProcessResult")["hostNames"].(map[string]any)["type"] = []string{"array", "null"}
	match := properties("CMDBDynamicGroupRequest")["matchField"].(map[string]any)
	match["default"] = "hostName"
	match["enum"] = []string{
		"", "hostName", "host_name", "address", "host_innerip",
		"regionCode", "region_code", "regionName", "region_name",
		"securityZoneName", "group_name", "businessGroup", "business_group",
		"topologyNode", "topology_node", "lifecycleStatus", "lifecycle_status",
	}
	for _, model := range []string{"CMDBProcessResult", "CMDBDynamicGroupResult"} {
		schemas[model].(map[string]any)["required"] = slices.Sorted(maps.Keys(properties(model)))
		properties(model)["updatedAt"].(map[string]any)["format"] = "date-time"
	}
	ops := map[string]openapi.OperationOverride{}
	for path, model := range map[string]string{"processes": "CMDBProcess", "dynamic-groups": "CMDBDynamicGroup"} {
		base := "/environments/{project}/cmdb/" + path
		op := openapi.OperationOverride{RequestSchema: model + "Request", ResponseSchema: model + "Result"}
		ops["PUT "+base+"/{id}"] = op
		op.SuccessStatus = "201"
		ops["POST "+base] = op
	}
	openapi.RegisterFragment(openapi.Fragment{Name: "cmdb_definition_writes", Schemas: schemas, Operations: ops})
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
	register := func(method, sub, permission, summary string, h http.HandlerFunc, request, response any) {
		httpx.RegisterAPI(m, a.Routes, a.LegacyAPIV1Prefix, httpx.RouteSpec{
			Method:     method,
			Pattern:    p + sub,
			Permission: permission,
			Scope:      httpx.ScopeEnvironment,
			EnvParam:   "project",
			Tag:        "cmdb",
			Summary:    summary,
			Request:    request,
			Response:   response,
		}, h)
	}
	reg := func(method, sub, permission, summary string, h http.HandlerFunc) {
		register(method, sub, permission, summary, h, nil, nil)
	}
	// Models
	reg(http.MethodGet, "/models", perm.PermCMDBAssetRead, "查询环境资产模型列表", a.handleListModels)
	reg(http.MethodPost, "/models", perm.PermCMDBModelWrite, "新建环境资产模型", a.handleUpsertModel)
	reg(http.MethodPut, "/models/{id}", perm.PermCMDBModelWrite, "更新环境资产模型", a.handleUpsertModel)
	reg(http.MethodDelete, "/models/{id}", perm.PermCMDBModelWrite, "删除环境资产模型", a.handleDeleteModel)

	// Business topology
	reg(http.MethodGet, "/topology", perm.PermCMDBAssetRead, "查询环境业务拓扑节点树", a.HandleListTopologyPaged)
	reg(http.MethodPost, "/topology", perm.PermCMDBAssetWrite, "新建环境业务拓扑节点", a.handleCreateTopologyNode)
	reg(http.MethodDelete, "/topology/{id}", perm.PermCMDBAssetWrite, "删除环境业务拓扑节点", a.handleDeleteTopologyNode)

	// Processes
	reg(http.MethodGet, "/processes", perm.PermCMDBAssetRead, "查询环境进程管理列表", a.handleListProcesses)
	register(http.MethodPost, "/processes", perm.PermCMDBAssetWrite, "新建进程定义", a.handleUpsertProcess, CMDBProcessRequest{}, CMDBProcessResult{})
	register(http.MethodPut, "/processes/{id}", perm.PermCMDBAssetWrite, "更新进程定义", a.handleUpsertProcess, CMDBProcessRequest{}, CMDBProcessResult{})
	reg(http.MethodDelete, "/processes/{id}", perm.PermCMDBAssetWrite, "删除进程定义", a.handleDeleteProcess)

	// Dynamic groups
	reg(http.MethodGet, "/dynamic-groups", perm.PermCMDBAssetRead, "查询环境动态分组及匹配主机预览", a.handleListDynamicGroups)
	register(http.MethodPost, "/dynamic-groups", perm.PermCMDBModelWrite, "新建环境动态分组", a.handleUpsertDynamicGroup, CMDBDynamicGroupRequest{}, CMDBDynamicGroupResult{})
	register(http.MethodPut, "/dynamic-groups/{id}", perm.PermCMDBModelWrite, "更新环境动态分组", a.handleUpsertDynamicGroup, CMDBDynamicGroupRequest{}, CMDBDynamicGroupResult{})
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
	envDB, appID, err := a.OpenEnvDB(r.Context(), r.PathValue("project"))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	pg, ok := httpx.ReadPageParams(w, r, 50, httpx.MaxPageSize)
	if !ok {
		return
	}
	groupNames, err := loadModelGroupNames(r.Context(), envDB, appID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	rows, err := envDB.QueryContext(r.Context(), `SELECT id, payload FROM cmdb_models
WHERE COALESCE(payload->>'appid', '') IN ('', 'cmdb_system', $1) OR payload->>'scope' = '0'
ORDER BY seq DESC LIMIT $2 OFFSET $3`, appID, pg.PageSize, pg.Offset())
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
		items = append(items, normalizeModelReadDoc(id, doc, groupNames))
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
		httpx.FailField(w, "name", "拓扑节点名称必填")
		return
	}
	id := store.UID()
	in.ParentID = strings.TrimSpace(in.ParentID)
	payload := map[string]any{
		"id":          id,
		"name":        in.Name,
		"parentId":    in.ParentID,
		"level":       strings.TrimSpace(in.Level),
		"hostIds":     in.HostIDs,
		"description": strings.TrimSpace(in.Description),
		"appid":       appID,
		"updatedBy":   actor.ID,
		"updatedAt":   time.Now().UTC().Format(time.RFC3339),
	}
	raw, _ := json.Marshal(payload)
	scope := topologywrite.Scope{Env: envID, App: appID, Actor: actor}
	if !scope.Run(w, r, envDB, CatalogLock, func(tx *sql.Tx) error {
		return scope.Create(r.Context(), tx, id, in.ParentID, in.Name, raw)
	}) {
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, payload)
}

func (a V1API) handleDeleteTopologyNode(w http.ResponseWriter, r *http.Request) {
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
	scope := topologywrite.Scope{Env: envID, App: appID, Actor: actor}
	if !scope.Run(w, r, envDB, CatalogLock, func(tx *sql.Tx) error {
		return scope.Delete(r.Context(), tx, id)
	}) {
		return
	}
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

// PostgreSQL jsonb cannot store the zero character. Report the JSON path
// before attempting either the write or its success audit.
func definitionText(fe *httpx.FieldErrors, field, value, label string, required bool) {
	if required && strings.TrimSpace(value) == "" {
		fe.Add(field, label+"必填")
	} else if strings.ContainsRune(value, 0) {
		fe.Add(field, label+"不能包含空字符")
	}
}

func (in *CMDBProcessRequest) validate(fe *httpx.FieldErrors) {
	in.Name = strings.TrimSpace(in.Name)
	in.ProcessName = strings.TrimSpace(in.ProcessName)
	in.WorkDir = strings.TrimSpace(in.WorkDir)
	definitionText(fe, "name", in.Name, "进程名称", true)
	definitionText(fe, "processName", in.ProcessName, "进程名", false)
	if in.Port < 0 || in.Port > 65535 {
		fe.Add("port", "端口应在 0 到 65535 之间")
	}
	definitionText(fe, "workDir", in.WorkDir, "工作目录", false)
	for i, host := range in.HostNames {
		definitionText(fe, fmt.Sprintf("hostNames[%d]", i), host, "主机名", true)
	}
}

func (in *CMDBDynamicGroupRequest) validate(fe *httpx.FieldErrors) {
	in.Name = strings.TrimSpace(in.Name)
	in.MatchField = strings.TrimSpace(in.MatchField)
	in.MatchPattern = strings.TrimSpace(in.MatchPattern)
	in.Description = strings.TrimSpace(in.Description)
	definitionText(fe, "name", in.Name, "动态分组名称", true)
	if in.MatchField == "" {
		in.MatchField = "hostName"
	}
	if _, ok := dynamicGroupHostFieldValue(ledgerHostCandidate{}, in.MatchField); !ok {
		fe.Add("matchField", "请选择支持的主机台账字段")
	}
	definitionText(fe, "matchPattern", in.MatchPattern, "匹配值", false)
	definitionText(fe, "description", in.Description, "说明", false)
}

func readDefinition(w http.ResponseWriter, r *http.Request, appID, actorID string, in interface{ validate(*httpx.FieldErrors) }) (CMDBDefinitionMeta, int, bool) {
	if !httpx.DecodeLimit(w, r, in, 64<<10) {
		return CMDBDefinitionMeta{}, 0, false
	}
	var fe httpx.FieldErrors
	in.validate(&fe)
	id := strings.TrimSpace(r.PathValue("id"))
	if r.Method == http.MethodPut {
		definitionText(&fe, "id", id, "记录编号", true)
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return CMDBDefinitionMeta{}, 0, false
	}
	status := http.StatusOK
	if r.Method == http.MethodPost {
		id = store.UID()
		status = http.StatusCreated
	}
	return CMDBDefinitionMeta{ID: id, AppID: appID, UpdatedBy: actorID, UpdatedAt: time.Now().UTC().Format(time.RFC3339)}, status, true
}

// Keep legacy rows without ownership labels editable in their own schema,
// but never replace an explicitly foreign record on an ID conflict.
const definitionScope = `
 WHERE COALESCE(existing.payload->'appid','null') IN ('null','""',excluded.payload->'appid')
 AND COALESCE(existing.payload->'appId','null') IN ('null','""',excluded.payload->'appid')
 AND COALESCE(existing.payload->'envId','null') IN ('null','""',to_jsonb($3::text))
 AND COALESCE(existing.payload->'environmentId','null') IN ('null','""',to_jsonb($3::text))
 AND COALESCE(existing.payload->'projectId','null') IN ('null','""',to_jsonb($3::text))`

func storeDefinition(w http.ResponseWriter, r *http.Request, db *sql.DB, stmt, id string, payload any) bool {
	raw, err := json.Marshal(payload)
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	result, err := db.ExecContext(r.Context(), stmt+definitionScope, id, string(raw), r.PathValue("project"))
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	n, err := result.RowsAffected()
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	if n == 0 {
		httpx.Fail(w, http.StatusNotFound, "记录不存在")
		return false
	}
	return true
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
	var in CMDBProcessRequest
	meta, status, ok := readDefinition(w, r, appID, actor.ID, &in)
	if !ok {
		return
	}
	payload := CMDBProcessResult{CMDBProcessRequest: in, CMDBDefinitionMeta: meta}
	const upsert = `INSERT INTO cmdb_processes AS existing (kind, id, payload) VALUES('cmdb_process_t', $1, $2::jsonb)
ON CONFLICT(kind, id) DO UPDATE SET payload=EXCLUDED.payload`
	if !storeDefinition(w, r, envDB, upsert, meta.ID, payload) {
		return
	}
	a.recordAudit(r.Context(), envID, actor, "cmdb.process.save", meta.ID, map[string]any{"name": in.Name})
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
	envDB, appID, err := a.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	// Load active (non-retired) host ledger entries for this environment rather than
	// node_agents, so asset membership is not conflated with execution eligibility.
	activeHosts, err := loadActiveEnvLedgerHosts(r.Context(), a.ControlDB, envDB, envID, appID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	rows, err := envDB.QueryContext(r.Context(), `SELECT id, payload FROM cmdb_dynamic_groups
WHERE COALESCE(NULLIF(payload->>'appid', ''), NULLIF(payload->>'appId', ''), '') IN ('', $1)
ORDER BY seq DESC LIMIT 200`, appID)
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
		items = append(items, normalizeDynamicGroupReadDoc(id, doc, activeHosts))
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
	var in CMDBDynamicGroupRequest
	meta, status, ok := readDefinition(w, r, appID, actor.ID, &in)
	if !ok {
		return
	}
	payload := CMDBDynamicGroupResult{CMDBDynamicGroupRequest: in, CMDBDefinitionMeta: meta}
	const upsert = `INSERT INTO cmdb_dynamic_groups AS existing (id, payload) VALUES($1, $2::jsonb)
ON CONFLICT(id) DO UPDATE SET payload=EXCLUDED.payload`
	if !storeDefinition(w, r, envDB, upsert, meta.ID, payload) {
		return
	}
	a.recordAudit(r.Context(), envID, actor, "cmdb.dynamic_group.save", meta.ID, map[string]any{"name": in.Name})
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
