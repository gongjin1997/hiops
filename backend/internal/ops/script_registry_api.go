package ops

import (
	"context"
	"database/sql"
	"net/http"
	"strings"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/ops/scriptread"
)

// OpsScriptRevokeRequest is the optional request payload for POST
// /environments/{environment}/ops/scripts/{scriptId}/actions/revoke (P5-24 G01).
type OpsScriptRevokeRequest struct {
	Comment string `json:"comment,omitempty" label:"撤销说明" desc:"撤销脚本登记的原因说明"`
}

// OpsScriptPrecheckRequest is the request payload for POST
// /environments/{environment}/ops/scripts/precheck (P5-24 G01).
type OpsScriptPrecheckRequest struct {
	ScriptID    string   `json:"scriptId,omitempty" label:"脚本编号" desc:"按脚本仓库编号预检；与脚本内容二选一"`
	ScriptType  string   `json:"scriptType,omitempty" label:"脚本类型" desc:"按脚本文本预检时的脚本类型" enum:"shell,python"`
	Content     string   `json:"content,omitempty" label:"脚本内容" desc:"按脚本内容匹配已登记记录时传入"`
	TargetHosts []string `json:"targetHosts" label:"目标主机列表" desc:"待核对签名缓存同步状态的目标主机名列表"`
}

func init() {
	schemas := map[string]any{}
	openapi.ReflectSchema(OpsScriptMutationRequest{}, schemas)
	openapi.ReflectSchema(OpsScriptRevokeRequest{}, schemas)
	const base = "/environments/{environment}/ops/scripts"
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

	ProjectAuth func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool)
	OpenEnvDB   func(context.Context, string) (*sql.DB, error)
}

type ScriptList struct {
	Items []ScriptRecord `json:"items" label:"脚本" required:"true"`
}

func (a ScriptRegistryAPI) RegisterRoutes(m *http.ServeMux) {
	reg := func(spec httpx.RouteSpec, h http.HandlerFunc) {
		httpx.RegisterAPI(m, a.Routes, spec, h)
	}
	reg(httpx.RouteSpec{Method: http.MethodGet, Pattern: "/environments/{environment}/ops/scripts", Response: ScriptList{}, Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, Tag: "ops", Summary: "查询脚本仓库列表"}, a.listOpsScripts)
	scriptread.RegisterCandidates(reg, a.ProjectAuth, a.OpenEnvDB)
	reg(httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{environment}/ops/scripts", Response: ScriptRecord{}, Permission: perm.PermOpsScriptWrite, Scope: httpx.ScopeEnvironment, Tag: "ops", Summary: "新建并登记脚本", Request: OpsScriptMutationRequest{}}, a.saveOpsScript)
	reg(httpx.RouteSpec{Method: http.MethodGet, Pattern: "/environments/{environment}/ops/scripts/{scriptId}", Response: ScriptRecord{}, Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, Tag: "ops", Summary: "查询脚本详情"}, a.getOpsScript)
	scriptread.RegisterNodeStatus(reg, a.ProjectAuth, a.OpenEnvDB)
	reg(httpx.RouteSpec{Method: http.MethodPut, Pattern: "/environments/{environment}/ops/scripts/{scriptId}", Response: ScriptRecord{}, Permission: perm.PermOpsScriptWrite, Scope: httpx.ScopeEnvironment, Tag: "ops", Summary: "更新并重新登记脚本", Request: OpsScriptMutationRequest{}}, a.saveOpsScript)
	reg(httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{environment}/ops/scripts/{scriptId}/actions/revoke", Response: ScriptRecord{}, Permission: perm.PermOpsScriptWrite, Scope: httpx.ScopeEnvironment, Tag: "ops", Summary: "撤销已登记脚本", Request: OpsScriptRevokeRequest{}}, a.revokeOpsScript)
	reg(httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{environment}/ops/scripts/precheck", Response: ScriptPrecheckResult{}, Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, Tag: "ops", Summary: "预检目标主机脚本同步状态", Request: OpsScriptPrecheckRequest{}}, a.precheckOpsScript)
	reg(httpx.RouteSpec{NoRequestBody: true, Method: http.MethodPost, Pattern: "/environments/{environment}/ops/scripts/nodes/{nodeId}/rotate-key", Permission: perm.PermNodeAgentWrite, Scope: httpx.ScopeEnvironment, Tag: "ops", Summary: "轮换节点脚本签名密钥"}, a.rotateNodeScriptSigningKey)
}

func (a ScriptRegistryAPI) begin(w http.ResponseWriter, r *http.Request, readOnly bool) (*sql.Tx, bool) {
	db, err := a.OpenEnvDB(r.Context(), r.PathValue("environment"))
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return nil, false
	}
	tx, err := db.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: readOnly})
	if err != nil {
		httpx.InternalError(w, err)
		return nil, false
	}
	return tx, true
}

