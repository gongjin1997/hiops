package ops

import (
	"database/sql"
	"net/http"
	"strings"

	"hiops/internal/artifact"
	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/ops/scriptread"
)

// OpsScriptRevokeRequest is the optional request payload for POST
// /environments/{environment}/ops/scripts/{scriptId}/actions/revoke (P5-24 G01).
type OpsScriptRevokeRequest struct {
	Revision int64  `json:"revision" label:"所选脚本修订号" required:"true" min:"1"`
	Comment  string `json:"comment,omitempty" label:"撤销说明" desc:"撤销脚本登记的原因说明"`
}

type OpsScriptMutationRequest struct {
	ScriptSettings
	UploadID string `json:"uploadId" label:"脚本文件上传编号" desc:"从本环境脚本上传接口取得，内容需为非空 UTF-8 文本" required:"true"`
}

type OpsScriptUpdateRequest struct {
	ScriptSettings
	UploadID string `json:"uploadId,omitempty" label:"脚本文件上传编号" desc:"不替换正文时省略，保留所选修订的文件"`
	Revision int64  `json:"revision" label:"编辑时的脚本修订号" required:"true" min:"1"`
}

type OpsScriptPrecheckRequest struct {
	ScriptID    string   `json:"scriptId" label:"脚本编号" required:"true"`
	TargetHosts []string `json:"targetHosts" label:"目标主机列表" required:"true" desc:"按选择顺序核对节点的脚本登记状态"`
}

func init() {
	openapi.RegisterFragment(openapi.Fragment{
		Name: "ops_script_registry_v1",
		Operations: map[string]openapi.OperationOverride{
			"POST /environments/{environment}/ops/scripts": {SuccessStatus: "201"},
		},
	})
}

// ScriptRegistryAPI serves the environment-scoped script registry HTTP endpoints.
type ScriptRegistryAPI struct {
	Ops    *Service
	Routes *httpx.RouteRegistry

	ProjectAuth httpx.ProjectAuth
}

type ScriptList struct {
	Items []ScriptSummary `json:"items" label:"脚本登记和参数声明" required:"true"`
}

