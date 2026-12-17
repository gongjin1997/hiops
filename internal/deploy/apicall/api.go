package apicall

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"

	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
)

func init() {
	schemas := map[string]any{}
	openapi.ReflectSchema(struct {
		Input APICallRuleInput
		View  APICallRule
	}{}, schemas)
	openapi.RegisterFragment(openapi.Fragment{
		Name:    "deploy_apicall_v1",
		Schemas: schemas,
		Operations: map[string]openapi.OperationOverride{
			"POST /environments/{project}/api-call-rules": {
				RequestSchema:  "APICallRuleInput",
				ResponseSchema: "APICallRule",
				SuccessStatus:  "201",
			},
			"PUT /environments/{project}/api-call-rules/{ruleId}": {
				RequestSchema:  "APICallRuleInput",
				ResponseSchema: "APICallRule",
			},
		},
	})
}

// EnvScope captures the environment database, legacy app identifier, and credential key.
type EnvScope struct {
	DB            *sql.DB
	AppID         string
	CredentialKey string
}

// APIService serves environment-scoped API call rule management endpoints.
type APIService struct {
	Routes             *httpx.RouteRegistry
	LegacyAPIV1Prefix  string
	ProjectAuth        func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool)
	OpenEnvScope       func(ctx context.Context, project string) (EnvScope, func(), error)
	AuditPlatformEvent func(ctx context.Context, project, actor, action, target string) error
}

func (s APIService) RegisterRoutes(m *http.ServeMux) {
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: http.MethodGet, Pattern: "/environments/{project}/api-call-rules", Permission: perm.PermEnvSettingsRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", Summary: "查询接口调用规则列表"}, s.listAPICallRules)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{project}/api-call-rules", Permission: perm.PermEnvSettingsWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", Summary: "新建接口调用规则", Request: APICallRuleInput{}, Response: APICallRule{}}, s.createAPICallRule)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: http.MethodPut, Pattern: "/environments/{project}/api-call-rules/{ruleId}", Permission: perm.PermEnvSettingsWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", Summary: "更新接口调用规则", Request: APICallRuleInput{}, Response: APICallRule{}}, s.updateAPICallRule)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: http.MethodDelete, Pattern: "/environments/{project}/api-call-rules/{ruleId}", Permission: perm.PermEnvSettingsWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", Summary: "删除接口调用规则"}, s.deleteAPICallRule)
}

func (s APIService) listAPICallRules(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	project := r.PathValue("project")
	scoped, cleanup, err := s.OpenEnvScope(r.Context(), project)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := scoped.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "查询接口调用规则失败")
		return
	}
	defer tx.Rollback()
	items, err := ListAPICallRulesTx(r.Context(), tx, scoped.AppID)
	if err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s APIService) createAPICallRule(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "admin")
	if !ok {
		return
	}
	project := r.PathValue("project")
	var in APICallRuleInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&in); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "接口调用规则请求格式无效")
		return
	}
	if err := NormalizeInput(&in, true); err != nil {
		if fe, ok := httpx.AsFieldErrors(err); ok {
			httpx.FailFields(w, fe.List())
			return
		}
		httpx.Fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	scoped, cleanup, err := s.OpenEnvScope(r.Context(), project)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := scoped.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "创建接口调用规则失败")
		return
	}
	defer tx.Rollback()
	rule, err := CreateAPICallRuleTx(r.Context(), tx, scoped.AppID, actor.ID, scoped.CredentialKey, in)
	if err != nil {
		if fe, ok := httpx.AsFieldErrors(err); ok {
			httpx.FailFields(w, fe.List())
			return
		}
		httpx.Fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "提交接口调用规则失败")
		return
	}
	_ = s.AuditPlatformEvent(r.Context(), project, actor.ID, "deploy.api_call_rule.create", rule.ID)
	httpx.WriteJSON(w, http.StatusCreated, rule)
}

func (s APIService) updateAPICallRule(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "admin")
	if !ok {
		return
	}
	project := r.PathValue("project")
	ruleID := strings.TrimSpace(r.PathValue("ruleId"))
	var in APICallRuleInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10)).Decode(&in); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "接口调用规则请求格式无效")
		return
	}
	if err := NormalizeInput(&in, false); err != nil {
		if fe, ok := httpx.AsFieldErrors(err); ok {
			httpx.FailFields(w, fe.List())
			return
		}
		httpx.Fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	scoped, cleanup, err := s.OpenEnvScope(r.Context(), project)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := scoped.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "更新接口调用规则失败")
		return
	}
	defer tx.Rollback()
	rule, err := UpdateAPICallRuleTx(r.Context(), tx, scoped.AppID, ruleID, actor.ID, scoped.CredentialKey, in)
	if err != nil {
		if fe, ok := httpx.AsFieldErrors(err); ok {
			httpx.FailFields(w, fe.List())
			return
		}
		httpx.Fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "提交接口调用规则更新失败")
		return
	}
	_ = s.AuditPlatformEvent(r.Context(), project, actor.ID, "deploy.api_call_rule.update", rule.ID)
	httpx.WriteJSON(w, http.StatusOK, rule)
}

func (s APIService) deleteAPICallRule(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "admin")
	if !ok {
		return
	}
	project := r.PathValue("project")
	ruleID := strings.TrimSpace(r.PathValue("ruleId"))
	scoped, cleanup, err := s.OpenEnvScope(r.Context(), project)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	defer cleanup()
	tx, err := scoped.DB.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "删除接口调用规则失败")
		return
	}
	defer tx.Rollback()
	if err := DeleteAPICallRuleTx(r.Context(), tx, scoped.AppID, ruleID); err != nil {
		httpx.Fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.Fail(w, http.StatusInternalServerError, "提交接口调用规则删除失败")
		return
	}
	_ = s.AuditPlatformEvent(r.Context(), project, actor.ID, "deploy.api_call_rule.delete", ruleID)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": ruleID})
}
