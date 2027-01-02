// Package api serves deployment templates, components, run groups and stacks.
// A stack is carried out by the execution service (方案 6.7 / 页面设计「部署模板」「部署堆栈」).
package api

import (
	"database/sql"
	"net/http"

	"hiops/internal/deploy/api/listpage"
	"hiops/internal/deploy/api/sqlfiles"
	"hiops/internal/deploy/api/stackparams"
	"hiops/internal/deploy/foundation"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/software"
)

func init() {
	openapi.RegisterFragment(openapi.Fragment{
		Name:    "deploy_api_v1",
		Schemas: map[string]any{"DeployStackCreateRequest": stackparams.CreateSchema()},
		Operations: map[string]openapi.OperationOverride{
			"GET /environments/{environment}/deploy/foundations/{id}/readiness": {QueryParameters: []map[string]any{
				openapi.StringParameter("query", "host", "执行节点名", true),
				openapi.StringParameter("query", "action", "install、existing 或 recheck", true),
			}},
			"POST /environments/{environment}/deploy/foundations":             {SuccessStatus: "201", Description: "启用内置软件需要脚本登记权限。新增软件选择本环境内已登记的安装与检查脚本。"},
			"POST /environments/{environment}/deploy/foundations/{id}/media":  {SuccessStatus: "201", Description: "需要模板维护与仓库读取权限。选择同一环境的仓库文件，固定文件编号和摘要。一套介质须唯一匹配目标平台。"},
			"POST /environments/{environment}/deploy/foundations/instances":   {SuccessStatus: "202", Description: "安装含就绪检查。接入已有、重新检查仅执行检查脚本，复核须携带最新堆栈编号。"},
			"POST " + stackparams.Route:                                       {Description: "仅预览普通模板的参数来源，不传手填值。需 deploy.template:read 和 deploy.stack:execute。具体标签另需 config.item:read，读取环境全局参数另需 delivery.param:read。"},
			"POST /environments/{environment}/deploy/templates":               {SuccessStatus: "201"},
			"POST /environments/{environment}/deploy/templates/{id}/versions": {SuccessStatus: "201"},
			"DELETE /environments/{environment}/deploy/templates/{id}/versions/{version}": {QueryParameters: []map[string]any{
				{"name": "revision", "in": "query", "description": "版本列表里这一行的修订，指定时拒绝删除已变更的版本", "schema": map[string]any{"type": "string"}},
			}},
			"POST /environments/{environment}/deploy/templates/{id}/save-as": {SuccessStatus: "201"},
			"POST /environments/{environment}/deploy/run-groups":             {SuccessStatus: "201"},
			"POST /environments/{environment}/deploy/stacks":                 {RequestSchema: "DeployStackCreateRequest", SuccessStatus: "202", Description: "可选来源核对需同时提交模板版本和修订、configLabelIds 与 parameterSourceRevision。parameters 只传手填键值。来源变化时 409，请刷新后重新确认。"},

			"GET " + sqlfiles.Route: {
				Description:     "需要本环境实际成员身份、deploy.template:write 与 delivery.project:read。只列原生交付库的 SQL 文件。原样保存 sqlFile 和用户填写的 sqlVersion，摘要只表示选择时的内容。",
				QueryParameters: openapi.CandidateParameters("按相对路径搜索，字面匹配", httpx.DefaultPageSize),
			},
			"GET /environments/{environment}/deploy/templates":  listpage.Operation("按模板名或当前版本搜索"),
			"GET /environments/{environment}/deploy/run-groups": listpage.Operation("按组合模板名搜索"),
			"GET /environments/{environment}/deploy/records": {Description: "所有应用部署按创建时间倒序，先筛选再分页。", QueryParameters: []map[string]any{
				openapi.StringParameter("query", "q", "按名称、应用、服务或来源查找", false),
				{"name": "kind", "in": "query", "description": "部署类型", "schema": map[string]any{"type": "string", "enum": []string{"template", "run-group", "release"}}},
				openapi.StringParameter("query", "application", "只看此应用的软件发布", false),
				openapi.StringParameter("query", "serviceName", "只看此关联服务的模板和组合模板", false),
				openapi.StringParameter("query", "status", "执行或发布状态", false),
				openapi.StringParameter("query", "before", "同环境同条件的上一页 nextCursor", false),
				{"name": "limit", "in": "query", "schema": map[string]any{"type": "integer", "minimum": 1, "maximum": httpx.MaxPageSize, "default": 100}},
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

	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/foundations", Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "listDeployFoundations", Summary: "查询基础软件、环境方案和实例检查结果", Response: foundation.FoundationCatalog{}}, s.handleFoundations)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/foundations", Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, Idempotent: true, Tag: "deploy", OperationID: "setupDeployFoundation", Summary: "启用内置基础软件或新增软件方案", Request: foundation.FoundationSetup{}, Response: foundation.FoundationPlan{}}, s.handleSetupFoundation)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/foundations/{id}/media", Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, Idempotent: true, Tag: "deploy", OperationID: "addFoundationMedia", Summary: "登记本环境基础软件的平台介质", Request: foundation.FoundationMediaInput{}, Response: foundation.FoundationMedia{}}, s.handleFoundationMedia)
	reg(httpx.RouteSpec{Method: "DELETE", Pattern: base + "/foundations/{id}/media/{mediaId}", Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, Idempotent: true, Tag: "deploy", OperationID: "archiveFoundationMedia", Summary: "停止使用平台介质，保留仓库文件与历史记录", Response: FoundationRemoval{}}, s.handleFoundationMedia)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/foundations/{id}/readiness", Permission: perm.PermDeployStackExecute, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "getFoundationReadiness", Summary: "核对执行节点是否在线并已同步所需脚本", Response: foundation.FoundationReadiness{}}, s.handleFoundationReadiness)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/foundations/instances", Permission: perm.PermDeployStackExecute, Scope: httpx.ScopeEnvironment, Idempotent: true, Tag: "deploy", OperationID: "startDeployFoundation", Summary: "安装、接入或重新检查基础软件", Request: foundation.FoundationStart{}, Response: StackRecord{}}, s.handleStartFoundation)
	reg(httpx.RouteSpec{Method: "DELETE", Pattern: base + "/foundations/instances/{stackId}", Permission: perm.PermDeployStackExecute, Scope: httpx.ScopeEnvironment, Idempotent: true, Tag: "deploy", OperationID: "archiveDeployFoundationInstance", Summary: "按最近堆栈移出实例登记，保留服务和部署记录", Response: FoundationRemoval{}}, s.handleArchiveFoundation)
	reg(httpx.RouteSpec{Method: "DELETE", Pattern: base + "/foundations/{id}", Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, Idempotent: true, Tag: "deploy", OperationID: "archiveDeployFoundation", Summary: "移出不再使用的基础软件方案", Response: FoundationRemoval{}}, s.handleArchiveFoundation)

	// Capability-driven step library (returns registered execution.StepExecutor descriptors!)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/step-types", Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "listDeployStepTypes", Summary: "按已注册执行器返回可用步骤类型", Response: DeployStepTypeList{}}, s.handleStepTypes)

	reg(httpx.RouteSpec{
		Method: http.MethodGet, Pattern: repositoryCandidatesPath, Permission: perm.PermDeployTemplateWrite,
		Scope: httpx.ScopeEnvironment, Tag: "deploy",
		OperationID: "listDeploySoftwareFileCandidates", Summary: "分页查询可分发的软件仓库文件",
		Response: software.SoftwareFileCandidates{},
	}, s.handleRepositoryCandidates)

	reg(httpx.RouteSpec{
		Method: http.MethodGet, Pattern: sqlfiles.Route, Permission: perm.PermDeployTemplateWrite,
		Scope: httpx.ScopeEnvironment, Tag: "deploy",
		OperationID: "listDeploySQLFileCandidates", Summary: "分页选择本环境交付文件库的 SQL 文件",
		Response: sqlfiles.SQLFileCandidates{},
	}, s.handleSQLFileCandidates)

	// 环境模板
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/templates", Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "listDeployTemplates", Summary: "查询部署模板列表", Response: DeployTemplateList{}}, s.handleListTemplates)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/templates", Response: TemplateRecord{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, Idempotent: true, Tag: "deploy", OperationID: "createDeployTemplate", Summary: "新建环境本地部署模板", Request: DeployTemplateCreateRequest{}}, s.handleCreateTemplate)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/templates/{id}", Response: TemplateRecord{}, Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "getDeployTemplate", Summary: "获取部署模板详情"}, s.handleGetTemplate)
	reg(httpx.RouteSpec{Method: "PUT", Pattern: base + "/templates/{id}", Response: TemplateRecord{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "updateDeployTemplate", Summary: "修改环境部署模板", Request: DeployTemplateUpdateRequest{}}, s.handleUpdateTemplate)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/templates/{id}/save-as", RequestOptional: true, Response: TemplateRecord{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, Idempotent: true, Tag: "deploy", OperationID: "saveAsDeployTemplate", Summary: "复制指定修订为独立的部署模板", Request: DeployTemplateSaveAsRequest{}}, s.handleSaveAsTemplate)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/templates/{id}/export", Response: TemplateArchive{}, Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "exportDeployTemplate", Summary: "导出部署模板 JSON"}, s.handleExportTemplate)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/templates/preview", Response: TemplatePreview{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "previewDeployTemplate", Summary: "在目标环境核对模板文件", Request: TemplateArchive{}}, s.handlePreviewTemplate)

	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/templates/{id}/versions", Response: TemplateVersionList{}, Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "listDeployTemplateVersions", Summary: "查询模板版本、部署次数及组合模板引用"}, s.handleTemplateVersions)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/templates/{id}/versions/{version}", Response: TemplateRecord{}, Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "getDeployTemplateVersion", Summary: "按版本读取模板"}, s.handleGetTemplate)
	reg(httpx.RouteSpec{Method: "DELETE", Pattern: base + "/templates/{id}/versions/{version}", Response: struct {
		Deleted bool   `json:"deleted"`
		Version string `json:"version"`
	}{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "deleteDeployTemplateVersion", Summary: "删除模板的一个历史版本（当前版本和被组合模板引用的版本不能删）"}, s.handleDeleteTemplateVersion)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/templates/{id}/versions", Response: TemplateRecord{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, Idempotent: true, Tag: "deploy", OperationID: "createDeployTemplateVersion", Summary: "另存新版本并切换当前版本", Request: DeployTemplateVersionCreateRequest{}}, s.handleUpdateTemplate)

	s.registerComponentRoutes(reg)

	// Run groups (composite kernel execution)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/run-groups", Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "listDeployRunGroups", Summary: "查询组合模板列表", Response: DeployRunGroupList{}}, s.handleListRunGroups)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/run-groups", Response: RunGroupRecord{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, Idempotent: true, Tag: "deploy", OperationID: "createDeployRunGroup", Summary: "新建组合模板", Request: DeployRunGroupCreateRequest{}}, s.handleCreateRunGroup)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/run-groups/preview", Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "previewDeployRunGroup", Summary: "预览组合模板草稿的成员、参数和执行顺序", Request: RunGroupPreviewRequest{}, Response: GroupDeployment{}}, s.handlePreviewRunGroup)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/run-groups/{id}", Response: RunGroupRecord{}, Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "getDeployRunGroup", Summary: "读取组合模板（version 指定版本，省略时为当前版本）"}, s.handleGetRunGroup)
	reg(httpx.RouteSpec{Method: "PUT", Pattern: base + "/run-groups/{id}", Response: RunGroupRecord{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "updateDeployRunGroup", Summary: "修改组合模板（覆盖当前版本）", Request: DeployRunGroupUpdateRequest{}}, s.handleUpdateRunGroup)
	reg(httpx.RouteSpec{Method: "DELETE", Pattern: base + "/run-groups/{id}", Response: struct {
		Deleted bool `json:"deleted"`
	}{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "deleteDeployRunGroup", Summary: "删除组合模板及其全部版本（已创建的堆栈不受影响）"}, s.handleDeleteRunGroup)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/run-groups/{id}/versions", Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "listDeployRunGroupVersions", Summary: "查询组合模板版本及部署次数", Response: RunGroupVersionList{}}, s.handleRunGroupVersions)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/run-groups/{id}/versions", Response: RunGroupRecord{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, Idempotent: true, Tag: "deploy", OperationID: "createDeployRunGroupVersion", Summary: "组合模板另存新版本并切换当前版本", Request: DeployRunGroupVersionCreateRequest{}}, s.handleUpdateRunGroup)

	reg(httpx.RouteSpec{
		Method: http.MethodPost, Pattern: stackparams.Route, Permission: perm.PermDeployStackExecute, Scope: httpx.ScopeEnvironment, Tag: "deploy",
		OperationID: "previewDeployStackParameters", Summary: "预览部署参数来源", Request: stackparams.StackParameterPreviewRequest{}, Response: stackparams.StackParameterPreview{},
	}, s.handleStackParameterPreview)

	// Stacks (backed by Execution Kernel with retry failed steps & logs)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/recent-deployments", Response: RecentDeployments{}, Permission: perm.PermDeployRecordRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "recentDeployments", Summary: "按执行开始时间读取最近八次部署摘要"}, s.handleRecentDeployments)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/records", Response: DeploymentPage{}, Permission: perm.PermDeployRecordRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "listDeployments", Summary: "查询模板、组合模板和软件发布的部署记录"}, s.listDeployments)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/stacks", Response: StackRecord{}, Permission: perm.PermDeployStackExecute, Scope: httpx.ScopeEnvironment, Idempotent: true, Tag: "deploy", OperationID: "createDeployStack", Summary: "创建并经统一执行内核启动部署堆栈", Request: stackparams.CreateInput{}}, s.handleCreateStack)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/stacks/{id}", Response: StackRecord{}, Permission: perm.PermDeployRecordRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "getDeployStack", Summary: "获取部署堆栈详情与内核运行状态"}, s.handleGetStack)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/stacks/{id}/logs", Response: StackLogs{}, Permission: perm.PermDeployRecordRead, Scope: httpx.ScopeEnvironment, Tag: "deploy", OperationID: "getDeployStackLogs", Summary: "查询部署堆栈事件与步骤日志"}, s.handleGetStackLogs)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/stacks/{id}/actions/{action}", DuringMaintenance: []string{"cancel", "reconcile", "confirm-succeeded", "abandon"}, Response: StackRecord{}, Permission: perm.PermDeployStackExecute, Scope: httpx.ScopeEnvironment, Idempotent: true, Tag: "deploy", OperationID: "executeDeployStackAction", Summary: "执行部署堆栈命令（终止 cancel、重试失败或带警告步骤 retry、核对 reconcile、确认成功 confirm-succeeded、确认失败 abandon）", Request: execution.ResolutionInput{}, RequestOptional: true}, s.handleStackAction)
}

func (s *Service) handleStepTypes(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.open(w, r, perm.LevelRead)
	if !ok {
		return
	}
	availability, err := s.loadStepAvailability(r.Context(), scope.env)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, DeployStepTypeList{Items: s.stepLibrary(availability.items)})
}