func (a ScriptRegistryAPI) listOpsScripts(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	tx, ok := a.begin(w, r, true)
	if !ok {
		return
	}
	defer tx.Rollback()
	query := r.URL.Query()
	items, err := ListScriptsTx(r.Context(), tx, r.PathValue("environment"), query.Get("q"), query.Get("status"))
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, ScriptList{Items: items})
}

func (a ScriptRegistryAPI) getOpsScript(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	tx, ok := a.begin(w, r, true)
	if !ok {
		return
	}
	defer tx.Rollback()
	rec, err := GetScriptTx(r.Context(), tx, r.PathValue("environment"), strings.TrimSpace(r.PathValue("scriptId")))
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rec)
}

func (a ScriptRegistryAPI) saveOpsScript(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var in OpsScriptMutationRequest
	if !httpx.DecodeLimit(w, r, &in, 1<<20) {
		return
	}
	if fe := in.normalize(); fe.Any() {
		httpx.FailFields(w, fe.List())
		return
	}
	id, action, status := "", "ops.script.create", http.StatusCreated
	if r.Method == http.MethodPut {
		id = strings.TrimSpace(r.PathValue("scriptId"))
		if id == "" {
			httpx.Fail(w, http.StatusBadRequest, "脚本编号不能为空")
			return
		}
		action, status = "ops.script.update", http.StatusOK
	}
	tx, ok := a.begin(w, r, false)
	if !ok {
		return
	}
	defer tx.Rollback()
	rec, err := saveScriptTx(r.Context(), tx, r.PathValue("environment"), id, actor.ID, in)
	writeScriptResult(w, r, tx, actor.ID, action, status, rec, err)
}

func (a ScriptRegistryAPI) revokeOpsScript(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	body, ok := httpx.ReadJSONObject(w, r, 64<<10, true)
	if !ok {
		return
	}
	body.Only("comment")
	comment, valid := body.Text("comment", "撤销说明须为字符串")
	if body.Has("comment") && !valid && !body.Bad("comment") {
		body.Reject("comment", "撤销说明须为字符串")
	}
	if !body.OK(w) {
		return
	}
	tx, ok := a.begin(w, r, false)
	if !ok {
		return
	}
	defer tx.Rollback()
	rec, err := revokeScriptTx(r.Context(), tx, r.PathValue("environment"), strings.TrimSpace(r.PathValue("scriptId")), actor.ID, comment)
	writeScriptResult(w, r, tx, actor.ID, "ops.script.revoke", http.StatusOK, rec, err)
}

func writeScriptResult(w http.ResponseWriter, r *http.Request, tx *sql.Tx, actor, action string, status int, rec ScriptRecord, err error) {
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	if err := audit.RecordEnvSimple(r.Context(), tx, r.PathValue("environment"), actor, action, rec.ID); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, status, rec)
}

func (a ScriptRegistryAPI) precheckOpsScript(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	var body OpsScriptPrecheckRequest
	if !httpx.DecodeLimit(w, r, &body, 1<<20) {
		return
	}
	tx, ok := a.begin(w, r, true)
	if !ok {
		return
	}
	defer tx.Rollback()
	result, err := PrecheckScriptTargetsTx(r.Context(), tx, r.PathValue("environment"), body.ScriptID, body.ScriptType, body.Content, body.TargetHosts)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, result)
}

func (a ScriptRegistryAPI) rotateNodeScriptSigningKey(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "admin")
	if !ok {
		return
	}
	project := r.PathValue("environment")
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
