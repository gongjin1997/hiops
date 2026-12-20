package apicall

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/lib/pq"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/outbound"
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
	ReadOutboundPolicy func(ctx context.Context) (outbound.Policy, error)
	AuditPlatformEvent func(ctx context.Context, project, actor, action, target string) error
}

// checkOutboundAdmission enforces the exact static outbound target admission
// policy used by template save and sendAPI execution (fail-closed, zero network).
func (s APIService) checkOutboundAdmission(ctx context.Context, prefix string) error {
	pol := outbound.StrictDefault
	if s.ReadOutboundPolicy != nil {
		var err error
		pol, err = s.ReadOutboundPolicy(ctx)
		if err != nil {
			return err
		}
		pol.Strict = true
	}
	if err := CheckStaticTargetPolicy(prefix, &pol); err != nil {
		var fe httpx.FieldErrors
		fe.Add("httpsPrefix", err.Error())
		return &fe
	}
	return nil
}

func (s APIService) RegisterRoutes(m *http.ServeMux) {
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: http.MethodGet, Pattern: "/environments/{project}/api-call-rules", Permission: perm.PermEnvSettingsRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", Summary: "查询接口调用规则列表"}, s.listAPICallRules)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{project}/api-call-rules", Permission: perm.PermEnvSettingsWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", Summary: "新建接口调用规则", Request: APICallRuleInput{}, Response: APICallRule{}}, s.createAPICallRule)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: http.MethodPut, Pattern: "/environments/{project}/api-call-rules/{ruleId}", Permission: perm.PermEnvSettingsWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", Summary: "更新接口调用规则", Request: APICallRuleInput{}, Response: APICallRule{}}, s.updateAPICallRule)
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{Method: http.MethodDelete, Pattern: "/environments/{project}/api-call-rules/{ruleId}", Permission: perm.PermEnvSettingsWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", Summary: "删除接口调用规则"}, s.deleteAPICallRule)
}

func apiCallRequestID(w http.ResponseWriter, r *http.Request) string {
	src := w.Header()
	if src.Get(httpx.RequestIDHeader) == "" && r != nil {
		src = r.Header
	}
	return httpx.SetRequestID(w.Header(), src)
}

// writeAPICallRuleError classifies API call rule errors by actual source so
// database/driver/crypto/wrapped internal errors never reach the HTTP response
// or service log while preserving business rejections, 422 details.fields, and
// original status codes.
func writeAPICallRuleError(w http.ResponseWriter, r *http.Request, op, fallback string, err error) {
	if fe, ok := httpx.AsFieldErrors(err); ok {
		httpx.FailFields(w, fe.List())
		return
	}
	var re *httpx.ReleaseError
	if errors.As(err, &re) {
		httpx.RespondReleaseError(w, re)
		return
	}
	switch {
	case errors.Is(err, ErrAPICallRuleNotFound):
		httpx.Fail(w, http.StatusUnprocessableEntity, ErrAPICallRuleNotFound.Error())
		return
	case errors.Is(err, ErrAPICallRulesNotInitialized):
		httpx.Fail(w, http.StatusUnprocessableEntity, ErrAPICallRulesNotInitialized.Error())
		return
	case errors.Is(err, ErrCredentialSealFailed):
		httpx.Fail(w, http.StatusUnprocessableEntity, ErrCredentialSealFailed.Error())
		return
	}
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && pqErr.Code == "23505" {
		httpx.FailField(w, "name", "同应用内接口调用规则名称已存在")
		return
	}
	reqID := apiCallRequestID(w, r)
	log.Printf("request failed id=%s: %s (type=%T)", reqID, op, err)
	httpx.Fail(w, http.StatusUnprocessableEntity, fallback)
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
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	items, err := ListAPICallRulesTx(r.Context(), tx, scoped.AppID)
	if err != nil {
		writeAPICallRuleError(w, r, "list api call rules", "查询接口调用规则失败，请稍后重试或联系管理员", err)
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
		writeAPICallRuleError(w, r, "validate api call rule", "接口调用规则输入无效", err)
		return
	}
	if err := s.checkOutboundAdmission(r.Context(), in.HTTPSPrefix); err != nil {
		writeAPICallRuleError(w, r, "check api call rule outbound policy", "读取出站安全策略失败，请稍后重试或联系管理员", err)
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
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	rule, err := CreateAPICallRuleTx(r.Context(), tx, scoped.AppID, actor.ID, scoped.CredentialKey, in)
	if err != nil {
		writeAPICallRuleError(w, r, "create api call rule", "创建接口调用规则失败，请稍后重试或联系管理员", err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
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
		writeAPICallRuleError(w, r, "validate api call rule", "接口调用规则输入无效", err)
		return
	}
	if err := s.checkOutboundAdmission(r.Context(), in.HTTPSPrefix); err != nil {
		writeAPICallRuleError(w, r, "check api call rule outbound policy", "读取出站安全策略失败，请稍后重试或联系管理员", err)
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
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	rule, err := UpdateAPICallRuleTx(r.Context(), tx, scoped.AppID, ruleID, actor.ID, scoped.CredentialKey, in)
	if err != nil {
		writeAPICallRuleError(w, r, "update api call rule", "更新接口调用规则失败，请稍后重试或联系管理员", err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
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
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if err := DeleteAPICallRuleTx(r.Context(), tx, scoped.AppID, ruleID, actor.ID); err != nil {
		writeAPICallRuleError(w, r, "delete api call rule", "删除接口调用规则失败，请稍后重试或联系管理员", err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	_ = s.AuditPlatformEvent(r.Context(), project, actor.ID, "deploy.api_call_rule.delete", ruleID)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": ruleID})
}
