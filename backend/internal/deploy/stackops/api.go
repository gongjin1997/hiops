package stackops

import (
	"database/sql"
	"errors"
	"log"
	"net/http"
	"strings"

	deploy "hiops/internal/deploy/contract"
	"hiops/internal/deploy/stack"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"

	"github.com/lib/pq"
)

const stackCommandFingerprintPrefix = "stack-cmd/"

// DeployStackOpsSaveRequest is the request payload for PUT /environments/{environment}/deploy/templates/{templateId}/stack-ops (G01).
type DeployStackOpsSaveRequest struct {
	Commands     []deploy.StackOpsCommand `json:"commands" label:"运维命令列表" required:"true"`
	StatusChecks []deploy.StackOpsCheck   `json:"statusChecks" label:"状态检查列表" required:"true"`
}

// DeployStackOpsCommandRunRequest is the request payload for POST /environments/{environment}/deploy/stacks/{stackId}/ops/commands/{commandName}/run (G01).
type DeployStackOpsCommandRunRequest struct {
	ConfirmEnvironment string `json:"confirmEnvironment,omitempty" label:"生产环境确认名称" desc:"生产环境执行堆栈运维命令时须填写当前环境名称"`
	ExpectedBinding    string `json:"expectedBinding" label:"期望命令绑定摘要" required:"true" desc:"运维视图返回的 commandBinding，已变化时返回 409"`
}

// StackCommandReceipt is the safe per-target admission receipt returned on command run.
type StackCommandReceipt struct {
	MemberID string `json:"memberId" label:"成员编号"`
	JobID    string `json:"jobId" label:"作业编号"`
	TargetID string `json:"targetId" label:"目标作业编号"`
	HostName string `json:"hostName" label:"主机名"`
	Status   string `json:"status" label:"受理状态"`
}

// DeployStackOpsCommandRunResponse is the response payload for POST /environments/{environment}/deploy/stacks/{stackId}/ops/commands/{commandName}/run.
type DeployStackOpsCommandRunResponse struct {
	JobID          string                `json:"jobId" label:"作业编号"`
	StackID        string                `json:"stackId" label:"堆栈编号"`
	CommandName    string                `json:"commandName" label:"运维命令名称"`
	CommandBinding string                `json:"commandBinding" label:"命令绑定摘要"`
	Receipts       []StackCommandReceipt `json:"receipts" label:"逐机受理回执" required:"true"`
}

func init() {
	schemas := map[string]any{}
	reflected := openapi.NewReflector(schemas)
	reflected.Schema(struct {
		Save      DeployStackOpsSaveRequest
		Command   DeployStackOpsCommandRunRequest
		StatusChk DeployStackOpsStatusCheckRequest
	}{})
	// StackOpsCheck.Config uses observe.CheckConfig. Preserve the strict
	// definition, defaults and bounds registered by observe_check_writes.
	delete(schemas, "CheckConfig")
	openapi.RegisterFragment(openapi.Fragment{
		Name:      "deploy_stackops_v1",
		Reflected: reflected,
		Schemas:   schemas,
		Operations: map[string]openapi.OperationOverride{
			"PUT /environments/{environment}/deploy/templates/{templateId}/stack-ops": {
				RequestSchema: "DeployStackOpsSaveRequest",
			},
			"POST /environments/{environment}/deploy/stacks/{stackId}/ops/commands/{commandName}/run": {
				RequestSchema: "DeployStackOpsCommandRunRequest",
			},
			"POST /environments/{environment}/deploy/stacks/{stackId}/ops/status/check": {
				RequestSchema: "DeployStackOpsStatusCheckRequest",
			},
		},
	})
}

func (s *Service) RegisterRoutes(m *http.ServeMux) {
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodGet, Pattern: "/environments/{environment}/deploy/stacks/{stackId}/ops/commands/{commandName}/jobs/{jobId}",
		Permission: perm.PermDeployStackRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "getStackCommandJob",
		Summary: "按堆栈版本和作业编号读取堆栈命令状态", Response: StackCommandJob{}}, s.getStackCommandJob)
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodGet, Pattern: "/environments/{environment}/deploy/templates/{templateId}/stack-ops", Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", Summary: "读取模板堆栈运维配置", Response: deploy.StackOpsConfig{}}, s.getTemplateStackOps)
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodPut, Pattern: "/environments/{environment}/deploy/templates/{templateId}/stack-ops", Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, Tag: "deploy", Summary: "保存模板堆栈运维配置", Request: DeployStackOpsSaveRequest{}, Response: deploy.StackOpsConfig{}}, s.saveTemplateStackOps)
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodGet, Pattern: "/environments/{environment}/deploy/stacks/{stackId}/ops", Permission: perm.PermDeployStackRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", Summary: "获取部署堆栈运维视图", Response: StackOpsView{}}, s.getStackOpsView)
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{environment}/deploy/stacks/{stackId}/ops/commands/{commandName}/run", Permission: perm.PermDeployStackOpsExec, Scope: httpx.ScopeEnvironment, Tag: "deploy", Summary: "执行部署堆栈运维命令", Request: DeployStackOpsCommandRunRequest{}, Response: DeployStackOpsCommandRunResponse{}}, s.runStackOpsCommand)
	s.registerDeclared(m, httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{environment}/deploy/stacks/{stackId}/ops/status/check", Permission: perm.PermDeployStackOpsExec, Scope: httpx.ScopeEnvironment, Tag: "deploy", Summary: "触发部署堆栈状态检查", Request: DeployStackOpsStatusCheckRequest{}, Response: StackCheckRun{}}, s.triggerStackOpsStatusCheck)
}

