// Package api serves deployment templates, components, run groups and stacks.
// A stack is carried out by the execution service (方案 6.7 / 页面设计「部署模板」「部署堆栈」).
package api

import (
	"context"
	"database/sql"
	"net/http"

	"hiops/internal/deploy/api/listpage"
	"hiops/internal/deploy/api/sqlfiles"
	"hiops/internal/deploy/api/stackparams"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/software"
)

func init() {
	schemas := map[string]any{}
	reflected := openapi.NewReflector(schemas)
	reflected.Schema(struct {
		TemplateCreate  DeployTemplateCreateRequest
		TemplateUpdate  DeployTemplateUpdateRequest
		TemplateVersion DeployTemplateVersionCreateRequest
		TemplateSaveAs  DeployTemplateSaveAsRequest
		TemplateImport  DeployTemplateImportRequest
		RunGroupCreate  DeployRunGroupCreateRequest
		RunGroupUpdate  DeployRunGroupUpdateRequest
		RunGroupBranch  DeployRunGroupVersionCreateRequest
		RunGroupExecute DeployRunGroupExecuteRequest
		StackAction     DeployStackActionRequest
	}{})
	schemas["DeployStackCreateRequest"] = stackparams.CreateSchema()
	openapi.RegisterFragment(openapi.Fragment{
		Name: "deploy_api_v1", Reflected: reflected,
		Schemas: schemas,
		Operations: map[string]openapi.OperationOverride{
			"POST " + stackparams.Route:                                       {Description: "仅预览普通模板的参数来源，不传手填值。需 deploy.template:read 和 deploy.stack:execute。具体标签另需 config.item:read，读取环境全局参数另需 delivery.param:read。"},
			"POST /environments/{environment}/deploy/templates":               {RequestSchema: "DeployTemplateCreateRequest", SuccessStatus: "201"},
			"PUT /environments/{environment}/deploy/templates/{id}":           {RequestSchema: "DeployTemplateUpdateRequest"},
			"POST /environments/{environment}/deploy/templates/{id}/versions": {RequestSchema: "DeployTemplateVersionCreateRequest", SuccessStatus: "201"},
			"DELETE /environments/{environment}/deploy/templates/{id}/versions/{version}": {QueryParameters: []map[string]any{
				{"name": "revision", "in": "query", "description": "版本列表里这一行的修订，指定时拒绝删除已变更的版本", "schema": map[string]any{"type": "string"}},
			}},
			"POST /environments/{environment}/deploy/templates/{id}/save-as":       {RequestSchema: "DeployTemplateSaveAsRequest", SuccessStatus: "201", RequestBodyOptional: true},
			"POST /environments/{environment}/deploy/templates/import":             {RequestSchema: "DeployTemplateImportRequest", SuccessStatus: "201"},
			"POST /environments/{environment}/deploy/run-groups":                   {RequestSchema: "DeployRunGroupCreateRequest", SuccessStatus: "201"},
			"POST /environments/{environment}/deploy/run-groups/{id}/execute":      {RequestSchema: "DeployRunGroupExecuteRequest", SuccessStatus: "202", RequestBodyOptional: true},
			"POST /environments/{environment}/deploy/stacks":                       {RequestSchema: "DeployStackCreateRequest", SuccessStatus: "202", Description: "可选来源核对需同时提交模板版本和修订、configLabelIds 与 parameterSourceRevision。parameters 只传手填键值。来源变化时 409，请刷新后重新确认。"},
			"POST /environments/{environment}/deploy/stacks/{id}/actions/{action}": {RequestSchema: "DeployStackActionRequest", RequestBodyOptional: true},
			"GET " + sqlfiles.KittingRoute:                                         sqlfiles.KittingOperation(),
			"GET " + sqlfiles.Route: {
				Description:     "需要本环境实际成员身份、deploy.template:write 与 delivery.project:read。只列原生交付库的 SQL 文件。原样保存 sqlFile 和用户填写的 sqlVersion，摘要只表示选择时的内容。",
				QueryParameters: openapi.CandidateParameters("按相对路径搜索，字面匹配", httpx.DefaultPageSize),
			},
			"GET /environments/{environment}/deploy/templates":  listpage.Operation("按模板名或当前版本搜索"),
			"GET /environments/{environment}/deploy/run-groups": listpage.Operation("按运行组名搜索"),
			"GET /environments/{environment}/deploy/stacks": {Description: "按创建倒序分页，status 是执行状态。", QueryParameters: []map[string]any{
				{"name": "q", "in": "query", "description": "按名称或服务查找，按字面匹配", "schema": map[string]any{"type": "string"}},
				{"name": "kind", "in": "query", "description": "来源", "schema": map[string]any{"type": "string", "enum": []string{"run-group", "template"}}},
				{"name": "status", "in": "query", "description": "执行状态", "schema": map[string]any{"type": "string"}},
				{"name": "limit", "in": "query", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": httpx.MaxPageSize, "default": 100}},
				{"name": "before", "in": "query", "description": "上一页返回的 nextCursor", "schema": map[string]any{"type": "integer", "minimum": 1}},
			}},
			"GET " + repositoryCandidatesPath: {
				Description:     "须同时具有 deploy.template:write 与 ops.record:read。模板和组件的 sendFile.config 成对保存 repositoryFileId 与 repositoryFileSha256，准备时重新核验文件和仓库读权。",
				QueryParameters: openapi.CandidateParameters("按文件名、软件名称、版本或编号检索，按字面匹配", httpx.DefaultPageSize),
			},
		},
	})
}

// Options configures the canonical /api/v1 Application Deployment service (P5-04).
type Options struct {
	CredentialKey    string
	DB               *sql.DB
	ExecutionService *execution.Service
	Routes           *httpx.RouteRegistry

	ProjectAuth httpx.ProjectAuth
	OpenEnvDB   func(ctx context.Context, envID string) (*sql.DB, error)
	KitRoot     string // the directory of delivered kits, empty when none is mounted
}

// Service serves canonical /api/v1 templates, components, run-groups, stacks, step-types, and graphs.
type Service struct {
	Options
}

// NewService constructs a P5-04 Application Deployment API service.
func NewService(opts Options) *Service {
	return &Service{Options: opts}
}

// RegisterRoutes mounts all canonical P5-04 /api/v1 application deployment routes.
func (s *Service) RegisterRoutes(m *http.ServeMux) {
	if s.Routes == nil {
		return
	}
	reg := func(spec httpx.RouteSpec, h http.HandlerFunc) {
		httpx.RegisterAPI(m, s.Routes, spec, h)
	}
	base := "/environments/{environment}/deploy"

	// Capability-driven step library (returns registered execution.StepExecutor descriptors!)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/step-types", Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "listDeployStepTypes", Summary: "按已注册执行器返回可用步骤类型", Response: DeployStepTypeList{}}, s.handleStepTypes)

	reg(httpx.RouteSpec{
		Method: http.MethodGet, Pattern: repositoryCandidatesPath, Permission: perm.PermDeployTemplateWrite,
		Scope: httpx.ScopeEnvironment, Tag: "deploy",
		OperationID: "listDeploySoftwareFileCandidates", Summary: "分页查询可分发的软件仓库文本文件",
		Response: software.SoftwareFileCandidates{},
	}, s.handleRepositoryCandidates)

	reg(httpx.RouteSpec{
		Method: http.MethodGet, Pattern: sqlfiles.Route, Permission: perm.PermDeployTemplateWrite,
		Scope: httpx.ScopeEnvironment, Tag: "deploy",
		OperationID: "listDeploySQLFileCandidates", Summary: "分页选择本环境交付文件库的 SQL 文件",
		Response: sqlfiles.SQLFileCandidates{},
	}, s.handleSQLFileCandidates)

	reg(httpx.RouteSpec{
		Method: http.MethodGet, Pattern: sqlfiles.KittingRoute, Permission: perm.PermDeployTemplateWrite,
		Scope: httpx.ScopeEnvironment, Tag: "deploy",
		OperationID: "checkDeployKittingSQLFile", Summary: "核验选取的齐套 SQL 文件", Response: sqlfiles.KittingSQLFile{},
	}, s.handleKittingSQL)

	// Templates (version-owned templates read-only; save-as creates editable env-local copy)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/templates", Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "listDeployTemplates", Summary: "查询部署模板列表", Response: DeployTemplateList{}}, s.handleListTemplates)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/templates", Response: TemplateRecord{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, Idempotent: true, Tag: "deploy", OperationID: "createDeployTemplate", Summary: "新建环境本地部署模板", Request: DeployTemplateCreateRequest{}}, s.handleCreateTemplate)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/templates/{id}", Response: TemplateRecord{}, Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "getDeployTemplate", Summary: "获取部署模板详情"}, s.handleGetTemplate)
	reg(httpx.RouteSpec{Method: "PUT", Pattern: base + "/templates/{id}", Response: TemplateRecord{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "updateDeployTemplate", Summary: "修改环境本地部署模板（版本归属只读模板拒绝修改）", Request: DeployTemplateUpdateRequest{}}, s.handleUpdateTemplate)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/templates/{id}/save-as", Response: TemplateRecord{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, Idempotent: true, Tag: "deploy", OperationID: "saveAsDeployTemplate", Summary: "将只读版本模板另存为可编辑的环境本地模板", Request: DeployTemplateSaveAsRequest{}}, s.handleSaveAsTemplate)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/templates/{id}/export", Response: struct {
		FormatVersion int            `json:"formatVersion"`
		Template      TemplateRecord `json:"template"`
	}{}, Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "exportDeployTemplate", Summary: "导出部署模板 JSON"}, s.handleExportTemplate)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/templates/import", Response: TemplateRecord{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, Idempotent: true, Tag: "deploy", OperationID: "importDeployTemplate", Summary: "导入部署模板 JSON", Request: DeployTemplateImportRequest{}}, s.handleImportTemplate)

	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/templates/{id}/versions", Response: TemplateVersionList{}, Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "listDeployTemplateVersions", Summary: "查询模板版本、部署次数及运行组引用"}, s.handleTemplateVersions)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/templates/{id}/versions/{version}", Response: TemplateRecord{}, Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "getDeployTemplateVersion", Summary: "按版本读取模板"}, s.handleGetTemplate)
	reg(httpx.RouteSpec{Method: "DELETE", Pattern: base + "/templates/{id}/versions/{version}", Response: struct {
		Deleted bool   `json:"deleted"`
		Version string `json:"version"`
	}{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "deleteDeployTemplateVersion", Summary: "删除模板的一个历史版本（当前版本和被运行组引用的版本不能删）"}, s.handleDeleteTemplateVersion)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/templates/{id}/versions", Response: TemplateRecord{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, Idempotent: true, Tag: "deploy", OperationID: "createDeployTemplateVersion", Summary: "另存新版本并切换当前版本", Request: DeployTemplateVersionCreateRequest{}}, s.handleUpdateTemplate)

	s.registerComponentRoutes(reg)

	// Run groups (composite kernel execution)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/run-groups", Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "listDeployRunGroups", Summary: "查询运行组列表", Response: DeployRunGroupList{}}, s.handleListRunGroups)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/run-groups", Response: RunGroupRecord{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, Idempotent: true, Tag: "deploy", OperationID: "createDeployRunGroup", Summary: "新建运行组", Request: DeployRunGroupCreateRequest{}}, s.handleCreateRunGroup)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/run-groups/{id}", Response: RunGroupRecord{}, Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "getDeployRunGroup", Summary: "读取运行组（version 指定版本，省略时为当前版本）"}, s.handleGetRunGroup)
	reg(httpx.RouteSpec{Method: "PUT", Pattern: base + "/run-groups/{id}", Response: RunGroupRecord{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "updateDeployRunGroup", Summary: "修改运行组（覆盖当前版本）", Request: DeployRunGroupUpdateRequest{}}, s.handleUpdateRunGroup)
	reg(httpx.RouteSpec{Method: "DELETE", Pattern: base + "/run-groups/{id}", Response: struct {
		Deleted bool `json:"deleted"`
	}{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "deleteDeployRunGroup", Summary: "删除运行组及其全部版本（已创建的堆栈不受影响）"}, s.handleDeleteRunGroup)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/run-groups/{id}/versions", Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "listDeployRunGroupVersions", Summary: "查询运行组版本及部署次数", Response: RunGroupVersionList{}}, s.handleRunGroupVersions)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/run-groups/{id}/versions", Response: RunGroupRecord{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, Idempotent: true, Tag: "deploy", OperationID: "createDeployRunGroupVersion", Summary: "运行组另存新版本并切换当前版本", Request: DeployRunGroupVersionCreateRequest{}}, s.handleUpdateRunGroup)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/run-groups/{id}/execute", Response: StackRecord{}, Permission: perm.PermDeployStackExecute, Scope: httpx.ScopeEnvironment, Idempotent: true, Tag: "deploy", OperationID: "executeDeployRunGroup", Summary: "在统一执行内核上作为组合执行启动运行组", Request: DeployRunGroupExecuteRequest{}}, s.handleExecuteRunGroup)

	reg(httpx.RouteSpec{
		Method: http.MethodPost, Pattern: stackparams.Route, Permission: perm.PermDeployStackExecute, Scope: httpx.ScopeEnvironment, Tag: "deploy",
		OperationID: "previewDeployStackParameters", Summary: "预览普通模板建栈参数来源", Request: stackparams.StackParameterPreviewRequest{}, Response: stackparams.StackParameterPreview{},
	}, s.handleStackParameterPreview)

	// Stacks (backed by Execution Kernel with retry failed steps & logs)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/recent-deployments", Response: RecentDeployments{}, Permission: perm.PermDeployStackRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "recentDeployments", Summary: "按执行开始时间读取最近八次部署摘要"}, s.handleRecentDeployments)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/stacks", Response: StackPage{}, Permission: perm.PermDeployStackRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "listDeployStacks", Summary: "查询部署堆栈列表"}, s.handleListStacks)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/stacks", Response: StackRecord{}, Permission: perm.PermDeployStackExecute, Scope: httpx.ScopeEnvironment, Idempotent: true, Tag: "deploy", OperationID: "createDeployStack", Summary: "创建并经统一执行内核启动部署堆栈", Request: stackparams.CreateInput{}}, s.handleCreateStack)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/stacks/{id}", Response: StackRecord{}, Permission: perm.PermDeployStackRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "getDeployStack", Summary: "获取部署堆栈详情与内核运行状态"}, s.handleGetStack)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/stacks/{id}/logs", Response: struct {
		StackId        string            `json:"stackId"`
		ExecutionRunId string            `json:"executionRunId"`
		Events         []execution.Event `json:"events"`
	}{}, Permission: perm.PermDeployStackRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "getDeployStackLogs", Summary: "查询部署堆栈事件与步骤日志"}, s.handleGetStackLogs)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/stacks/{id}/actions/{action}", DuringMaintenance: []string{"cancel", "reconcile", "confirm-succeeded", "abandon"}, Response: StackRecord{}, Permission: perm.PermDeployStackExecute, Scope: httpx.ScopeEnvironment, Idempotent: true, Tag: "deploy", OperationID: "executeDeployStackAction", Summary: "执行部署堆栈命令（终止 cancel、重试失败或带警告步骤 retry、核对 reconcile、确认成功 confirm-succeeded、确认失败 abandon）", Request: DeployStackActionRequest{}}, s.handleStackAction)
}

func (s *Service) handleStepTypes(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, perm.LevelRead)
	if !ok {
		return
	}
	availability, err := s.loadStepAvailability(r.Context(), scope.env, scope.db)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, DeployStepTypeList{Items: s.stepLibrary(availability.items)})
}
