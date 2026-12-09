package app

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"

	"hiops/internal/deploy"
)

func (s *Server) registerAPICallRulesRoutes(m *http.ServeMux) {
	handleAPI(m, http.MethodGet, "/environments/{project}/api-call-rules", s.listAPICallRules)
	handleAPI(m, http.MethodPost, "/environments/{project}/api-call-rules", s.createAPICallRule)
	handleAPI(m, http.MethodPut, "/environments/{project}/api-call-rules/{ruleId}", s.updateAPICallRule)
	handleAPI(m, http.MethodDelete, "/environments/{project}/api-call-rules/{ruleId}", s.deleteAPICallRule)
}

func (s *Server) listAPICallRules(w http.ResponseWriter, r *http.Request) {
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
		fail(w, http.StatusInternalServerError, "查询接口调用规则失败")
		return
	}
	defer tx.Rollback()
	items, err := deploy.ListAPICallRulesTx(r.Context(), tx, scoped.legacyAppID())
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) createAPICallRule(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "admin")
	if !ok {
		return
	}
	project := r.PathValue("project")
	var in deploy.APICallRuleInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&in); err != nil {
		fail(w, http.StatusBadRequest, "接口调用规则请求格式无效")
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
		fail(w, http.StatusInternalServerError, "创建接口调用规则失败")
		return
	}
	defer tx.Rollback()
	rule, err := deploy.CreateAPICallRuleTx(r.Context(), tx, scoped.legacyAppID(), actor.ID, scoped.options.Delivery.CredentialKey, in)
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "提交接口调用规则失败")
		return
	}
	_ = s.auditPlatformEvent(r.Context(), project, actor.ID, "deploy.api_call_rule.create", rule.ID)
	writeJSON(w, http.StatusCreated, rule)
}

func (s *Server) updateAPICallRule(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "admin")
	if !ok {
		return
	}
	project := r.PathValue("project")
	ruleID := strings.TrimSpace(r.PathValue("ruleId"))
	var in deploy.APICallRuleInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&in); err != nil {
		fail(w, http.StatusBadRequest, "接口调用规则请求格式无效")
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
		fail(w, http.StatusInternalServerError, "更新接口调用规则失败")
		return
	}
	defer tx.Rollback()
	rule, err := deploy.UpdateAPICallRuleTx(r.Context(), tx, scoped.legacyAppID(), ruleID, actor.ID, scoped.options.Delivery.CredentialKey, in)
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "提交接口调用规则更新失败")
		return
	}
	_ = s.auditPlatformEvent(r.Context(), project, actor.ID, "deploy.api_call_rule.update", rule.ID)
	writeJSON(w, http.StatusOK, rule)
}

func (s *Server) deleteAPICallRule(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.project(w, r, "admin")
	if !ok {
		return
	}
	project := r.PathValue("project")
	ruleID := strings.TrimSpace(r.PathValue("ruleId"))
	scoped, cleanup, err := s.openStackOpsScope(r.Context(), project)
	if err != nil {
		respondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := scoped.DB.BeginTx(r.Context(), nil)
	if err != nil {
		fail(w, http.StatusInternalServerError, "删除接口调用规则失败")
		return
	}
	defer tx.Rollback()
	if err := deploy.DeleteAPICallRuleTx(r.Context(), tx, scoped.legacyAppID(), ruleID); err != nil {
		fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, http.StatusInternalServerError, "提交接口调用规则删除失败")
		return
	}
	_ = s.auditPlatformEvent(r.Context(), project, actor.ID, "deploy.api_call_rule.delete", ruleID)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": ruleID})
}
