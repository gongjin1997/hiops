package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"

	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/ops"
)

func (s *Server) registerScriptRegistryRoutes(m *http.ServeMux) {
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodGet, Pattern: "/environments/{project}/ops/scripts", Permission: iam.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.listOpsScripts)
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{project}/ops/scripts", Permission: iam.PermOpsScriptWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.createOpsScript)
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodGet, Pattern: "/environments/{project}/ops/scripts/{scriptId}", Permission: iam.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.getOpsScript)
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodPut, Pattern: "/environments/{project}/ops/scripts/{scriptId}", Permission: iam.PermOpsScriptWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.updateOpsScript)
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{project}/ops/scripts/{scriptId}/actions/submit", Permission: iam.PermOpsScriptWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.submitOpsScript)
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{project}/ops/scripts/{scriptId}/actions/approve", Permission: iam.PermOpsScriptApprove, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.approveOpsScript)
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{project}/ops/scripts/{scriptId}/actions/revoke", Permission: iam.PermOpsScriptApprove, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.revokeOpsScript)
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{project}/ops/scripts/precheck", Permission: iam.PermOpsRecordRead, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.precheckOpsScript)
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{project}/ops/scripts/import-legacy", Permission: iam.PermOpsScriptApprove, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.importLegacyOpsScripts)
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{project}/ops/scripts/nodes/{nodeId}/rotate-key", Permission: iam.PermOpsScriptApprove, Scope: httpx.ScopeEnvironment, EnvParam: "project"}, s.rotateNodeScriptSigningKey)
}

func (s *Server) listOpsScripts(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.project(w, r, "viewer"); !ok {
		return
	}
	project := r.PathValue("project")
	scoped, cleanup, err := s.openStackOpsScope(r.Context(), project)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := scoped.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		fail(w, http.StatusInternalServerError, "查询脚本列表失败")
		return
	}
	defer tx.Rollback()
	items, err := ops.ListScriptsTx(r.Context(), tx, scoped.legacyAppID(), r.URL.Query().Get("q"), r.URL.Query().Get("status"))
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) getOpsScript(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.project(w, r, "viewer"); !ok {
		return
	}
	project := r.PathValue("project")
	scriptID := strings.TrimSpace(r.PathValue("scriptId"))
	scoped, cleanup, err := s.openStackOpsScope(r.Context(), project)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := scoped.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		fail(w, http.StatusInternalServerError, "查询脚本详情失败")
		return
	}
	defer tx.Rollback()
	rec, err := ops.GetScriptTx(r.Context(), tx, scoped.legacyAppID(), scriptID)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) createOpsScript(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	var in ops.ScriptMutationInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
		fail(w, http.StatusBadRequest, "脚本请求格式无效")
		return
	}
	scoped, cleanup, err := s.openStackOpsScope(r.Context(), project)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := scoped.DB.BeginTx(r.Context(), nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "创建脚本失败")
		return
	}
	defer tx.Rollback()
	rec, err := ops.CreateScriptTx(r.Context(), tx, scoped.legacyAppID(), actor.ID, in)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "提交脚本创建失败")
		return
	}
	_ = s.auditPlatformEvent(r.Context(), project, actor.ID, "ops.script.create", rec.ID)
	writeJSON(w, http.StatusCreated, rec)
}

func (s *Server) updateOpsScript(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	scriptID := strings.TrimSpace(r.PathValue("scriptId"))
	var in ops.ScriptMutationInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
		fail(w, http.StatusBadRequest, "脚本更新格式无效")
		return
	}
	scoped, cleanup, err := s.openStackOpsScope(r.Context(), project)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := scoped.DB.BeginTx(r.Context(), nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "更新脚本失败")
		return
	}
	defer tx.Rollback()
	rec, err := ops.UpdateScriptTx(r.Context(), tx, scoped.legacyAppID(), scriptID, actor.ID, in)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "提交脚本更新失败")
		return
	}
	_ = s.auditPlatformEvent(r.Context(), project, actor.ID, "ops.script.update", rec.ID)
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) submitOpsScript(w http.ResponseWriter, r *http.Request) {
	s.runOpsScriptTransition(w, r, "operator", "ops.script.submit", ops.SubmitScriptTx)
}

