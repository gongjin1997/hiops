package ops

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/ops/scriptread"
)

// OpsScriptRevokeRequest is the optional request payload for POST
// /environments/{project}/ops/scripts/{scriptId}/actions/revoke (P5-24 G01).
type OpsScriptRevokeRequest struct {
	Comment string `json:"comment,omitempty" label:"撤销说明" desc:"撤销脚本登记的原因说明"`
}

// OpsScriptPrecheckRequest is the request payload for POST
// /environments/{project}/ops/scripts/precheck (P5-24 G01).
type OpsScriptPrecheckRequest struct {
	ScriptID    string   `json:"scriptId,omitempty" label:"脚本编号" desc:"按脚本仓库编号预检；与脚本内容二选一"`
	ScriptType  string   `json:"scriptType,omitempty" label:"脚本类型" desc:"按脚本文本预检时的脚本类型" enum:"shell,python"`
	Content     string   `json:"content,omitempty" label:"脚本内容" desc:"按脚本内容匹配已登记记录时传入"`
	TargetHosts []string `json:"targetHosts" label:"目标主机列表" desc:"待核对签名缓存同步状态的目标主机名列表"`
}

// OpsLegacyScriptImportRequest is the request payload for POST
// /environments/{project}/ops/scripts/import-legacy (P5-24 G01).
type OpsLegacyScriptImportRequest struct {
	Entries []OpsLegacyScriptEntry `json:"entries" label:"历史脚本登记条目" desc:"待迁移导入的历史节点脚本登记数组，单次最多 256 条" required:"true"`
}

func init() {
	schemas := map[string]any{}
	openapi.ReflectSchema(OpsScriptMutationRequest{}, schemas)
	openapi.ReflectSchema(OpsScriptRevokeRequest{}, schemas)
	const base = "/environments/{project}/ops/scripts"
	openapi.RegisterFragment(openapi.Fragment{
		Name:    "ops_script_registry_v1",
		Schemas: schemas,
		Operations: map[string]openapi.OperationOverride{
			"POST " + base:                                {RequestSchema: "OpsScriptMutationRequest", SuccessStatus: "201"},
			"PUT " + base + "/{scriptId}":                 {RequestSchema: "OpsScriptMutationRequest"},
			"POST " + base + "/{scriptId}/actions/revoke": {RequestSchema: "OpsScriptRevokeRequest", RequestBodyOptional: true},
		},
	})
}

// ScriptRegistryAPI serves the environment-scoped script registry HTTP endpoints.
type ScriptRegistryAPI struct {
	Ops    *Service
	Routes *httpx.RouteRegistry

	ProjectAuth  func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool)
	OpenEnvScope func(ctx context.Context, project string) (*sql.DB, string, func(), error)
}

func (a ScriptRegistryAPI) RegisterRoutes(m *http.ServeMux) {
	reg := func(spec httpx.RouteSpec, h http.HandlerFunc) {
		httpx.RegisterAPI(m, a.Routes, spec, h)
	}
	reg(httpx.RouteSpec{Method: http.MethodGet, Pattern: "/environments/{project}/ops/scripts", Response: struct {
		Items []ScriptRecord `json:"items"`
	}{}, Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "ops", Summary: "查询脚本仓库列表"}, a.listOpsScripts)
	scriptread.RegisterCandidates(reg, a.ProjectAuth, a.OpenEnvScope)
	reg(httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{project}/ops/scripts", Response: ScriptRecord{}, Permission: perm.PermOpsScriptWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "ops", Summary: "新建并登记脚本", Request: OpsScriptMutationRequest{}}, a.createOpsScript)
	reg(httpx.RouteSpec{Method: http.MethodGet, Pattern: "/environments/{project}/ops/scripts/{scriptId}", Response: ScriptRecord{}, Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "ops", Summary: "查询脚本详情"}, a.getOpsScript)
	scriptread.RegisterNodeStatus(reg, a.ProjectAuth, a.OpenEnvScope)
	reg(httpx.RouteSpec{Method: http.MethodPut, Pattern: "/environments/{project}/ops/scripts/{scriptId}", Response: ScriptRecord{}, Permission: perm.PermOpsScriptWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "ops", Summary: "更新并重新登记脚本", Request: OpsScriptMutationRequest{}}, a.updateOpsScript)
	reg(httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{project}/ops/scripts/{scriptId}/actions/revoke", Response: ScriptRecord{}, Permission: perm.PermOpsScriptWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "ops", Summary: "撤销已登记脚本", Request: OpsScriptRevokeRequest{}}, a.revokeOpsScript)
	reg(httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{project}/ops/scripts/precheck", Response: ScriptPrecheckResult{}, Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "ops", Summary: "预检目标主机脚本同步状态", Request: OpsScriptPrecheckRequest{}}, a.precheckOpsScript)
	reg(httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{project}/ops/scripts/import-legacy", Response: LegacyImportResult{}, Permission: perm.PermOpsScriptWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "ops", Summary: "导入节点历史登记脚本", Request: OpsLegacyScriptImportRequest{}}, a.importLegacyOpsScripts)
	reg(httpx.RouteSpec{NoRequestBody: true, Method: http.MethodPost, Pattern: "/environments/{project}/ops/scripts/nodes/{nodeId}/rotate-key", Permission: perm.PermNodeAgentWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "ops", Summary: "轮换节点脚本签名密钥"}, a.rotateNodeScriptSigningKey)
}

func (a ScriptRegistryAPI) listOpsScripts(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	project := r.PathValue("project")
	db, appID, cleanup, err := a.OpenEnvScope(r.Context(), project)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := db.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "查询脚本列表失败")
		return
	}
	defer tx.Rollback()
	items, err := ListScriptsTx(r.Context(), tx, appID, r.URL.Query().Get("q"), r.URL.Query().Get("status"))
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a ScriptRegistryAPI) getOpsScript(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	project := r.PathValue("project")
	scriptID := strings.TrimSpace(r.PathValue("scriptId"))
	db, appID, cleanup, err := a.OpenEnvScope(r.Context(), project)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := db.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "查询脚本详情失败")
		return
	}
	defer tx.Rollback()
	rec, err := GetScriptTx(r.Context(), tx, appID, scriptID)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rec)
}