func stackOpsRequestID(w http.ResponseWriter, r *http.Request) string {
	src := w.Header()
	if src.Get(httpx.RequestIDHeader) == "" && r != nil {
		src = r.Header
	}
	return httpx.SetRequestID(w.Header(), src)
}

// writeTemplateStackOpsError separates typed validation/sentinel rejections
// from database/driver/wrapped internal errors while keeping the original
// HTTP status code and recording a safe request-ID log entry.
func writeTemplateStackOpsError(w http.ResponseWriter, r *http.Request, op, fallback string, err error) {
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
	case errors.Is(err, stack.ErrCheckConfig):
		httpx.Fail(w, http.StatusUnprocessableEntity, stack.ErrCheckConfig.Error())
		return
	}
	var pqErr *pq.Error
	if errors.As(err, &pqErr) && pqErr.Code == "23505" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "同一模板版本内的堆栈运维命令或状态检查名称不能重复")
		return
	}
	reqID := stackOpsRequestID(w, r)
	log.Printf("request failed id=%s: %s (type=%T)", reqID, op, err)
	httpx.Fail(w, http.StatusUnprocessableEntity, fallback)
}

func (s *Service) getTemplateStackOps(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	project := r.PathValue("environment")
	templateID := strings.TrimSpace(r.PathValue("templateId"))
	version := strings.TrimSpace(r.URL.Query().Get("version"))
	if templateID == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "部署模板标识不能为空")
		return
	}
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
	cfg, err := s.GetTemplateStackOpsTx(r.Context(), tx, scoped.AppID, templateID, version)
	if err != nil {
		writeTemplateStackOpsError(w, r, "get template stack ops", "读取堆栈运维配置失败，请稍后重试或联系管理员", err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, cfg)
}

func (s *Service) saveTemplateStackOps(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("environment")
	templateID := strings.TrimSpace(r.PathValue("templateId"))
	version := strings.TrimSpace(r.URL.Query().Get("version"))
	if templateID == "" || version == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "缺少部署模板或版本")
		return
	}
	var body DeployStackOpsSaveRequest
	if !httpx.DecodeLimit(w, r, &body, 2<<20) {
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
	params, err := s.SharedParamKeys(r.Context(), tx, templateID, version)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "找不到可以配置运维的部署模板版本")
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	saved, err := s.SaveTemplateStackOpsTx(r.Context(), tx, scoped.AppID, actor.ID,
		deploy.StackOpsConfig{TemplateID: templateID, TemplateVersion: version, Commands: body.Commands, StatusChecks: body.StatusChecks}, params)
	if err != nil {
		writeTemplateStackOpsError(w, r, "save template stack ops", "保存堆栈运维配置失败，请稍后重试或联系管理员", err)
		return
	}
	if err := tx.Commit(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	_ = s.AuditPlatformEvent(r.Context(), project, actor.ID, "deploy.template.stack_ops.save", templateID)
	httpx.WriteJSON(w, http.StatusOK, saved)
}

func (s *Service) runStackOpsCommand(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("environment")
	stackID := strings.TrimSpace(r.PathValue("stackId"))
	commandName := strings.TrimSpace(r.PathValue("commandName"))
	if stackID == "" || commandName == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "堆栈编号与命令名不能为空")
		return
	}
	var body DeployStackOpsCommandRunRequest
	if !httpx.Decode(w, r, &body) {
		return
	}
	if err := httpx.RequireProductionConfirm(r.Context(), s.controlDB(), project, body.ConfirmEnvironment); err != nil {
		httpx.RespondReleaseError(w, err)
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
	app := scoped.AppID
	scope := s.scope(r, app, actor.ID, body.ConfirmEnvironment)
	if err = scope.Authorize(r.Context(), tx, true); err != nil {
		statusError(w, err)
		return
	}
	bound, err := scope.Read(r.Context(), tx, true)
	if err != nil {
		statusError(w, err)
		return
	}
	s.runStackCommand(w, r, tx, scoped, actor, project, stackID, commandName, body, bound)
}