func (s *Server) approveOpsScript(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "admin")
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
	scoped, cleanup, err := s.openStackOpsScope(r.Context(), project)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := scoped.DB.BeginTx(r.Context(), nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "脚本状态变更失败")
		return
	}
	defer tx.Rollback()
	rec, err := ops.ApproveScriptWithDigestTx(r.Context(), tx, scoped.legacyAppID(), scriptID, actor.ID, body.Comment, body.Digest)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "提交脚本状态变更失败")
		return
	}
	_ = s.auditPlatformEvent(r.Context(), project, actor.ID, "ops.script.approve", rec.ID)
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) revokeOpsScript(w http.ResponseWriter, r *http.Request) {
	s.runOpsScriptTransition(w, r, "admin", "ops.script.revoke", ops.RevokeScriptTx)
}

func (s *Server) runOpsScriptTransition(
	w http.ResponseWriter,
	r *http.Request,
	minRole, auditAction string,
	fn func(ctx context.Context, tx *sql.Tx, app, id, actor, comment string) (ops.ScriptRecord, error),
) {
	actor, ok := s.project(w, r, minRole)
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
	scoped, cleanup, err := s.openStackOpsScope(r.Context(), project)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := scoped.DB.BeginTx(r.Context(), nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "脚本状态变更失败")
		return
	}
	defer tx.Rollback()
	rec, err := fn(r.Context(), tx, scoped.legacyAppID(), scriptID, actor.ID, body.Comment)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "提交脚本状态变更失败")
		return
	}
	_ = s.auditPlatformEvent(r.Context(), project, actor.ID, auditAction, rec.ID)
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) precheckOpsScript(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.project(w, r, "viewer"); !ok {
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
		fail(w, http.StatusBadRequest, "预检请求格式无效")
		return
	}
	scoped, cleanup, err := s.openStackOpsScope(r.Context(), project)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := scoped.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		fail(w, http.StatusInternalServerError, "执行脚本预检失败")
		return
	}
	defer tx.Rollback()
	result, err := ops.PrecheckScriptTargetsTx(r.Context(), tx, project, scoped.legacyAppID(), body.ScriptID, body.ScriptType, body.Content, body.TargetHosts)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) importLegacyOpsScripts(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "admin")
	if !ok {
		return
	}
	project := r.PathValue("project")
	var body struct {
		Entries json.RawMessage `json:"entries"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&body); err != nil || len(body.Entries) == 0 {
		fail(w, http.StatusBadRequest, "历史登记脚本导入数据格式无效")
		return
	}
	scoped, cleanup, err := s.openStackOpsScope(r.Context(), project)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := scoped.DB.BeginTx(r.Context(), nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "导入历史脚本登记失败")
		return
	}
	defer tx.Rollback()
	// HTTP import only accepts inline content (no arbitrary server filesystem reads).
	result, err := ops.ImportLegacyNodeScriptRegistryTx(r.Context(), tx, scoped.legacyAppID(), actor.ID, body.Entries, nil)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	if err := ops.MarkLegacyScriptsImportedTx(r.Context(), tx, project); err != nil {
		respondReleaseError(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "提交历史脚本导入失败")
		return
	}
	_ = s.auditPlatformEvent(r.Context(), project, actor.ID, "ops.script.import_legacy", project)
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) rotateNodeScriptSigningKey(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "admin")
	if !ok {
		return
	}
	project := r.PathValue("project")
	nodeID := strings.TrimSpace(r.PathValue("nodeId"))
	if nodeID == "" {
		fail(w, http.StatusBadRequest, "缺少节点编号")
		return
	}
	res, err := s.opsService().RotateNodeScriptSigningKey(r.Context(), project, nodeID)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	_ = s.auditPlatformEvent(r.Context(), project, actor.ID, "ops.script.rotate_node_key", nodeID)
	writeJSON(w, http.StatusOK, res)
}