func (a ScriptRegistryAPI) RegisterRoutes(m *http.ServeMux) {
	reg := func(spec httpx.RouteSpec, h http.HandlerFunc) {
		httpx.RegisterAPI(m, a.Routes, spec, h)
	}
	reg(httpx.RouteSpec{Method: http.MethodGet, Pattern: "/environments/{environment}/ops/scripts", Response: ScriptList{}, Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, Tag: "ops", Summary: "查询脚本仓库列表"}, a.listOpsScripts)
	scriptread.Register(reg, a.ProjectAuth, a.Ops.DB)
	a.fileRoutes(m)
	reg(httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{environment}/ops/scripts", Response: ScriptSummary{}, Permission: perm.PermOpsScriptWrite, Scope: httpx.ScopeEnvironment, Tag: "ops", Summary: "新建并登记脚本", Request: OpsScriptMutationRequest{}}, a.saveOpsScript)
	reg(httpx.RouteSpec{Method: http.MethodGet, Pattern: "/environments/{environment}/ops/scripts/{scriptId}", Response: ScriptSummary{}, Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, Tag: "ops", Summary: "查询脚本详情"}, a.getOpsScript)
	reg(httpx.RouteSpec{Method: http.MethodPut, Pattern: "/environments/{environment}/ops/scripts/{scriptId}", Response: ScriptSummary{}, Permission: perm.PermOpsScriptWrite, Scope: httpx.ScopeEnvironment, Tag: "ops", Summary: "更新并重新登记脚本", Request: OpsScriptUpdateRequest{}}, a.saveOpsScript)
	reg(httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{environment}/ops/scripts/{scriptId}/actions/revoke", Response: ScriptSummary{}, Permission: perm.PermOpsScriptWrite, Scope: httpx.ScopeEnvironment, Tag: "ops", Summary: "撤销已登记脚本", Request: OpsScriptRevokeRequest{}}, a.revokeOpsScript)
	reg(httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{environment}/ops/scripts/precheck", Response: ScriptPrecheckResult{}, Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, Tag: "ops", Summary: "预检目标主机脚本同步状态", Request: OpsScriptPrecheckRequest{}}, a.precheckOpsScript)
	reg(httpx.RouteSpec{NoRequestBody: true, Method: http.MethodPost, Pattern: "/environments/{environment}/ops/scripts/nodes/{nodeId}/rotate-key", Permission: perm.PermNodeAgentWrite, Scope: httpx.ScopeEnvironment, Tag: "ops", Summary: "轮换节点脚本签名密钥"}, a.rotateNodeScriptSigningKey)
}

func (a ScriptRegistryAPI) begin(w http.ResponseWriter, r *http.Request, readOnly bool) (*sql.Tx, bool) {
	tx, err := a.Ops.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: readOnly})
	if err != nil {
		httpx.InternalError(w, err)
		return nil, false
	}
	return tx, true
}

func (a ScriptRegistryAPI) listOpsScripts(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.ProjectAuth(w, r, perm.LevelRead); !ok {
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
	if _, ok := a.ProjectAuth(w, r, perm.LevelRead); !ok {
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
	actor, ok := a.ProjectAuth(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	var in OpsScriptUpdateRequest
	if r.Method == http.MethodPut {
		if !httpx.DecodeLimit(w, r, &in, 1<<20) {
			return
		}
	} else {
		var create OpsScriptMutationRequest
		if !httpx.DecodeLimit(w, r, &create, 1<<20) {
			return
		}
		in.ScriptSettings, in.UploadID = create.ScriptSettings, create.UploadID
	}
	fe := in.Normalize()
	if r.Method == http.MethodPost && in.UploadID == "" {
		fe.Add("uploadId", "请先上传脚本文件或填写脚本内容")
	}
	if r.Method == http.MethodPut && in.Revision < 1 {
		fe.Add("revision", "请刷新后再编辑脚本")
	}
	if fe.Any() {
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
	ctx, env := r.Context(), r.PathValue("environment")
	if err := httpx.AuthorizeChange(ctx, tx, env, actor.ID, perm.LevelOperate); err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	var file scriptread.File
	if in.UploadID != "" {
		uploaded, err := artifact.Publish(ctx, tx, scriptOwner(env, actor.ID), in.UploadID)
		if err != nil {
			artifact.RespondError(w, err)
			return
		}
		if !uploaded.Nonblank {
			httpx.FailField(w, "uploadId", "请提供非空且不含空字节的 UTF-8 脚本")
			return
		}
		file = scriptread.File{ID: uploaded.ID, Scope: env, Size: uploaded.Size, Digest: uploaded.SHA256}
	}
	rec, err := saveScriptTx(ctx, tx, env, id, actor.ID, a.Ops.CredentialKey, file, in)
	writeScriptResult(w, r, tx, actor.ID, action, status, rec, err)
}

func (a ScriptRegistryAPI) revokeOpsScript(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, perm.LevelOperate)
	if !ok {
		return
	}
	body, ok := httpx.ReadJSONObject(w, r, 64<<10, true)
	if !ok {
		return
	}
	body.Only("comment", "revision")
	revision, _ := httpx.JSONField[int64](body, "revision", "修订号须为正整数")
	if revision < 1 && !body.Bad("revision") {
		body.Reject("revision", "请刷新后重新选择要停用的脚本")
	}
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
	rec, err := revokeScriptTx(r.Context(), tx, r.PathValue("environment"), strings.TrimSpace(r.PathValue("scriptId")), actor.ID, OpsScriptRevokeRequest{Revision: revision, Comment: comment})
	writeScriptResult(w, r, tx, actor.ID, "ops.script.revoke", http.StatusOK, rec, err)
}

func writeScriptResult(w http.ResponseWriter, r *http.Request, tx *sql.Tx, actor, action string, status int, rec ScriptSummary, err error) {
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	if err := audit.Record(r.Context(), tx, r.PathValue("environment"), actor, action, rec.ID); err != nil {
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
	if _, ok := a.ProjectAuth(w, r, perm.LevelRead); !ok {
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
	result, err := PrecheckScriptTargetsTx(r.Context(), tx, r.PathValue("environment"), body.ScriptID, body.TargetHosts)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, result)
}

func (a ScriptRegistryAPI) rotateNodeScriptSigningKey(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, perm.LevelManage)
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
