package catalog

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"sort"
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
	registerModelContracts()
	registerTopologyCreateContract()
	registerTopologyRenameContract()
	acctSchemas := map[string]any{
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
	}
	openapi.ReflectSchema(CMDBSystemAccountRequest{}, acctSchemas)
	const sysAcctPath = "/environments/{project}/cmdb/system-accounts"
	openapi.RegisterFragment(openapi.Fragment{
		Name:    "cmdb_assets_v1",
		Schemas: acctSchemas,
		Operations: map[string]openapi.OperationOverride{
			"POST " + sysAcctPath:          {RequestSchema: "CMDBSystemAccountRequest", SuccessStatus: "201"},
			"PUT " + sysAcctPath + "/{id}": {RequestSchema: "CMDBSystemAccountRequest"},
		},
	})
}

// CMDBSystemAccountRequest is the request payload for POST/PUT
// /environments/{project}/cmdb/system-accounts (P5-24 G01/G05).
type CMDBSystemAccountRequest struct {
	Username    string `json:"username" label:"系统账号用户名" desc:"主机系统账号登录名" required:"true" minLength:"1"`
	AuthType    string `json:"authType,omitempty" label:"认证方式" desc:"账号认证方式，留空默认为 ssh_key"`
	Password    string `json:"password,omitempty" label:"账号密码或凭据" desc:"系统账号密码或凭据，加密存储且只写不读" writeOnly:"true"`
	Description string `json:"description,omitempty" label:"说明" desc:"系统账号用途说明"`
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
	register(http.MethodPost, "/models", perm.PermCMDBModelWrite, "新建环境资产模型", a.handleUpsertModel, CMDBModelRequest{}, CMDBModelResult{})
	register(http.MethodPut, "/models/{id}", perm.PermCMDBModelWrite, "更新环境资产模型", a.handleUpsertModel, CMDBModelRequest{}, CMDBModelResult{})
	reg(http.MethodDelete, "/models/{id}", perm.PermCMDBModelWrite, "删除环境资产模型", a.handleDeleteModel)

	// Business topology
	reg(http.MethodGet, "/topology", perm.PermCMDBAssetRead, "查询环境业务拓扑节点树", a.HandleListTopologyPaged)
	register(http.MethodPost, "/topology", perm.PermCMDBAssetWrite, "新建环境业务拓扑节点", a.handleCreateTopologyNode, CMDBTopologyNodeRequest{}, CMDBTopologyNodeResult{})
	register(http.MethodPut, "/topology/{id}/name", perm.PermCMDBAssetWrite, "重命名环境业务拓扑节点", a.handleRenameTopologyNode, CMDBTopologyRenameRequest{}, CMDBTopologyRenameResult{})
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
	register(http.MethodPost, "/system-accounts", perm.PermCMDBAssetWrite, "新建资产系统账号（凭据加密只写不读）", a.handleUpsertSystemAccount, CMDBSystemAccountRequest{}, nil)
	register(http.MethodPut, "/system-accounts/{id}", perm.PermCMDBAssetWrite, "更新资产系统账号", a.handleUpsertSystemAccount, CMDBSystemAccountRequest{}, nil)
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

const maxCMDBModelBodyBytes = 64 << 10

var (
	safeCMDBModelFieldName = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,64}$`)
	allowedCMDBModelFields = map[string]bool{
		"code":        true,
		"name":        true,
		"groupName":   true,
		"description": true,
	}
)

// CMDBModelRequest is the request payload for creating or updating an environment asset model (P5-24 G01/G05).
type CMDBModelRequest struct {
	Code        string `json:"code" label:"模型编码" desc:"环境资产模型编码，去首尾空白后不能为空，不含空字符" required:"true" minLength:"1" pattern:"\\S"`
	Name        string `json:"name" label:"模型名称" desc:"环境资产模型显示名称，去首尾空白后不能为空，不含空字符" required:"true" minLength:"1" pattern:"\\S"`
	GroupName   string `json:"groupName" label:"模型分组" desc:"可选资产模型分组名称；省略、为 null 或留空时默认为空字符串，保存时去除首尾空白，不含空字符"`
	Description string `json:"description" label:"模型说明" desc:"可选资产模型说明；省略、为 null 或留空时默认为空字符串，保存时去除首尾空白，不含空字符"`
}

// CMDBModelResult is the write response returned by POST /cmdb/models and PUT /cmdb/models/{id}.
// It preserves uniqueId alongside code for compatibility with legacy CMDB consumers.
type CMDBModelResult struct {
	CMDBModelRequest
	UniqueID string `json:"uniqueId" label:"唯一模型标识" desc:"与模型编码保持一致的兼容唯一标识"`
	CMDBDefinitionMeta
}

func registerModelContracts() {
	schemas := map[string]any{}
	openapi.ReflectSchema(CMDBModelRequest{}, schemas)
	openapi.ReflectSchema(CMDBModelResult{}, schemas)
	reqSchema := schemas["CMDBModelRequest"].(map[string]any)
	reqSchema["additionalProperties"] = false
	reqProps := reqSchema["properties"].(map[string]any)
	for _, field := range []string{"groupName", "description"} {
		pm := reqProps[field].(map[string]any)
		pm["type"] = []string{"string", "null"}
		pm["default"] = ""
	}
	resSchema := schemas["CMDBModelResult"].(map[string]any)
	resProps := resSchema["properties"].(map[string]any)
	resSchema["required"] = slices.Sorted(maps.Keys(resProps))
	resProps["groupName"].(map[string]any)["description"] = "资产模型分组名称，未填写时为空字符串"
	resProps["description"].(map[string]any)["description"] = "资产模型说明，未填写时为空字符串"
	resProps["id"].(map[string]any)["description"] = "资产模型记录唯一编号"
	resProps["appid"].(map[string]any)["description"] = "所属环境应用编号"
	resProps["updatedBy"].(map[string]any)["description"] = "最近更新模型的操作者编号"
	resProps["updatedAt"].(map[string]any)["description"] = "资产模型最近更新时间（RFC3339）"
	resProps["updatedAt"].(map[string]any)["format"] = "date-time"

	const base = "/environments/{project}/cmdb/models"
	openapi.RegisterFragment(openapi.Fragment{
		Name:    "cmdb_model_writes_v1",
		Schemas: schemas,
		Operations: map[string]openapi.OperationOverride{
			"POST " + base: {
				SuccessStatus:  "201",
				RequestSchema:  "CMDBModelRequest",
				ResponseSchema: "CMDBModelResult",
				Description:    "在当前环境新建资产模型；code 与 name 去首尾空白后必填，groupName 与 description 省略或为 null 时默认为空字符串，回执同时保留 code 与 uniqueId 兼容字段。",
			},
			"PUT " + base + "/{id}": {
				SuccessStatus:  "200",
				RequestSchema:  "CMDBModelRequest",
				ResponseSchema: "CMDBModelResult",
				Description:    "按路径参数 {id} 更新当前环境资产模型（禁止覆盖系统内置或其他环境记录）；code 与 name 去首尾空白后必填，groupName 与 description 省略或为 null 时默认为空字符串，回执保留 uniqueId 兼容字段。",
			},
		},
	})
}

func decodeStrictCMDBModelJSONObject(w http.ResponseWriter, r *http.Request) (map[string]json.RawMessage, map[string]bool, bool) {
	if r.Body == nil {
		httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
		return nil, nil, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxCMDBModelBodyBytes)
	dec := json.NewDecoder(r.Body)
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
		return nil, nil, false
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		httpx.Fail(w, http.StatusBadRequest, "请求包含额外内容")
		return nil, nil, false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		httpx.FailField(w, "body", "请求体须为有效的 JSON 对象")
		return nil, nil, false
	}
	objDec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := objDec.Token()
	if err != nil {
		httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
		return nil, nil, false
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		httpx.FailField(w, "body", "请求体须为有效的 JSON 对象")
		return nil, nil, false
	}
	fields := make(map[string]json.RawMessage)
	dups := make(map[string]bool)
	for objDec.More() {
		keyTok, err := objDec.Token()
		if err != nil {
			httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
			return nil, nil, false
		}
		key, ok := keyTok.(string)
		if !ok {
			httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
			return nil, nil, false
		}
		var val json.RawMessage
		if err := objDec.Decode(&val); err != nil {
			httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
			return nil, nil, false
		}
		if _, exists := fields[key]; exists {
			dups[key] = true
			continue
		}
		fields[key] = bytes.TrimSpace(val)
	}
	if _, err := objDec.Token(); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
		return nil, nil, false
	}
	return fields, dups, true
}

func decodeCMDBModelStringField(raw map[string]json.RawMessage, dups map[string]bool, key, label string, required bool, dst *string, fe *httpx.FieldErrors) {
	if dups[key] {
		fe.Add(key, "请求包含重复字段")
		return
	}
	val, exists := raw[key]
	if !exists || len(val) == 0 || bytes.Equal(val, []byte("null")) {
		if required {
			fe.Add(key, label+"必填")
		}
		return
	}
	var s string
	if err := json.Unmarshal(val, &s); err != nil {
		fe.Add(key, label+"须为字符串")
		return
	}
	if strings.ContainsRune(s, 0) {
		fe.Add(key, label+"不能包含空字符")
		return
	}
	trimmed := strings.TrimSpace(s)
	if required && trimmed == "" {
		fe.Add(key, label+"必填")
		return
	}
	*dst = trimmed
}

func rejectUnknownCMDBModelFields(raw map[string]json.RawMessage, fe *httpx.FieldErrors) {
	var unknown []string
	for k := range raw {
		if !allowedCMDBModelFields[k] {
			unknown = append(unknown, k)
		}
	}
	sort.Strings(unknown)
	unsafeAdded := false
	for _, k := range unknown {
		if safeCMDBModelFieldName.MatchString(k) {
			fe.Add(k, "不支持该字段")
			continue
		}
		if !unsafeAdded {
			fe.Add("body", "请求包含不支持的字段")
			unsafeAdded = true
		}
	}
}

func decodeAndValidateModelRequest(w http.ResponseWriter, r *http.Request) (CMDBModelRequest, string, int, bool) {
	raw, dups, ok := decodeStrictCMDBModelJSONObject(w, r)
	if !ok {
		return CMDBModelRequest{}, "", 0, false
	}
	var in CMDBModelRequest
	var fe httpx.FieldErrors
	decodeCMDBModelStringField(raw, dups, "code", "模型编码", true, &in.Code, &fe)
	decodeCMDBModelStringField(raw, dups, "name", "模型名称", true, &in.Name, &fe)
	decodeCMDBModelStringField(raw, dups, "groupName", "模型分组", false, &in.GroupName, &fe)
	decodeCMDBModelStringField(raw, dups, "description", "模型说明", false, &in.Description, &fe)
	rejectUnknownCMDBModelFields(raw, &fe)

	id := strings.TrimSpace(r.PathValue("id"))
	if r.Method == http.MethodPut {
		switch {
		case id == "":
			fe.Add("id", "记录编号必填")
		case strings.ContainsRune(id, 0):
			fe.Add("id", "记录编号不能包含空字符")
		}
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return CMDBModelRequest{}, "", 0, false
	}
	status := http.StatusOK
	if r.Method == http.MethodPost {
		id = store.UID()
		status = http.StatusCreated
	}
	return in, id, status, true
}

func upsertCMDBModelRecord(w http.ResponseWriter, r *http.Request, envDB *sql.DB, id string, payload CMDBModelResult) bool {
	raw, err := json.Marshal(payload)
	if err != nil {
		httpx.InternalError(w, err)
		return false
	}
	const stmt = `INSERT INTO cmdb_models AS existing (id, payload) VALUES($1, $2::jsonb)
ON CONFLICT(id) DO UPDATE SET payload=EXCLUDED.payload
 WHERE COALESCE(existing.payload->'appid','null') IN ('null','""',excluded.payload->'appid')
 AND COALESCE(existing.payload->'appId','null') IN ('null','""',excluded.payload->'appid')
 AND COALESCE(existing.payload->'envId','null') IN ('null','""',to_jsonb($3::text))
 AND COALESCE(existing.payload->'environmentId','null') IN ('null','""',to_jsonb($3::text))
 AND COALESCE(existing.payload->'projectId','null') IN ('null','""',to_jsonb($3::text))
 AND COALESCE(existing.payload->>'appid','') <> 'cmdb_system'
 AND COALESCE(existing.payload->'scope','null') NOT IN ('"0"'::jsonb, '0'::jsonb)`
	result, err := envDB.ExecContext(r.Context(), stmt, id, string(raw), r.PathValue("project"))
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
		httpx.Fail(w, http.StatusNotFound, "资产模型不存在")
		return false
	}
	return true
}

func (a V1API) handleUpsertModel(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	in, id, status, ok := decodeAndValidateModelRequest(w, r)
	if !ok {
		return
	}
	envID := r.PathValue("project")
	envDB, appID, err := a.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	payload := CMDBModelResult{
		CMDBModelRequest: in,
		UniqueID:         in.Code,
		CMDBDefinitionMeta: CMDBDefinitionMeta{
			ID:        id,
			AppID:     appID,
			UpdatedBy: actor.ID,
			UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		},
	}
	if !upsertCMDBModelRecord(w, r, envDB, id, payload) {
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
	ctx := r.Context()
	envDB, appID, err := a.OpenEnvDB(ctx, envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if strings.TrimSpace(envID) == "" || strings.TrimSpace(appID) == "" || appID == systemApp {
		httpx.Fail(w, http.StatusNotFound, "资产模型不存在")
		return
	}

	// Match every ownership alias as JSON, so a malformed or conflicting value
	// cannot be hidden by a valid alias. Old records can lack an owner. Scope
	// is an integer in the legacy model, with zero reserved for built-ins.
	const stmt = `DELETE FROM cmdb_models
 WHERE id=$1 AND jsonb_typeof(payload)='object'
 AND COALESCE(payload->'appid','null') IN ('null','""',to_jsonb($2::text))
 AND COALESCE(payload->'appId','null') IN ('null','""',to_jsonb($2::text))
 AND COALESCE(payload->'envId','null') IN ('null','""',to_jsonb($3::text))
 AND COALESCE(payload->'environmentId','null') IN ('null','""',to_jsonb($3::text))
 AND COALESCE(payload->'projectId','null') IN ('null','""',to_jsonb($3::text))
 AND (COALESCE(payload->>'scope','') = ''
      OR payload->>'scope' ~ '^[1-9][0-9]*$'
      OR (jsonb_typeof(payload->'scope')='number' AND payload->>'scope' ~ '^[1-9][0-9]*[.]0+$'))
 AND COALESCE(payload->>'uniqueId','') <> ALL(string_to_array($4,','))`
	tx, err := envDB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, stmt, id, appID, envID, strings.Join(modelBuiltins, ","))
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	n, err := res.RowsAffected()
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if n == 0 {
		httpx.Fail(w, http.StatusNotFound, "资产模型不存在")
		return
	}
	if n != 1 {
		httpx.InternalError(w, fmt.Errorf("unexpected model delete row count: %d", n))
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	a.recordAudit(ctx, envID, actor, "cmdb.model.delete", id, nil)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}

// CMDBTopologyNodeRequest describes the five inputs for a V1 topology node.
type CMDBTopologyNodeRequest struct {
	Name        string   `json:"name" label:"拓扑节点名称" required:"true" minLength:"1" pattern:"\\S" desc:"去除首尾空白后必填"`
	ParentID    string   `json:"parentId" label:"父节点编号" desc:"当前环境和应用的独立父节点编号，去除首尾空白后为空表示根节点"`
	Level       string   `json:"level" label:"节点层级" desc:"去除首尾空白，保留自定义层级"`
	HostIDs     []string `json:"hostIds" label:"主机编号列表" desc:"保留编号原文、顺序和重复项，省略或 null 返回 null，空数组返回空数组"`
	Description string   `json:"description" label:"节点说明" desc:"去除首尾空白的节点说明"`
}

// CMDBTopologyNodeResult is stored and returned without omitting empty fields.
type CMDBTopologyNodeResult struct {
	CMDBTopologyNodeRequest
	CMDBDefinitionMeta
}

func registerTopologyCreateContract() {
	const request, result = "CMDBTopologyNodeRequest", "CMDBTopologyNodeResult"
	schemas := map[string]any{}
	openapi.ReflectSchema(CMDBTopologyNodeRequest{}, schemas)
	openapi.ReflectSchema(CMDBTopologyNodeResult{}, schemas)
	for _, name := range []string{request, result} {
		schema := schemas[name].(map[string]any)
		props := schema["properties"].(map[string]any)
		schema["additionalProperties"] = false
		hosts := props["hostIds"].(map[string]any)
		hosts["type"] = []string{"array", "null"}
		item := hosts["items"].(map[string]any)
		item["minLength"], item["pattern"] = 1, `\S`
		if name == request {
			for _, key := range []string{"parentId", "level", "description"} {
				field := props[key].(map[string]any)
				field["type"], field["default"] = []string{"string", "null"}, ""
			}
		} else {
			schema["required"] = slices.Sorted(maps.Keys(props))
			props["updatedAt"].(map[string]any)["format"] = "date-time"
		}
	}
	openapi.RegisterFragment(openapi.Fragment{
		Name:    "cmdb_topology_create_v1",
		Schemas: schemas,
		Operations: map[string]openapi.OperationOverride{
			"POST /environments/{project}/cmdb/topology": {
				RequestSchema:  request,
				ResponseSchema: result,
				SuccessStatus:  "201",
				Description:    "新建当前环境的业务拓扑节点。请求体最多 64 KiB，字符串不能含空字符。可选文本省略或为 null 时按空串处理。每个主机编号须为非空白字符串。创建不保证幂等，结果未确认时请先查询。",
			},
		},
	})
}

func decodeTopologyHostIDs(value json.RawMessage, duplicate bool, fe *httpx.FieldErrors) []string {
	if duplicate {
		fe.Add("hostIds", "请求包含重复字段")
		return nil
	}
	if value == nil || bytes.Equal(value, []byte("null")) {
		return nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(value, &items); err != nil {
		fe.Add("hostIds", "主机编号列表须为字符串数组")
		return nil
	}
	ids := make([]string, len(items))
	for i, item := range items {
		key := fmt.Sprintf("hostIds[%d]", i)
		if bytes.Equal(item, []byte("null")) || json.Unmarshal(item, &ids[i]) != nil {
			fe.Add(key, "主机编号须为字符串")
			continue
		}
		definitionText(fe, key, ids[i], "主机编号", true)
	}
	return ids
}

func decodeTopologyCreate(w http.ResponseWriter, r *http.Request) (CMDBTopologyNodeRequest, bool) {
	// The catalog's strict object decoder also enforces the 64 KiB body
	// limit and reports duplicate keys before unmarshalling into a struct.
	var in CMDBTopologyNodeRequest
	raw, dups, ok := decodeStrictCMDBModelJSONObject(w, r)
	if !ok {
		return in, false
	}
	var fe httpx.FieldErrors
	decodeCMDBModelStringField(raw, dups, "name", "拓扑节点名称", true, &in.Name, &fe)
	decodeCMDBModelStringField(raw, dups, "parentId", "父节点编号", false, &in.ParentID, &fe)
	decodeCMDBModelStringField(raw, dups, "level", "节点层级", false, &in.Level, &fe)
	in.HostIDs = decodeTopologyHostIDs(raw["hostIds"], dups["hostIds"], &fe)
	decodeCMDBModelStringField(raw, dups, "description", "节点说明", false, &in.Description, &fe)
	unsafeKey := false
	for _, key := range slices.Sorted(maps.Keys(raw)) {
		switch key {
		case "name", "parentId", "level", "hostIds", "description":
			continue
		}
		if safeCMDBModelFieldName.MatchString(key) {
			fe.Add(key, "不支持该字段")
		} else if !unsafeKey {
			fe.Add("body", "请求包含不支持的字段")
			unsafeKey = true
		}
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return in, false
	}
	return in, true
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
	in, ok := decodeTopologyCreate(w, r)
	if !ok {
		return
	}
	payload := CMDBTopologyNodeResult{
		CMDBTopologyNodeRequest: in,
		CMDBDefinitionMeta: CMDBDefinitionMeta{
			ID:        store.UID(),
			AppID:     appID,
			UpdatedBy: actor.ID,
			UpdatedAt: time.Now().UTC().Format(time.RFC3339),
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	scope := topologywrite.Scope{Env: envID, App: appID, Actor: actor}
	if !scope.Run(w, r, envDB, CatalogLock, func(tx *sql.Tx) error {
		return scope.Create(r.Context(), tx, payload.ID, in.ParentID, in.Name, raw)
	}) {
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, payload)
}

type CMDBTopologyRenameRequest struct {
	Name         string `json:"name" label:"新名称" required:"true" minLength:"1" pattern:"\\S" desc:"去除首尾空白后必填"`
	ExpectedName string `json:"expectedName" label:"原名称" required:"true" minLength:"1" pattern:"\\S" desc:"上次读到的节点名称，去除首尾空白后与锁内原名比较"`
}

type CMDBTopologyRenameResult struct {
	CMDBDefinitionMeta
	Name string `json:"name" label:"节点名称" required:"true" minLength:"1" pattern:"\\S"`
}

func registerTopologyRenameContract() {
	const request, result = "CMDBTopologyRenameRequest", "CMDBTopologyRenameResult"
	schemas := map[string]any{}
	openapi.ReflectSchema(CMDBTopologyRenameRequest{}, schemas)
	openapi.ReflectSchema(CMDBTopologyRenameResult{}, schemas)
	for _, name := range []string{request, result} {
		schema := schemas[name].(map[string]any)
		props := schema["properties"].(map[string]any)
		schema["additionalProperties"] = false
		schema["required"] = slices.Sorted(maps.Keys(props))
		if name == result {
			props["updatedAt"].(map[string]any)["format"] = "date-time"
		}
	}
	openapi.RegisterFragment(openapi.Fragment{
		Name:    "cmdb_topology_rename_v1",
		Schemas: schemas,
		Operations: map[string]openapi.OperationOverride{
			"PUT /environments/{project}/cmdb/topology/{id}/name": {
				RequestSchema:  request,
				ResponseSchema: result,
				SuccessStatus:  "200",
				Description:    "重命名当前环境独立节点，正文最多 64 KiB。原名已变或名称引用可能受影响时返回 409，请先重新读取。结果未确认时不要自动重发。",
			},
		},
	})
}

func (a V1API) handleRenameTopologyNode(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	env, id := r.PathValue("project"), r.PathValue("id")
	db, app, err := a.OpenEnvDB(r.Context(), env)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	raw, dups, ok := decodeStrictCMDBModelJSONObject(w, r)
	if !ok {
		return
	}
	var in CMDBTopologyRenameRequest
	var fe httpx.FieldErrors
	decodeCMDBModelStringField(raw, dups, "name", "新名称", true, &in.Name, &fe)
	decodeCMDBModelStringField(raw, dups, "expectedName", "原名称", true, &in.ExpectedName, &fe)
	for _, key := range slices.Sorted(maps.Keys(raw)) {
		if key != "name" && key != "expectedName" {
			if !safeCMDBModelFieldName.MatchString(key) {
				key = "body"
			}
			fe.Add(key, "不支持该字段")
		}
	}
	if fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	scope := topologywrite.Scope{Env: env, App: app, Actor: actor}
	result := CMDBTopologyRenameResult{
		CMDBDefinitionMeta: CMDBDefinitionMeta{ID: id, AppID: app, UpdatedBy: actor.ID},
		Name:               in.Name,
	}
	if !scope.Run(w, r, db, CatalogLock, func(tx *sql.Tx) error {
		result.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		return scope.Rename(r.Context(), tx, id, in.ExpectedName, in.Name, result.UpdatedAt)
	}) {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, result)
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
	var in CMDBSystemAccountRequest
	if !httpx.DecodeLimit(w, r, &in, 64<<10) {
		return
	}
	in.Username = strings.TrimSpace(in.Username)
	if in.Username == "" {
		httpx.FailField(w, "username", "系统账号用户名必填")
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
