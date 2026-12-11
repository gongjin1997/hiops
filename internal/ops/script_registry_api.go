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
)

// ScriptRegistryAPI serves the environment-scoped script registry HTTP endpoints.
type ScriptRegistryAPI struct {
	Ops               *Service
	Routes            *httpx.RouteRegistry
	LegacyAPIV1Prefix string
	ProjectAuth       func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool)
	OpenEnvScope      func(ctx context.Context, project string) (*sql.DB, string, func(), error)
}

func (a ScriptRegistryAPI) RegisterRoutes(m *http.ServeMux) {
	reg := func(spec httpx.RouteSpec, h http.HandlerFunc) {
		httpx.RegisterAPI(m, a.Routes, a.LegacyAPIV1Prefix, spec, h)
	}
	reg(httpx.RouteSpec{Method: http.MethodGet, Pattern: "/environments/{project}/ops/scripts", Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, a.listOpsScripts)
	reg(httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{project}/ops/scripts", Permission: perm.PermOpsScriptWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, a.createOpsScript)
	reg(httpx.RouteSpec{Method: http.MethodGet, Pattern: "/environments/{project}/ops/scripts/{scriptId}", Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, a.getOpsScript)
	reg(httpx.RouteSpec{Method: http.MethodPut, Pattern: "/environments/{project}/ops/scripts/{scriptId}", Permission: perm.PermOpsScriptWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, a.updateOpsScript)
	reg(httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{project}/ops/scripts/{scriptId}/actions/submit", Permission: perm.PermOpsScriptWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, a.submitOpsScript)
	reg(httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{project}/ops/scripts/{scriptId}/actions/approve", Permission: perm.PermOpsScriptApprove, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, a.approveOpsScript)
	reg(httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{project}/ops/scripts/{scriptId}/actions/revoke", Permission: perm.PermOpsScriptApprove, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, a.revokeOpsScript)
	reg(httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{project}/ops/scripts/precheck", Permission: perm.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, a.precheckOpsScript)
	reg(httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{project}/ops/scripts/import-legacy", Permission: perm.PermOpsScriptApprove, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, a.importLegacyOpsScripts)
	reg(httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{project}/ops/scripts/nodes/{nodeId}/rotate-key", Permission: perm.PermOpsScriptApprove, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, a.rotateNodeScriptSigningKey)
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
	var in ScriptMutationInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "脚本请求格式无效")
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
	var in ScriptMutationInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "脚本更新格式无效")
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

func (a ScriptRegistryAPI) submitOpsScript(w http.ResponseWriter, r *http.Request) {
	a.runOpsScriptTransition(w, r, "operator", "ops.script.submit", SubmitScriptTx)
}

func (a ScriptRegistryAPI) approveOpsScript(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "admin")
	if !ok {
		return
	}
	project := r.PathValue("project")
	scriptID := strings.TrimSpace(r.PathValue("scriptId"))
	var body struct {
		Comment string `json:"comment"`
		Digest  string `json:"sha256"`
	}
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
	rec, err := ApproveScriptWithDigestTx(r.Context(), tx, appID, scriptID, actor.ID, body.Comment, body.Digest)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	if err := audit.RecordEnvSimple(r.Context(), tx, project, actor.ID, "ops.script.approve", rec.ID); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "记录脚本批准审计失败")
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "提交脚本状态变更失败")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, rec)
}

func (a ScriptRegistryAPI) revokeOpsScript(w http.ResponseWriter, r *http.Request) {
	a.runOpsScriptTransition(w, r, "admin", "ops.script.revoke", RevokeScriptTx)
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
	var body struct {
		Comment string `json:"comment"`
	}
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
	var body struct {
		ScriptID    string   `json:"scriptId"`
		ScriptType  string   `json:"scriptType"`
		Content     string   `json:"content"`
		TargetHosts []string `json:"targetHosts"`
	}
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
	actor, ok := a.ProjectAuth(w, r, "admin")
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
