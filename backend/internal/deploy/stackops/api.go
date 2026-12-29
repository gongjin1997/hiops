package stackops

import (
	"database/sql"
	"errors"
	"log"
	"net/http"
	"strings"

	"hiops/internal/audit"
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
	ExpectedRevision string                   `json:"expectedRevision" label:"读取时的运维配置修订号" required:"true" desc:"取自同一模板版本的 revision，已变化时返回 409"`
	Commands         []deploy.StackOpsCommand `json:"commands" label:"运维命令列表" required:"true"`
	StatusChecks     []deploy.StackOpsCheck   `json:"statusChecks" label:"状态检查列表" required:"true"`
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
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: http.MethodGet, Pattern: "/environments/{environment}/deploy/stacks/{stackId}/ops/commands/{commandName}/jobs/{jobId}",
		Permission: perm.PermDeployStackRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "getStackCommandJob",
		Summary: "按堆栈版本和作业编号读取堆栈命令状态", Response: StackCommandJob{}}, s.readStackOps(stack.CommandReceipt))
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: http.MethodGet, Pattern: "/environments/{environment}/deploy/templates/{templateId}/stack-ops", Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", Summary: "读取模板堆栈运维配置", Response: deploy.StackOpsConfig{}}, s.templateStackOps)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: http.MethodPut, Pattern: "/environments/{environment}/deploy/templates/{templateId}/stack-ops", Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, Tag: "deploy", Summary: "保存模板堆栈运维配置", Request: DeployStackOpsSaveRequest{}, Response: deploy.StackOpsConfig{}}, s.templateStackOps)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: http.MethodGet, Pattern: "/environments/{environment}/deploy/stacks/{stackId}/ops", Permission: perm.PermDeployStackRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", Summary: "获取部署堆栈运维视图", Response: StackOpsView{}}, s.readStackOps(stack.OpsOverview))
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{environment}/deploy/stacks/{stackId}/ops/commands/{commandName}/run", Permission: perm.PermDeployStackOpsExec, Scope: httpx.ScopeEnvironment, Tag: "deploy", Summary: "执行部署堆栈运维命令", Request: DeployStackOpsCommandRunRequest{}, Response: DeployStackOpsCommandRunResponse{}}, s.runStackOpsCommand)
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{Method: http.MethodPost, Pattern: "/environments/{environment}/deploy/stacks/{stackId}/ops/status/check", Permission: perm.PermDeployStackOpsExec, Scope: httpx.ScopeEnvironment, Tag: "deploy", Summary: "触发部署堆栈状态检查", Request: DeployStackOpsStatusCheckRequest{}, Response: StackCheckRun{}}, s.triggerStackOpsStatusCheck)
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
	if errors.Is(err, stack.ErrCheckConfig) {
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

func (s *Service) templateStackOps(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	save := r.Method == http.MethodPut
	level := perm.LevelRead
	if save {
		level = perm.LevelOperate
	}
	actor, ok := s.ProjectAuth(w, r, level)
	if !ok {
		return
	}
	query, ok := httpx.ReadSingleQuery(w, r, "version")
	if !ok {
		return
	}
	env := r.PathValue("environment")
	id, version := strings.TrimSpace(r.PathValue("templateId")), strings.TrimSpace(query.Get("version"))
	if id == "" || version == "" {
		httpx.Fail(w, http.StatusUnprocessableEntity, "缺少部署模板或版本")
		return
	}
	var body DeployStackOpsSaveRequest
	if save {
		if !httpx.DecodeLimit(w, r, &body, 2<<20) {
			return
		}
		var fields httpx.FieldErrors
		if body.Commands == nil {
			fields.Add("commands", "缺少运维命令列表。确认要清空时请传入空数组")
		}
		if body.StatusChecks == nil {
			fields.Add("statusChecks", "缺少状态检查列表。确认要清空时请传入空数组")
		}
		if fields.Any() {
			httpx.FailFields(w, fields.List())
			return
		}
	}
	ctx := r.Context()
	db, err := s.OpenEnvDB(ctx, env)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	options := &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead}
	if save {
		options = nil
	}
	tx, err := db.BeginTx(ctx, options)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	var cfg deploy.StackOpsConfig
	if save {
		cfg, err = s.SaveTemplateStackOpsTx(ctx, tx, actor.ID, deploy.StackOpsConfig{TemplateID: id, TemplateVersion: version, Revision: body.ExpectedRevision, Commands: body.Commands, StatusChecks: body.StatusChecks})
	} else {
		cfg, err = s.GetTemplateStackOpsTx(ctx, tx, id, version)
	}
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "找不到可以配置运维的部署模板版本")
		return
	}
	if err != nil {
		if save {
			writeTemplateStackOpsError(w, r, "save template stack ops", "保存堆栈运维配置失败，请稍后重试或联系管理员", err)
		} else {
			writeTemplateStackOpsError(w, r, "get template stack ops", "读取堆栈运维配置失败，请稍后重试或联系管理员", err)
		}
		return
	}
	if save {
		// 两张表一起替换。未写全或未删完时，不能给用户返回成功或写入成功审计。
		if len(cfg.Commands) != len(body.Commands) || len(cfg.StatusChecks) != len(body.StatusChecks) {
			httpx.InternalError(w, errors.New("堆栈运维配置未完整写入"))
			return
		}
		if err := audit.Record(ctx, tx, env, actor.ID, "deploy.template.stack_ops.save", id); err != nil {
			httpx.InternalError(w, err)
			return
		}
		if err := tx.Commit(); err != nil {
			httpx.InternalError(w, err)
			return
		}
	}
	httpx.WriteJSON(w, http.StatusOK, cfg)
}

func (s *Service) runStackOpsCommand(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, perm.LevelOperate)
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
	if err := httpx.RequireProductionConfirm(r.Context(), s.DB, project, body.ConfirmEnvironment); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	db, err := s.OpenEnvDB(r.Context(), project)
	if err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	tx, err := db.BeginTx(r.Context(), nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	scope := s.scope(r, actor.ID, body.ConfirmEnvironment)
	if err = scope.Authorize(r.Context(), tx, stack.RunCommand); err != nil {
		statusError(w, err)
		return
	}
	bound, err := scope.Read(r.Context(), tx, stack.RunCommand)
	if err != nil {
		statusError(w, err)
		return
	}
	s.runStackCommand(w, r, tx, actor, commandName, body, bound)
}