func (a ScriptRegistryAPI) createOpsScript(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	var in OpsScriptMutationRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "脚本请求格式无效")
		return
	}
	if fe := validateScriptMutationFields(in); fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	db, appID, cleanup, err := a.OpenEnvScope(r.Context(), project)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := db.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "创建脚本失败")
		return
	}
	defer tx.Rollback()
	rec, err := CreateScriptTx(r.Context(), tx, appID, actor.ID, in)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	if err := audit.RecordEnvSimple(r.Context(), tx, project, actor.ID, "ops.script.create", rec.ID); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "记录脚本创建审计失败")
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "提交脚本创建失败")
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, rec)
}

func (a ScriptRegistryAPI) updateOpsScript(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	scriptID := strings.TrimSpace(r.PathValue("scriptId"))
	var in OpsScriptMutationRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "脚本更新格式无效")
		return
	}
	if fe := validateScriptMutationFields(in); fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	db, appID, cleanup, err := a.OpenEnvScope(r.Context(), project)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := db.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "更新脚本失败")
		return
	}
	defer tx.Rollback()
	rec, err := UpdateScriptTx(r.Context(), tx, appID, scriptID, actor.ID, in)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	if err := audit.RecordEnvSimple(r.Context(), tx, project, actor.ID, "ops.script.update", rec.ID); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "记录脚本更新审计失败")
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "提交脚本更新失败")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rec)
}

func (a ScriptRegistryAPI) revokeOpsScript(w http.ResponseWriter, r *http.Request) {
	a.runOpsScriptTransition(w, r, "operator", "ops.script.revoke", RevokeScriptTx)
}

func (a ScriptRegistryAPI) runOpsScriptTransition(
	w http.ResponseWriter,
	r *http.Request,
	minRole, auditAction string,
	fn func(ctx context.Context, tx *sql.Tx, app, id, actor, comment string) (ScriptRecord, error),
) {
	actor, ok := a.ProjectAuth(w, r, minRole)
	if !ok {
		return
	}
	project := r.PathValue("project")
	scriptID := strings.TrimSpace(r.PathValue("scriptId"))
	var body OpsScriptRevokeRequest
	if r.Body != nil {
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body)
	}
	db, appID, cleanup, err := a.OpenEnvScope(r.Context(), project)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := db.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "脚本状态变更失败")
		return
	}
	defer tx.Rollback()
	rec, err := fn(r.Context(), tx, appID, scriptID, actor.ID, body.Comment)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	if err := audit.RecordEnvSimple(r.Context(), tx, project, actor.ID, auditAction, rec.ID); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "记录脚本状态变更审计失败")
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "提交脚本状态变更失败")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rec)
}

func (a ScriptRegistryAPI) precheckOpsScript(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	project := r.PathValue("project")
	var body OpsScriptPrecheckRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "预检请求格式无效")
		return
	}
	db, appID, cleanup, err := a.OpenEnvScope(r.Context(), project)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := db.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "执行脚本预检失败")
		return
	}
	defer tx.Rollback()
	result, err := PrecheckScriptTargetsTx(r.Context(), tx, project, appID, body.ScriptID, body.ScriptType, body.Content, body.TargetHosts)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, result)
}

func (a ScriptRegistryAPI) importLegacyOpsScripts(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	var body struct {
		Entries json.RawMessage `json:"entries"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&body); err != nil || len(body.Entries) == 0 {
		httpx.Fail(w, http.StatusBadRequest, "历史登记脚本导入数据格式无效")
		return
	}
	db, appID, cleanup, err := a.OpenEnvScope(r.Context(), project)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := db.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "导入历史脚本登记失败")
		return
	}
	defer tx.Rollback()
	// HTTP import only accepts inline content (no arbitrary server filesystem reads).
	result, err := ImportLegacyNodeScriptRegistryTx(r.Context(), tx, appID, actor.ID, body.Entries, nil)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	if err := MarkLegacyScriptsImportedTx(r.Context(), tx, project); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	if err := audit.RecordEnvSimple(r.Context(), tx, project, actor.ID, "ops.script.import_legacy", project); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "记录历史脚本导入审计失败")
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "提交历史脚本导入失败")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, result)
}

func (a ScriptRegistryAPI) rotateNodeScriptSigningKey(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "admin")
	if !ok {
		return
	}
	project := r.PathValue("project")
	nodeID := strings.TrimSpace(r.PathValue("nodeId"))
	if nodeID == "" {
		httpx.Fail(w, http.StatusBadRequest, "缺少节点编号")
		return
	}
	res, err := a.Ops.RotateNodeScriptSigningKey(r.Context(), project, nodeID, actor.ID)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, res)
}
