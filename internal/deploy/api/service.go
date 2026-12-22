// Package api implements the canonical /api/v1 Application Deployment endpoints
// backed by the P5-15 unified Execution Kernel (P5-04 / 方案 6.7 / docs/design/页面设计.md 7.4 & 7.5).
package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"hiops/internal/audit"
	"hiops/internal/deploy/api/listpage"
	"hiops/internal/deploy/api/sqlfiles"
	"hiops/internal/deploy/api/stackparams"
	"hiops/internal/deploy/api/templateusage"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/hostaction"
	"hiops/internal/deploy/stack"
	"hiops/internal/execution"
	"hiops/internal/execution/hoststep"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

func init() {
	schemas := map[string]any{}
	reflected := openapi.NewReflector(schemas)
	reflected.Schema(struct {
		TemplateList    DeployTemplateList
		RunGroupList    DeployRunGroupList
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
	tplListOp := listpage.Operation("按模板名或当前版本搜索")
	tplListOp.ResponseSchema = "DeployTemplateList"
	rgListOp := listpage.Operation("按运行组名搜索")
	rgListOp.ResponseSchema = "DeployRunGroupList"
	schemas["DeployStackCreateRequest"] = stackparams.CreateSchema()
	schemas["DeployTemplate"] = map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":              map[string]any{"type": "string"},
			"name":            map[string]any{"type": "string"},
			"version":         map[string]any{"type": "string"},
			"revision":        map[string]any{"type": "string"},
			"description":     map[string]any{"type": "string"},
			"readOnly":        map[string]any{"type": "boolean"},
			"sourceVersionId": map[string]any{"type": "string"},
			"parameters": map[string]any{
				"type":  "array",
				"items": map[string]any{"$ref": "#/components/schemas/TemplateParam"},
			},
			"updatedAt": map[string]any{"type": "string"},
		},
	}
	schemas["DeployStack"] = map[string]any{
		"type": "object",
		"properties": map[string]any{
			"id":               map[string]any{"type": "string"},
			"name":             map[string]any{"type": "string"},
			"templateId":       map[string]any{"type": "string"},
			"templateVersion":  map[string]any{"type": "string"},
			"templateRevision": map[string]any{"type": "string"},
			"templateName":     map[string]any{"type": "string"},
			"sourceVersionId":  map[string]any{"type": "string"},
			"members": map[string]any{"type": "array", "items": map[string]any{"type": "object", "properties": map[string]any{"key": map[string]any{"type": "string"},
				"templateId":       map[string]any{"type": "string"},
				"templateName":     map[string]any{"type": "string"},
				"templateVersion":  map[string]any{"type": "string"},
				"templateRevision": map[string]any{"type": "string"},
				"sourceVersionId":  map[string]any{"type": "string"}}}},
			"status":         map[string]any{"type": "string"},
			"executionRunId": map[string]any{"type": "string"},
			"createdAt":      map[string]any{"type": "string"},
		},
	}
	openapi.RegisterFragment(openapi.Fragment{
		Name: "deploy_api_v1", Reflected: reflected,
		Schemas: schemas,
		Operations: map[string]openapi.OperationOverride{
			"POST " + stackparams.Route:                                   {Description: "仅预览普通模板的参数来源，不传手填值。需 deploy.template:read 和 deploy.stack:execute。具体标签另需 config.item:read，读取环境全局参数另需 delivery.param:read。"},
			"POST /environments/{project}/deploy/templates":               {RequestSchema: "DeployTemplateCreateRequest", SuccessStatus: "201"},
			"PUT /environments/{project}/deploy/templates/{id}":           {RequestSchema: "DeployTemplateUpdateRequest"},
			"POST /environments/{project}/deploy/templates/{id}/versions": {RequestSchema: "DeployTemplateVersionCreateRequest", SuccessStatus: "201"},
			"DELETE /environments/{project}/deploy/templates/{id}/versions/{version}": {QueryParameters: []map[string]any{
				{"name": "revision", "in": "query", "description": "版本列表里这一行的修订，指定时拒绝删除已变更的版本", "schema": map[string]any{"type": "string"}},
			}},
			"POST /environments/{project}/deploy/templates/{id}/save-as":       {RequestSchema: "DeployTemplateSaveAsRequest", SuccessStatus: "201", RequestBodyOptional: true},
			"POST /environments/{project}/deploy/templates/import":             {RequestSchema: "DeployTemplateImportRequest", SuccessStatus: "201"},
			"POST /environments/{project}/deploy/run-groups":                   {RequestSchema: "DeployRunGroupCreateRequest", SuccessStatus: "201"},
			"POST /environments/{project}/deploy/run-groups/{id}/execute":      {RequestSchema: "DeployRunGroupExecuteRequest", SuccessStatus: "202", RequestBodyOptional: true},
			"POST /environments/{project}/deploy/stacks":                       {RequestSchema: "DeployStackCreateRequest", SuccessStatus: "202", Description: "可选来源核对需同时提交模板版本和修订、configLabelIds 与 parameterSourceRevision。parameters 只传手填键值。来源变化时 409，请刷新后重新确认。"},
			"POST /environments/{project}/deploy/stacks/{id}/actions/{action}": {RequestSchema: "DeployStackActionRequest", RequestBodyOptional: true},
			"GET " + sqlfiles.KittingRoute:                                     sqlfiles.KittingOperation(),
			"GET " + sqlfiles.Route:                                            sqlFileOperation(),
			"GET /environments/{project}/deploy/templates":                     tplListOp,
			"GET /environments/{project}/deploy/run-groups":                    rgListOp,
			"GET " + attachmentCandidatesPath:                                  fileCandidateOperation("选择当前环境文件分发可用的已有文本附件。保存 filePath 为所选 id，执行时重新校验。"),
			"GET " + repositoryCandidatesPath:                                  fileCandidateOperation("须同时具有 deploy.template:write 与 ops.record:read。普通模板 sendFile.config 成对保存 repositoryFileId 与 repositoryFileSha256，准备时重新核验文件和仓库读权。"),
		},
	})
}

// Options configures the canonical /api/v1 Application Deployment service (P5-04).
type Options struct {
	ConfigCredentialKey string
	ControlDB           *sql.DB
	ExecutionService    *execution.Service
	Routes              *httpx.RouteRegistry

	ProjectAuth     func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool)
	OpenEnvDB       func(ctx context.Context, envID string) (*sql.DB, string, error)
	NativeSQLFiles  sqlfiles.Native
	CheckKittingSQL sqlfiles.KittingReader
}

// Service serves canonical /api/v1 templates, components, run-groups, stacks, step-types, and graphs.
type Service struct {
	Options
}

// NewService constructs a P5-04 Application Deployment API service.
func NewService(opts Options) *Service {
	return &Service{Options: opts}
}

// TemplateStep represents one normalized template step in clean /api/v1 schema.
type TemplateStep struct {
	Key             string               `json:"key" label:"步骤标识"`
	Name            string               `json:"name" label:"步骤名称"`
	Type            string               `json:"type" label:"步骤类型" required:"true"`
	DependsOn       []string             `json:"dependsOn,omitempty" label:"前置依赖步骤标识列表"`
	Config          map[string]any       `json:"config,omitempty" label:"步骤配置属性"`
	Policy          execution.StepPolicy `json:"policy,omitempty" label:"步骤执行策略"`
	Disable         bool                 `json:"disable" label:"是否禁用"`
	SourceComponent *ComponentOrigin     `json:"sourceComponent,omitempty" label:"来源组件快照"`

	sealedPassword string
	fromStore      bool
	flat           bool
	inputErrors    []httpx.FieldError
	aliases        map[string]string
	extra          map[string]any
}

// TemplateParam represents one template input parameter (D26: string, host, bool).
// DefaultValue is the single lossless wire representation: omitted when unset,
// and "true" or "false" when explicitly set on a boolean parameter.
type TemplateParam struct {
	Key          string `json:"key" label:"参数名" required:"true" minLength:"1" maxLength:"128"`
	Label        string `json:"label,omitempty" label:"显示名称" maxLength:"128"`
	Type         string `json:"type,omitempty" label:"参数类型" required:"true" enum:"string,host,bool"`
	DefaultValue string `json:"defaultValue,omitempty" label:"默认值" desc:"未设置默认值时省略；布尔参数显式默认值以 \"true\" 或 \"false\" 表示"`
	Description  string `json:"description,omitempty" label:"说明" maxLength:"2000"`
	Required     bool   `json:"required,omitempty" label:"是否必填"`
	Sensitive    bool   `json:"sensitive,omitempty" label:"是否敏感"`

	rawType             json.RawMessage
	hasRawType          bool
	rawDefault          json.RawMessage
	hasRawDefault       bool
	rawDefaultBool      json.RawMessage
	hasRawDefBool       bool
	inputDefaultBool    *bool
	rawKeyInvalid       bool
	rawLabelInvalid     bool
	rawDescInvalid      bool
	rawTypeInvalid      bool
	rawDefaultInvalid   bool
	rawDefaultIsBool    bool
	rawDefaultBoolVal   bool
	rawDefBoolInvalid   bool
	rawRequiredInvalid  bool
	rawSensitiveInvalid bool
}

// DeployTemplateCreateRequest is the request payload for POST /environments/{project}/deploy/templates (G01).
type DeployTemplateCreateRequest struct {
	Name            string          `json:"name" label:"模板名称" required:"true" minLength:"1"`
	Version         string          `json:"version,omitempty" label:"模板版本号" maxLength:"64" desc:"留空默认 1.0.0"`
	Description     string          `json:"description,omitempty" label:"模板描述"`
	ReadOnly        bool            `json:"readOnly,omitempty" label:"是否只读模板" desc:"产品版本来源模板标记为只读"`
	SourceVersionID string          `json:"sourceVersionId,omitempty" label:"来源产品版本编号"`
	Parameters      []TemplateParam `json:"parameters,omitempty" label:"模板参数列表"`
	Steps           []TemplateStep  `json:"steps" label:"部署步骤列表" required:"true"`
}

// DeployTemplateSaveAsRequest is the optional request payload for POST /environments/{project}/deploy/templates/{id}/save-as (G01).
type DeployTemplateSaveAsRequest struct {
	Name        string `json:"name,omitempty" label:"新模板名称" desc:"留空时在原模板名称后追加“-本地副本”"`
	Version     string `json:"version,omitempty" label:"新模板版本号" maxLength:"64" desc:"留空时沿用原模板版本号"`
	Description string `json:"description,omitempty" label:"模板描述" desc:"留空时沿用原模板描述"`
}

// DeployLegacyStepParam covers legacy stepParams items accepted by template import.
type DeployLegacyStepParam struct {
	Name         string `json:"name,omitempty" label:"参数名"`
	Key          string `json:"key,omitempty" label:"参数键"`
	Type         string `json:"type,omitempty" label:"参数类型"`
	VarType      string `json:"varType,omitempty" label:"变量类型"`
	Desc         string `json:"desc,omitempty" label:"参数说明"`
	Description  string `json:"description,omitempty" label:"参数描述"`
	DefaultValue any    `json:"defaultValue,omitempty" label:"默认值"`
	DefaultVal   any    `json:"defaultVal,omitempty" label:"旧默认值"`
	Value        any    `json:"value,omitempty" label:"参数值"`
}

// DeployLegacyDeclaredVar covers legacy declaredVars items accepted by template import.
type DeployLegacyDeclaredVar struct {
	VarName      string `json:"varName,omitempty" label:"变量名"`
	Key          string `json:"key,omitempty" label:"变量键"`
	Name         string `json:"name,omitempty" label:"名称"`
	VarType      string `json:"varType,omitempty" label:"变量类型"`
	Type         string `json:"type,omitempty" label:"参数类型"`
	Desc         string `json:"desc,omitempty" label:"变量说明"`
	Description  string `json:"description,omitempty" label:"变量描述"`
	DefaultVal   any    `json:"defaultVal,omitempty" label:"旧默认值"`
	DefaultValue any    `json:"defaultValue,omitempty" label:"默认值"`
}

// DeployTemplateImportPayload is the template object inside POST /environments/{project}/deploy/templates/import (G01).
type DeployTemplateImportPayload struct {
	ID              string                    `json:"id,omitempty" label:"原模板编号" desc:"导入时忽略并重新生成"`
	Revision        string                    `json:"revision,omitempty" label:"原模板修订" desc:"导入时忽略并重新计算"`
	Name            string                    `json:"name,omitempty" label:"模板名称" desc:"与旧字段 amName 至少填写一项"`
	Version         string                    `json:"version,omitempty" label:"模板版本号" maxLength:"64" desc:"留空时兼容旧字段 amVersion 或默认 1.0.0"`
	Description     string                    `json:"description,omitempty" label:"模板描述" desc:"留空时兼容旧字段 descInfo"`
	ReadOnly        bool                      `json:"readOnly,omitempty" label:"原只读标记" desc:"导入后统一生成可编辑的环境本地模板"`
	SourceVersionID string                    `json:"sourceVersionId,omitempty" label:"原来源产品版本编号" desc:"导入后清空归属"`
	Parameters      []TemplateParam           `json:"parameters,omitempty" label:"模板参数列表"`
	Steps           []TemplateStep            `json:"steps" label:"部署步骤列表" required:"true"`
	CreatedBy       string                    `json:"createdBy,omitempty" label:"原创建人" desc:"导入时以当前操作人为准"`
	UpdatedAt       string                    `json:"updatedAt,omitempty" label:"原更新时间" desc:"导入时以当前时间为准"`
	AMName          string                    `json:"amName,omitempty" label:"旧版模板名称" desc:"兼容旧版导出文件"`
	AMVersion       string                    `json:"amVersion,omitempty" label:"旧版模板版本号" desc:"兼容旧版导出文件"`
	DescInfo        string                    `json:"descInfo,omitempty" label:"旧版模板描述" desc:"兼容旧版导出文件"`
	StepParams      []DeployLegacyStepParam   `json:"stepParams,omitempty" label:"旧版步骤参数列表" desc:"未传 parameters 时生效"`
	DeclaredVars    []DeployLegacyDeclaredVar `json:"declaredVars,omitempty" label:"旧版声明变量列表" desc:"未传 parameters 时生效"`
}

// DeployTemplateImportRequest is the request payload for POST /environments/{project}/deploy/templates/import (G01).
type DeployTemplateImportRequest struct {
	FormatVersion int                         `json:"formatVersion,omitempty" label:"导出格式版本" minimum:"1"`
	Template      DeployTemplateImportPayload `json:"template" label:"部署模板内容" required:"true"`
}

// DeployRunGroupCreateRequest is the request payload for POST /environments/{project}/deploy/run-groups (G01).
type DeployRunGroupCreateRequest struct {
	Name        string           `json:"name" label:"运行组名称" required:"true" minLength:"1"`
	Description string           `json:"description,omitempty" label:"运行组描述"`
	Members     []RunGroupMember `json:"members" label:"模板成员列表" required:"true"`
}

// DeployRunGroupExecuteRequest is the optional request payload for POST /environments/{project}/deploy/run-groups/{id}/execute (G01).
type DeployRunGroupExecuteRequest struct {
	Version            string                     `json:"version,omitempty" label:"运行组版本" maxLength:"64" desc:"省略时启动当前版本"`
	Name               string                     `json:"name,omitempty" label:"堆栈名称" desc:"留空时自动按运行组名称与时间生成"`
	ServiceName        string                     `json:"serviceName,omitempty" label:"服务名称"`
	Parameters         map[string]json.RawMessage `json:"parameters,omitempty" label:"部署参数值" desc:"按成员模板声明的参数键提供字符串、布尔或主机列表值"`
	ConfirmEnvironment string                     `json:"confirmEnvironment,omitempty" label:"生产环境确认名称" desc:"生产环境执行含主机或接口调用步骤时须填写当前环境名称"`
}

// DeployStackActionRequest is the optional request payload for POST /environments/{project}/deploy/stacks/{id}/actions/{action} (G01).
type DeployStackActionRequest struct {
	StepID             string `json:"stepId,omitempty" label:"目标步骤标识" desc:"重试或续跑时可选指定单个失败步骤"`
	TargetID           string `json:"targetId,omitempty" label:"目标编号" desc:"核对、确认成功、确认失败时可选指定单个待核对目标"`
	Rationale          string `json:"rationale,omitempty" label:"操作原因"`
	ConfirmEnvironment string `json:"confirmEnvironment,omitempty" label:"生产环境确认名称" desc:"生产环境执行重试或续跑时须填写当前环境名称"`
}

// TemplateRecord is the clean ISS-24-compliant /api/v1 deployment template object.
type TemplateRecord struct {
	storedApp       string
	ID              string          `json:"id"`
	Revision        string          `json:"revision,omitempty"`
	Name            string          `json:"name"`
	Version         string          `json:"version"`
	Description     string          `json:"description,omitempty"`
	ReadOnly        bool            `json:"readOnly"`
	SourceVersionID string          `json:"sourceVersionId,omitempty"`
	Parameters      []TemplateParam `json:"parameters"`
	Steps           []TemplateStep  `json:"steps"`
	CreatedBy       string          `json:"createdBy,omitempty"`
	UpdatedAt       string          `json:"updatedAt,omitempty"`
}

// RunGroupMember references one template inside a composite run group.
type RunGroupMember struct {
	Key             string   `json:"key" label:"成员标识" desc:"留空时按顺序默认 m1、m2..."`
	TemplateID      string   `json:"templateId" label:"成员模板编号" required:"true" minLength:"1"`
	TemplateVersion string   `json:"templateVersion,omitempty" label:"成员模板版本" maxLength:"64"`
	Name            string   `json:"name,omitempty" label:"成员名称"`
	DependsOn       []string `json:"dependsOn,omitempty" label:"前置依赖成员标识列表"`
}

// RunGroupRecord represents a composite run group executed as one kernel DAG run.
type RunGroupRecord struct {
	ID          string           `json:"id" label:"运行组编号"`
	Name        string           `json:"name" label:"运行组名称" required:"true"`
	Description string           `json:"description,omitempty" label:"运行组描述"`
	Members     []RunGroupMember `json:"members" label:"模板成员列表" required:"true"`
	UpdatedAt   string           `json:"updatedAt,omitempty" label:"更新时间"`
	// Version is the current version; records saved before run groups had
	// versions read as v1 (see runGroupDoc.history).
	Version   string `json:"version,omitempty" label:"运行组版本"`
	UpdatedBy string `json:"updatedBy,omitempty" label:"更新人"`
	Revision  string `json:"revision,omitempty" label:"修订" desc:"修改、另存新版本和删除时回传，用于并发编辑校验；不保存"`
}

// StackRecord represents a deployment stack executed on the P5-15 Execution Kernel.
type StackRecord struct {
	ID               string            `json:"id"`
	Name             string            `json:"name"`
	TemplateID       string            `json:"templateId,omitempty"`
	TemplateVersion  string            `json:"templateVersion,omitempty"`
	TemplateRevision string            `json:"templateRevision,omitempty"`
	TemplateName     string            `json:"templateName,omitempty"`
	SourceVersionID  string            `json:"sourceVersionId,omitempty"`
	Members          []StackMember     `json:"members,omitempty"`
	RunGroupID       string            `json:"runGroupId,omitempty"`
	RunGroupVersion  string            `json:"runGroupVersion,omitempty"`
	ServiceName      string            `json:"serviceName,omitempty"`
	ExecutionRunID   string            `json:"executionRunId"`
	Status           string            `json:"status"`
	Parameters       map[string]string `json:"parameters,omitempty"`
	CreatedBy        string            `json:"createdBy,omitempty"`
	CreatedAt        string            `json:"createdAt,omitempty"`
	Run              *execution.Run    `json:"run,omitempty"`
}

// RegisterRoutes mounts all canonical P5-04 /api/v1 application deployment routes.
func (s *Service) RegisterRoutes(m *http.ServeMux) {
	if s.Routes == nil {
		return
	}
	reg := func(spec httpx.RouteSpec, h http.HandlerFunc) {
		httpx.RegisterAPI(m, s.Routes, spec, h)
	}
	base := "/environments/{project}/deploy"
	listpage.RegisterReferences(reg, s.ProjectAuth, s.OpenEnvDB, visibleScriptVersions)

	// Capability-driven step library (returns registered execution.StepExecutor descriptors!)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/step-types", Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "listDeployStepTypes", Summary: "按已注册执行器返回可用步骤类型"}, s.handleStepTypes)

	reg(httpx.RouteSpec{
		Method: http.MethodGet, Pattern: attachmentCandidatesPath, Permission: perm.PermDeployTemplateWrite,
		Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy",
		OperationID: "listDeployTemplateAttachmentCandidates", Summary: "分页查询可分发的模板附件",
		Response: TemplateAttachmentCandidates{},
	}, s.handleAttachmentCandidates)

	reg(httpx.RouteSpec{
		Method: http.MethodGet, Pattern: repositoryCandidatesPath, Permission: perm.PermDeployTemplateWrite,
		Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy",
		OperationID: "listDeploySoftwareFileCandidates", Summary: "分页查询可分发的软件仓库文本文件",
		Response: SoftwareFileCandidates{},
	}, s.handleRepositoryCandidates)

	reg(httpx.RouteSpec{
		Method: http.MethodGet, Pattern: sqlfiles.Route, Permission: perm.PermDeployTemplateWrite,
		Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy",
		OperationID: "listDeploySQLFileCandidates", Summary: "分页选择本环境原生交付库的 SQL 文件",
		Response: sqlfiles.SQLFileCandidates{},
	}, s.handleSQLFileCandidates)

	reg(httpx.RouteSpec{
		Method: http.MethodGet, Pattern: sqlfiles.KittingRoute, Permission: perm.PermDeployTemplateWrite,
		Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy",
		OperationID: "checkDeployKittingSQLFile", Summary: "核验选取的齐套 SQL 文件", Response: sqlfiles.KittingSQLFile{},
	}, s.handleKittingSQL)

	// Templates (version-owned templates read-only; save-as creates editable env-local copy)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/templates", Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "listDeployTemplates", Summary: "查询部署模板列表", Response: DeployTemplateList{}}, s.handleListTemplates)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/templates", Response: TemplateRecord{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Idempotent: true, Tag: "deploy", OperationID: "createDeployTemplate", Summary: "新建环境本地部署模板", Request: DeployTemplateCreateRequest{}}, s.handleCreateTemplate)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/templates/{id}", Response: TemplateRecord{}, Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "getDeployTemplate", Summary: "获取部署模板详情"}, s.handleGetTemplate)
	reg(httpx.RouteSpec{Method: "PUT", Pattern: base + "/templates/{id}", Response: TemplateRecord{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "updateDeployTemplate", Summary: "修改环境本地部署模板（版本归属只读模板拒绝修改）", Request: DeployTemplateUpdateRequest{}}, s.handleUpdateTemplate)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/templates/{id}/save-as", Response: TemplateRecord{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Idempotent: true, Tag: "deploy", OperationID: "saveAsDeployTemplate", Summary: "将只读版本模板另存为可编辑的环境本地模板", Request: DeployTemplateSaveAsRequest{}}, s.handleSaveAsTemplate)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/templates/{id}/export", Response: struct {
		FormatVersion int            `json:"formatVersion"`
		Template      TemplateRecord `json:"template"`
	}{}, Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "exportDeployTemplate", Summary: "导出部署模板 JSON"}, s.handleExportTemplate)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/templates/import", Response: TemplateRecord{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Idempotent: true, Tag: "deploy", OperationID: "importDeployTemplate", Summary: "导入部署模板 JSON", Request: DeployTemplateImportRequest{}}, s.handleImportTemplate)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/templates/{id}/graph", Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "getDeployTemplateGraph", Summary: "获取部署模板步骤编排图数据"}, s.handleTemplateGraph)

	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/templates/{id}/versions", Response: struct {
		TemplateId     string               `json:"templateId"`
		CurrentVersion string               `json:"currentVersion"`
		Revision       string               `json:"revision"`
		Items          []templateVersionRow `json:"items"`
	}{}, Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "listDeployTemplateVersions", Summary: "查询模板版本、部署次数及运行组引用"}, s.handleTemplateVersions)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/templates/{id}/versions/{version}", Response: TemplateRecord{}, Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "getDeployTemplateVersion", Summary: "按版本读取模板"}, s.handleGetTemplate)
	reg(httpx.RouteSpec{Method: "DELETE", Pattern: base + "/templates/{id}/versions/{version}", Response: struct {
		Deleted bool   `json:"deleted"`
		Version string `json:"version"`
	}{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "deleteDeployTemplateVersion", Summary: "删除模板的一个历史版本（当前版本和被运行组引用的版本不能删）"}, s.handleDeleteTemplateVersion)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/templates/{id}/versions", Response: TemplateRecord{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Idempotent: true, Tag: "deploy", OperationID: "createDeployTemplateVersion", Summary: "另存新版本并切换当前版本", Request: DeployTemplateVersionCreateRequest{}}, s.handleUpdateTemplate)

	s.registerComponentRoutes(reg)

	// Run groups (composite kernel execution)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/run-groups", Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "listDeployRunGroups", Summary: "查询运行组列表", Response: DeployRunGroupList{}}, s.handleListRunGroups)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/run-groups", Response: RunGroupRecord{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Idempotent: true, Tag: "deploy", OperationID: "createDeployRunGroup", Summary: "新建运行组", Request: DeployRunGroupCreateRequest{}}, s.handleCreateRunGroup)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/run-groups/{id}", Response: RunGroupRecord{}, Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "getDeployRunGroup", Summary: "读取运行组（version 指定版本，省略时为当前版本）"}, s.handleGetRunGroup)
	reg(httpx.RouteSpec{Method: "PUT", Pattern: base + "/run-groups/{id}", Response: RunGroupRecord{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "updateDeployRunGroup", Summary: "修改运行组（覆盖当前版本）", Request: DeployRunGroupUpdateRequest{}}, s.handleUpdateRunGroup)
	reg(httpx.RouteSpec{Method: "DELETE", Pattern: base + "/run-groups/{id}", Response: struct {
		Deleted bool `json:"deleted"`
	}{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "deleteDeployRunGroup", Summary: "删除运行组及其全部版本（已创建的堆栈不受影响）"}, s.handleDeleteRunGroup)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/run-groups/{id}/versions", Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "listDeployRunGroupVersions", Summary: "查询运行组版本及部署次数", Response: RunGroupVersionList{}}, s.handleRunGroupVersions)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/run-groups/{id}/versions", Response: RunGroupRecord{}, Permission: perm.PermDeployTemplateWrite, Scope: httpx.ScopeEnvironment, EnvParam: "project", Idempotent: true, Tag: "deploy", OperationID: "createDeployRunGroupVersion", Summary: "运行组另存新版本并切换当前版本", Request: DeployRunGroupVersionCreateRequest{}}, s.handleCreateRunGroupVersion)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/run-groups/{id}/graph", Permission: perm.PermDeployTemplateRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "getDeployRunGroupGraph", Summary: "获取运行组编排图数据"}, s.handleRunGroupGraph)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/run-groups/{id}/execute", Response: StackRecord{}, Permission: perm.PermDeployStackExecute, Scope: httpx.ScopeEnvironment, EnvParam: "project", Idempotent: true, Tag: "deploy", OperationID: "executeDeployRunGroup", Summary: "在统一执行内核上作为组合执行启动运行组", Request: DeployRunGroupExecuteRequest{}}, s.handleExecuteRunGroup)

	reg(httpx.RouteSpec{
		Method: http.MethodPost, Pattern: stackparams.Route, Permission: perm.PermDeployStackExecute, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy",
		OperationID: "previewDeployStackParameters", Summary: "预览普通模板建栈参数来源", Request: stackparams.StackParameterPreviewRequest{}, Response: stackparams.StackParameterPreview{},
	}, s.handleStackParameterPreview)

	// Stacks (backed by Execution Kernel with retry failed steps & logs)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/stacks", Response: StackPage{}, Permission: perm.PermDeployStackRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "listDeployStacks", Summary: "查询部署堆栈列表（按创建倒序分页，q 按名称或服务查找，kind 为 run-group 或 template）"}, s.handleListStacks)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/stacks", Response: StackRecord{}, Permission: perm.PermDeployStackExecute, Scope: httpx.ScopeEnvironment, EnvParam: "project", Idempotent: true, Tag: "deploy", OperationID: "createDeployStack", Summary: "创建并经统一执行内核启动部署堆栈", Request: stackparams.CreateInput{}}, s.handleCreateStack)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/stacks/{id}", Response: StackRecord{}, Permission: perm.PermDeployStackRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "getDeployStack", Summary: "获取部署堆栈详情与内核运行状态"}, s.handleGetStack)
	reg(httpx.RouteSpec{Method: "GET", Pattern: base + "/stacks/{id}/logs", Response: struct {
		StackId        string            `json:"stackId"`
		ExecutionRunId string            `json:"executionRunId"`
		Events         []execution.Event `json:"events"`
	}{}, Permission: perm.PermDeployStackRead, Scope: httpx.ScopeEnvironment, EnvParam: "project", Tag: "deploy", OperationID: "getDeployStackLogs", Summary: "查询部署堆栈事件与步骤日志"}, s.handleGetStackLogs)
	reg(httpx.RouteSpec{Method: "POST", Pattern: base + "/stacks/{id}/actions/{action}", Response: StackRecord{}, Permission: perm.PermDeployStackExecute, Scope: httpx.ScopeEnvironment, EnvParam: "project", Idempotent: true, Tag: "deploy", OperationID: "executeDeployStackAction", Summary: "执行部署堆栈命令（终止 cancel、重试失败或带警告步骤 retry、续跑 resume、核对 reconcile、确认成功 confirm-succeeded、确认失败 abandon）", Request: DeployStackActionRequest{}}, s.handleStackAction)
}

func (s *Service) handleStepTypes(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envID := r.PathValue("project")
	envDB, appID, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	availability, err := s.loadStepAvailability(r.Context(), envID, envDB, appID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": s.deploymentLibrary(availability.items)})
}

// DeployTemplateListItem adds read-only metadata scoped to the list.
// The editable template, version detail and export keep their original wire format.
type DeployTemplateListItem struct {
	TemplateRecord
	DeployCount     int64  `json:"deployCount" label:"当前版本部署次数" minimum:"0" required:"true"`
	UpdatedByName   string `json:"updatedByName,omitempty" label:"当前版本最后更新人姓名"`
	VisibilityScope string `json:"visibilityScope,omitempty" label:"实际可见范围" enum:"environment" desc:"本环境有模板读取权限的用户可见。归属证据不足时省略。"`
}

type DeployRunGroupList struct {
	Items []RunGroupRecord `json:"items" label:"运行组" required:"true"`
	*listpage.Metadata
}

type DeployTemplateList struct {
	*listpage.Metadata
	Items []DeployTemplateListItem `json:"items" label:"当前版本模板" required:"true"`
}

func (s *Service) handleListTemplates(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "viewer")
	if !ok {
		return
	}
	env := r.PathValue("project")
	envDB, app, err := s.OpenEnvDB(r.Context(), env)
	scope := templateScope{env, app}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	page, ok := listpage.Read(w, r)
	if !ok {
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	ctx := r.Context()
	tx, err := envDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		versionFailure(w, err)
		return
	}
	defer tx.Rollback()
	rows, err := page.TemplateRows(ctx, tx, app, limit, func(id string, parent, bridge []byte) (bool, error) {
		h, err := scope.readHistory(id, parent, bridge)
		if errors.Is(err, errScope) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if id == "" {
			return false, errHistory
		}
		x := h.versions[h.current]
		return page.Include(x.Name, x.Version), nil
	})
	if err != nil {
		versionFailure(w, err)
		return
	}
	defer rows.Close()
	items := make([]DeployTemplateListItem, 0, limit)
	current := make(map[string]string, limit)
	recorded := make(map[string]string, limit)
	updaters := make([]string, 0, limit)
	ids := make([]string, 0, limit)
	for rows.Next() {
		var id string
		var parent, bridge []byte
		if err := rows.Scan(&id, &parent, &bridge); err != nil {
			versionFailure(w, err)
			return
		}
		h, err := scope.readHistory(id, parent, bridge)
		if errors.Is(err, errScope) {
			continue
		}
		if err != nil {
			versionFailure(w, err)
			return
		}
		x := h.versions[h.current]
		// Old templates can omit the counter. An explicit but undecodable
		// value must not appear as a verified zero on the list.
		n := x.doc.deployNumText()
		if _, present := x.doc["deployNum"]; id == "" || (present && n == "") {
			versionFailure(w, errHistory)
			return
		}
		current[id] = h.current
		recorded[id] = n
		editor := templateusage.CurrentUpdater(app, x.doc, h.original[h.current])
		updaters = append(updaters, editor)
		if editor != "" {
			ids = append(ids, editor)
		}
		item := DeployTemplateListItem{TemplateRecord: x.TemplateRecord}
		// List and detail both require an environment viewer with template read
		// permission. readHistory already checked all scope aliases. Legacy share
		// is not part of that policy. Leave unbound old versions unlabelled.
		if strings.TrimSpace(env) != "" && strings.TrimSpace(app) != "" && x.doc.text("appId", "appid") == app {
			item.VisibilityScope = "environment"
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	if !page.Complete(len(items)) {
		versionFailure(w, errHistory)
		return
	}
	counts, err := templateusage.StackCounts(ctx, tx, env, app, current)
	if err != nil {
		versionFailure(w, err)
		return
	}
	names, err := templateusage.MemberNames(ctx, tx, env, actor.ID, ids)
	if err != nil {
		versionFailure(w, err)
		return
	}
	for i := range items {
		it := &items[i]
		it.UpdatedByName = names[updaters[i]]
		it.DeployCount, err = deploymentCount(recorded[it.ID], counts[it.ID])
		if err != nil {
			versionFailure(w, err)
			return
		}
	}
	if err = tx.Commit(); err != nil {
		versionFailure(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, DeployTemplateList{Items: items, Metadata: page.Metadata()})
}

func (s *Service) handleCreateTemplate(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var in DeployTemplateCreateRequest
	if !deploymentBody(w, r, &in, false) {
		return
	}
	if strings.TrimSpace(in.Name) == "" {
		httpx.FailField(w, "name", "模板名称不能为空")
		return
	}
	req := TemplateRecord{
		Name:            in.Name,
		Version:         in.Version,
		Description:     in.Description,
		ReadOnly:        in.ReadOnly,
		SourceVersionID: in.SourceVersionID,
		Parameters:      in.Parameters,
		Steps:           in.Steps,
	}
	normParams, paramFields := ValidateAndNormalizeTemplateParams(req.Parameters)
	if len(paramFields) > 0 {
		httpx.FailFields(w, paramFields)
		return
	}
	req.Parameters = normParams
	if !s.validateDeployment(w, r, actor.ID, req.Steps, req.Parameters, false) {
		return
	}
	if req.Version == "" {
		req.Version = "1.0.0"
	}
	envID := r.PathValue("project")
	envDB, appID, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	req.ID = store.UID()
	req.CreatedBy = actor.ID
	req.UpdatedAt = time.Now().UTC().Format(time.RFC3339)

	s.writer(templateScope{envID, appID}, envDB).create(w, r, actor, req, "deploy.template.create", nil)
}

func (s *Service) handleGetTemplate(w http.ResponseWriter, r *http.Request) {
	if tpl, ok := s.readTemplate(w, r); ok {
		httpx.WriteJSON(w, 200, tpl)
	}
}

func (s *Service) handleUpdateTemplate(w http.ResponseWriter, r *http.Request) {
	s.editTemplate(w, r, r.Method == http.MethodPost)
}

func (s *Service) handleSaveAsTemplate(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	envID, tplID := r.PathValue("project"), r.PathValue("id")
	envDB, appID, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	scope := templateScope{envID, appID}
	h, err := scope.history(r.Context(), envDB, tplID, false)
	if err != nil {
		versionFailure(w, err)
		return
	}
	selected, err := scope.requested(r, h)
	if err != nil {
		versionFailure(w, err)
		return
	}
	raw, _ := json.Marshal(selected.doc)
	normParams, paramFields := validateRawTemplateParams(raw)
	if len(paramFields) > 0 {
		httpx.FailFields(w, paramFields)
		return
	}
	var stored struct {
		Steps []json.RawMessage `json:"steps"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		httpx.FailField(w, "steps", "原模板的步骤必须为列表")
		return
	}
	src := selected.TemplateRecord
	src.Parameters = normParams
	var in DeployTemplateSaveAsRequest
	if !deploymentBody(w, r, &in, true) {
		return
	}
	clone := src
	clone.ID = store.UID()
	if strings.TrimSpace(in.Name) != "" {
		clone.Name = strings.TrimSpace(in.Name)
	} else {
		clone.Name = src.Name + "-本地副本"
	}
	if strings.TrimSpace(in.Version) != "" {
		clone.Version = strings.TrimSpace(in.Version)
	}
	if strings.TrimSpace(in.Description) != "" {
		clone.Description = strings.TrimSpace(in.Description)
	}
	clone.ReadOnly = false
	clone.SourceVersionID = ""
	clone.CreatedBy = actor.ID
	clone.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if !s.validateDeployment(w, r, actor.ID, clone.Steps, clone.Parameters, false) {
		return
	}
	s.writer(scope, envDB).create(w, r, actor, clone, "deploy.template.save_as", &selected)
}

func (s *Service) handleExportTemplate(w http.ResponseWriter, r *http.Request) {
	if tpl, ok := s.readTemplate(w, r); ok {
		httpx.WriteJSON(w, 200, map[string]any{"formatVersion": 2, "template": tpl})
	}
}

func (s *Service) handleImportTemplate(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var rawEnv struct {
		Template json.RawMessage `json:"template"`
	}
	if !deploymentBody(w, r, &rawEnv, false) {
		return
	}
	if len(rawEnv.Template) == 0 || isJSONNull(rawEnv.Template) {
		httpx.Fail(w, http.StatusBadRequest, "导入模板 JSON 格式无效或缺少模板名称")
		return
	}
	var rawMap map[string]any
	if err := json.Unmarshal(rawEnv.Template, &rawMap); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "导入模板 JSON 格式无效或缺少模板名称")
		return
	}
	var tpl TemplateRecord
	if err := json.Unmarshal(rawEnv.Template, &tpl); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "导入模板 JSON 格式无效或缺少模板名称")
		return
	}
	if strings.TrimSpace(tpl.Name) == "" {
		tpl.Name, _ = rawMap["amName"].(string)
	}
	if strings.TrimSpace(tpl.Name) == "" {
		httpx.Fail(w, http.StatusBadRequest, "导入模板 JSON 格式无效或缺少模板名称")
		return
	}
	if strings.TrimSpace(tpl.Version) == "" {
		tpl.Version, _ = rawMap["amVersion"].(string)
	}
	if strings.TrimSpace(tpl.Description) == "" {
		tpl.Description, _ = rawMap["descInfo"].(string)
	}
	normParams, paramFields := validateRawTemplateParams(rawEnv.Template)
	if len(paramFields) > 0 {
		httpx.FailFields(w, paramFields)
		return
	}
	tpl.Parameters = normParams
	if !s.validateDeployment(w, r, actor.ID, tpl.Steps, tpl.Parameters, false) {
		return
	}
	envID := r.PathValue("project")
	envDB, appID, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	tpl.ID = store.UID()
	tpl.ReadOnly = false
	tpl.SourceVersionID = ""
	tpl.CreatedBy = actor.ID
	tpl.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if tpl.Version == "" {
		tpl.Version = "1.0.0"
	}
	s.writer(templateScope{envID, appID}, envDB).create(w, r, actor, tpl, "deploy.template.import", nil)
}

func (s *Service) handleTemplateGraph(w http.ResponseWriter, r *http.Request) {
	tpl, ok := s.readTemplate(w, r)
	if !ok {
		return
	}
	nodes := make([]map[string]any, 0, len(tpl.Steps))
	edges := make([]map[string]string, 0)
	for i, st := range tpl.Steps {
		k := stepKey(st, i)
		nodes = append(nodes, map[string]any{"id": k, "label": st.Name, "type": st.Type, "index": i})
		for _, dep := range st.DependsOn {
			edges = append(edges, map[string]string{"from": dep, "to": k})
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"templateId": tpl.ID, "templateVersion": tpl.Version, "templateRevision": tpl.Revision, "nodes": nodes, "edges": edges})
}

func (s *Service) handleListRunGroups(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envID := r.PathValue("project")
	envDB, appID, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	page, ok := listpage.Read(w, r)
	if !ok {
		return
	}
	// One statement snapshot. A group must pass the original member and
	// record checks before contributing to either count.
	const groups = `SELECT id, payload FROM deploy_run_groups WHERE family='dp_appgroup_t' ORDER BY seq DESC`
	query := groups + " LIMIT 100"
	if page != nil {
		query = groups + `,id COLLATE "C"`
	}
	rows, err := envDB.QueryContext(r.Context(), query)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	items := make([]RunGroupRecord, 0)
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			httpx.InternalError(w, err)
			return
		}
		var rec RunGroupRecord
		if !(templateScope{envID, appID}).boundRecord(id, raw, &rec) {
			continue
		}
		if !page.Include(rec.Name) {
			continue
		}
		rec.ID, rec.Revision = id, store.TokenDigest(string(raw))
		if rec.Version == "" {
			rec.Version = "v1"
		}
		items = append(items, rec)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, DeployRunGroupList{Items: items, Metadata: page.Metadata()})
}

func (s *Service) handleCreateRunGroup(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var in DeployRunGroupCreateRequest
	if !deploymentBody(w, r, &in, false) {
		return
	}
	req := RunGroupRecord{
		Name:        in.Name,
		Description: in.Description,
		Members:     in.Members,
	}
	var fields httpx.FieldErrors
	ValidateRunGroupCreate(&fields, req)
	if fields.Any() {
		httpx.FailFields(w, fields.List())
		return
	}
	envID := r.PathValue("project")
	envDB, app, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		versionFailure(w, err)
		return
	}
	scope := templateScope{envID, app}
	tx := scope.begin(w, r, envDB, actor, perm.PermDeployTemplateWrite, nil)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	selected, ok := scope.members(w, r, tx, req.Members, true)
	if !ok {
		return
	}
	for i, tpl := range selected {
		req.Members[i].TemplateVersion = tpl.Version
	}
	req.ID = store.UID()
	req.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	req.Version, req.UpdatedBy = "v1", actor.ID
	raw, err := json.Marshal(struct {
		RunGroupRecord
		App      string            `json:"appId"`
		Versions []runGroupVersion `json:"versions"`
	}{req, app, []runGroupVersion{{Version: req.Version, Description: req.Description, Members: req.Members, UpdatedAt: req.UpdatedAt, UpdatedBy: actor.ID}}})
	if err == nil {
		_, err = (versionWriter{tx}).ExecContext(r.Context(), `INSERT INTO deploy_run_groups(family,id,payload) VALUES('dp_appgroup_t',$1,$2)`, req.ID, raw)
	}
	if err == nil {
		req.Revision, err = storedRevision(r.Context(), tx, req.ID)
	}
	if err != nil {
		versionFailure(w, err)
		return
	}
	if scope.commit(w, r, tx, actor, "deploy.rungroup.create", req.ID, map[string]any{"name": req.Name, "members": len(req.Members)}) {
		httpx.WriteJSON(w, 201, req)
	}
}

func (s *Service) handleRunGroupGraph(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	env := r.PathValue("project")
	db, app, err := s.OpenEnvDB(r.Context(), env)
	if err != nil {
		versionFailure(w, err)
		return
	}
	rg, _, err := (templateScope{env, app}).group(r.Context(), db, r.PathValue("id"), false)
	if err != nil {
		versionFailure(w, err)
		return
	}
	nodes := make([]map[string]any, 0, len(rg.Members))
	edges := make([]map[string]string, 0)
	for i, mem := range rg.Members {
		k := mem.Key
		if k == "" {
			k = fmt.Sprintf("member-%d", i+1)
		}
		nodes = append(nodes, map[string]any{"id": k, "templateId": mem.TemplateID, "templateVersion": mem.TemplateVersion, "label": mem.Name})
		for _, dep := range mem.DependsOn {
			edges = append(edges, map[string]string{"from": dep, "to": k})
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"runGroupId": r.PathValue("id"), "nodes": nodes, "edges": edges})
}

func (s *Service) handleExecuteRunGroup(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	envID, rgID := r.PathValue("project"), r.PathValue("id")
	envDB, appID, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	scope := templateScope{envID, appID}
	var in DeployRunGroupExecuteRequest
	if !deploymentBody(w, r, &in, true) {
		return
	}
	doc, groupRaw, err := scope.groupDoc(r.Context(), envDB, rgID, false)
	if err != nil {
		versionFailure(w, err)
		return
	}
	rg, found := doc.at(in.Version)
	if !found {
		httpx.FailField(w, "version", "运行组版本不存在，请重新选择")
		return
	}
	var fields httpx.FieldErrors
	ValidateRunGroupMembers(&fields, rg.Members)
	if fields.Any() {
		httpx.FailFields(w, fields.List())
		return
	}

	availability, err := s.loadStepAvailability(r.Context(), envID, envDB, appID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}

	// Flatten member templates into ONE composite execution kernel DAG run!
	var steps []execution.StepSpec
	memberTemplates, ok := scope.members(w, r, envDB, rg.Members, false)
	if !ok {
		return
	}
	memberLastStep := map[string][]string{}
	ValidateRunGroupCompositeStepKeys(&fields, rg.Members, memberTemplates)
	if fields.Any() {
		httpx.FailFields(w, fields.List())
		return
	}
	requiresConfirm := includesAPI(memberTemplates)
	for _, tpl := range memberTemplates {
		for _, st := range tpl.Steps {
			if !st.Disable && hoststep.Fields(st.Type) != nil {
				requiresConfirm = true
			}
		}
	}
	if requiresConfirm {
		if err := httpx.RequireProductionConfirm(r.Context(), s.ControlDB, envID, in.ConfirmEnvironment); err != nil {
			httpx.RespondReleaseError(w, err)
			return
		}
	}
	mergedParams := mergeRunGroupMemberParams(&fields, memberTemplates)
	resolvedParams := ResolveStackParameters(&fields, mergedParams, in.Parameters)
	builder := stepContext{ctx: r.Context(), db: envDB, app: appID, actor: actor.ID, confirm: in.ConfirmEnvironment, apiParams: map[string]bool{}, values: resolvedParams, definitions: mergedParams}
	for mi, mem := range rg.Members {
		mk := RunGroupMemberKey(mem, mi)
		var baseDeps []string
		for index, dep := range mem.DependsOn {
			ends, ok := memberLastStep[dep]
			if !ok {
				fields.Add(fmt.Sprintf("members[%d].dependsOn[%d]", mi, index), "前置成员没有可执行步骤，请调整依赖")
				continue
			}
			baseDeps = append(baseDeps, ends...)
		}
		part, err := s.deploymentSpecs(r, builder, &fields, availability, memberTemplates[mi], mi+1, mk+":", baseDeps)
		if err != nil {
			repositoryStepError(w, err)
			return
		}
		if len(part) > 0 {
			// P-05: a dependent member waits for every open end of this one.
			memberLastStep[mk] = OpenEnds(part)
		}
		steps = append(steps, part...)
	}
	if fields.Any() {
		httpx.FailFields(w, fields.List())
		return
	}
	if len(steps) == 0 {
		httpx.Fail(w, http.StatusUnprocessableEntity, "运行组未包含可执行步骤")
		return
	}
	stackName := strings.TrimSpace(in.Name)
	if stackName == "" {
		stackName = rg.Name + "-" + time.Now().UTC().Format("20060102150405")
	}
	plan := stackPlan{
		stack:     StackRecord{Name: stackName, RunGroupID: rgID, RunGroupVersion: rg.Version, ServiceName: strings.TrimSpace(in.ServiceName), Parameters: builder.stackParameters()},
		templates: memberTemplates, groupRaw: groupRaw, members: rg.Members, steps: steps,
	}
	if requiresConfirm {
		plan.confirm = &in.ConfirmEnvironment
	}
	s.admitStack(w, r, envDB, scope, actor, plan)
}

func (s *Service) handleListStacks(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envID := r.PathValue("project")
	envDB, appID, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	// P-16: page by seq so older stacks stay reachable; the search and the
	// run-group filter apply to the whole list, not just the current page.
	qv := r.URL.Query()
	limit, _ := strconv.Atoi(qv.Get("limit"))
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	before, _ := strconv.ParseInt(qv.Get("before"), 10, 64)
	needle := strings.ToLower(strings.TrimSpace(qv.Get("q")))
	kind := qv.Get("kind")
	if kind == "app" {
		kind = "template"
	}
	if kind != "run-group" && kind != "template" {
		kind = ""
	}
	rows, err := envDB.QueryContext(r.Context(), `SELECT id, seq, payload FROM deploy_stacks WHERE family='dp_stack_v1'
 AND ($1::bigint<=0 OR seq<$1)
 AND ($2='' OR strpos(lower(coalesce(payload->>'name','')),$2)>0 OR strpos(lower(coalesce(payload->>'serviceName','')),$2)>0)
 AND ($3='' OR ($3='run-group')=(coalesce(payload->>'runGroupId','')<>''))
 ORDER BY seq DESC LIMIT $4`, before, needle, kind, limit+1)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer rows.Close()
	items := make([]StackRecord, 0)
	var lastSeq int64
	var more bool
	for rows.Next() {
		var id string
		var seq int64
		var raw []byte
		if err := rows.Scan(&id, &seq, &raw); err != nil {
			httpx.InternalError(w, err)
			return
		}
		if len(items) == limit {
			more = true
			break
		}
		lastSeq = seq
		var st StackRecord
		if !(templateScope{envID, appID}).boundRecord(id, raw, &st) {
			continue
		}
		st.ID = id
		items = append(items, st)
	}
	if err := rows.Err(); err != nil {
		httpx.InternalError(w, err)
		return
	}
	_ = rows.Close()
	histories := make(map[string]*templateHistory)
	scope := templateScope{envID, appID}
	for i := range items {
		s.resolveStackRun(r.Context(), envDB, envID, &items[i])
		scope.filterStackParameters(r.Context(), envDB, &items[i], histories)
	}
	page := StackPage{Items: items}
	if more {
		page.NextCursor = strconv.FormatInt(lastSeq, 10)
	}
	httpx.WriteJSON(w, http.StatusOK, page)
}

// StackPage is one page of deploy stacks, newest first.
type StackPage struct {
	Items      []StackRecord `json:"items" label:"部署堆栈" required:"true"`
	NextCursor string        `json:"nextCursor,omitempty" label:"下一页游标" desc:"作为 before 传入取更早的堆栈，没有更多时省略"`
}

type stackSelection struct {
	binding  stackparams.Binding
	defs     []stackparams.Definition
	revision string
}

func (s *Service) handleStackParameterPreview(w http.ResponseWriter, r *http.Request) {
	scope, ok := s.componentScope(w, r, "operator")
	if !ok {
		return
	}
	var req stackparams.StackParameterPreviewRequest
	if !deploymentBody(w, r, &req, false) || !req.Validate(w) {
		return
	}
	_, preview, _, ok := s.selectStackParameters(w, r, scope, req, "")
	if ok {
		httpx.WriteJSON(w, http.StatusOK, preview)
	}
}

// Pin the template, the authorization decisions and all selected sources to
// one snapshot. The locked admission repeats the checks before persistence.
func (s *Service) selectStackParameters(w http.ResponseWriter, r *http.Request, scope componentScope, req stackparams.StackParameterPreviewRequest, expected string) (tpl TemplateRecord, preview stackparams.StackParameterPreview, selection *stackSelection, ok bool) {
	ctx := r.Context()
	tx, err := scope.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	h, err := (templateScope{scope.env, scope.app}).history(ctx, tx, req.TemplateID, false)
	if err != nil {
		versionFailure(w, err)
		return
	}
	snapshot, err := h.selectVersion(req.TemplateVersion)
	if err != nil {
		versionFailure(w, err)
		return
	}
	tpl = snapshot.TemplateRecord
	if tpl.storedApp != scope.app || tpl.ReadOnly || tpl.SourceVersionID != "" {
		versionFailure(w, errScope)
		return
	}
	if tpl.Revision != req.TemplateRevision {
		stackparams.Changed(w)
		return
	}
	raw, err := json.Marshal(snapshot.doc)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	params, issues := validateRawTemplateParams(raw)
	if len(issues) > 0 {
		httpx.FailField(w, "parameters", "模板参数声明无效，请核对模板版本")
		return
	}
	protected := stackparams.ProtectedKeys(snapshot.doc)
	defs := make([]stackparams.Definition, 0, len(params))
	for _, p := range params {
		d := stackparams.Definition{Key: p.Key, Kind: p.Type, Sensitive: p.Sensitive || protected[p.Key]}
		if !d.Sensitive {
			d.Default = p.DefaultValue
		}
		defs = append(defs, d)
	}
	tpl.Parameters = params
	selection = &stackSelection{binding: stackparams.Binding{Actor: scope.actor.ID, Subject: scope.actor.SubjectType, Env: scope.env, App: scope.app, Request: req}, defs: defs, revision: expected}
	preview, ok = selection.binding.Resolve(w, ctx, tx, defs, s.ConfigCredentialKey, expected, false)
	return
}

func (s *Service) handleCreateStack(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var in stackparams.CreateInput
	if !deploymentBody(w, r, &in, false) {
		return
	}
	if strings.TrimSpace(in.TemplateID) == "" {
		httpx.FailField(w, "templateId", "templateId 必填")
		return
	}
	envID := r.PathValue("project")
	if err := httpx.RequireProductionConfirm(r.Context(), s.ControlDB, envID, in.ConfirmEnvironment); err != nil {
		httpx.RespondReleaseError(w, err)
		return
	}
	envDB, appID, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	scope := templateScope{envID, appID}
	var tpl TemplateRecord
	var fields httpx.FieldErrors
	var selection *stackSelection
	var protectedKeys map[string]bool
	if in.WithSources {
		req := in.Selection()
		if !req.Validate(w) {
			return
		}
		if in.ParameterSourceRevision == "" {
			httpx.FailField(w, "parameterSourceRevision", "请先刷新参数")
			return
		}
		var preview stackparams.StackParameterPreview
		tpl, preview, selection, ok = s.selectStackParameters(w, r, componentScope{db: envDB, app: appID, env: envID, actor: actor}, req, in.ParameterSourceRevision)
		if !ok {
			return
		}
		in.Parameters = preview.Values(&fields, in.Parameters)
		if fields.Any() {
			httpx.FailFields(w, fields.List())
			return
		}
	} else {
		h, err := scope.history(r.Context(), envDB, in.TemplateID, false)
		if errors.Is(err, errScope) && in.TemplateVersion == "" {
			httpx.FailField(w, "templateId", "请选择当前环境内的模板")
			return
		}
		if err != nil {
			versionFailure(w, err)
			return
		}
		snapshot, err := h.selectVersion(in.TemplateVersion)
		if err != nil {
			versionFailure(w, err)
			return
		}
		tpl = snapshot.TemplateRecord
		protectedKeys = stackparams.ProtectedKeys(snapshot.doc)
	}
	if len(tpl.Steps) == 0 {
		httpx.FailField(w, "steps", "模板未包含任何步骤，不能创建部署堆栈")
		return
	}
	availability, err := s.loadStepAvailability(r.Context(), envID, envDB, appID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	resolvedParams := ResolveStackParameters(&fields, tpl.Parameters, in.Parameters)
	builder := stepContext{ctx: r.Context(), db: envDB, app: appID, actor: actor.ID, confirm: in.ConfirmEnvironment, apiParams: map[string]bool{}, protected: protectedKeys, definitions: tpl.Parameters, values: resolvedParams}
	steps, err := s.deploymentSpecs(r, builder, &fields, availability, tpl, 0, "", nil)
	if err != nil {
		repositoryStepError(w, err)
		return
	}
	if fields.Any() {
		httpx.FailFields(w, fields.List())
		return
	}
	stackName := strings.TrimSpace(in.Name)
	if stackName == "" {
		stackName = tpl.Name + "-" + time.Now().UTC().Format("20060102150405")
	}
	// Stack readers may lack configuration or delivery read rights. Never
	// copy automatically loaded source values to the public stack or replay.
	public := builder.stackParameters()
	if selection != nil {
		public = nil
	}
	s.admitStack(w, r, envDB, scope, actor, stackPlan{
		selection: selection,
		stack: StackRecord{
			Name: stackName, TemplateID: tpl.ID, TemplateName: tpl.Name,
			TemplateVersion: tpl.Version, TemplateRevision: tpl.Revision, SourceVersionID: tpl.SourceVersionID,
			ServiceName: strings.TrimSpace(in.ServiceName), Parameters: public,
		},
		templates: []TemplateRecord{tpl},
		members:   []RunGroupMember{{TemplateID: tpl.ID, TemplateVersion: in.TemplateVersion}},
		steps:     steps, confirm: &in.ConfirmEnvironment,
	})
}

func (s *Service) handleGetStack(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "viewer")
	if !ok {
		return
	}
	envID, id := r.PathValue("project"), r.PathValue("id")
	envDB, appID, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	var raw []byte
	if err := envDB.QueryRowContext(r.Context(), `SELECT payload FROM deploy_stacks WHERE family='dp_stack_v1' AND id=$1`, id).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			readLegacyStackDetail(w, r, envDB, stack.CheckScope{Request: r, Env: envID, App: appID, ID: id, Actor: actor.ID})
		} else {
			httpx.InternalError(w, err)
		}
		return
	}
	var st StackRecord
	if !(templateScope{envID, appID}).boundRecord(id, raw, &st) {
		httpx.Fail(w, 404, "部署堆栈不存在")
		return
	}
	st.ID = id
	s.resolveStackRun(r.Context(), envDB, envID, &st)
	(templateScope{envID, appID}).filterStackParameters(r.Context(), envDB, &st, nil)
	httpx.WriteJSON(w, http.StatusOK, st)
}

// Older stacks may still contain values that are no longer persisted on
// admission. Only project keys verified against every pinned member. Never
// substitute the template's current version for a missing historical revision.
func (s templateScope) filterStackParameters(ctx context.Context, q componentReader, st *StackRecord, histories map[string]*templateHistory) {
	if len(st.Parameters) == 0 {
		return
	}
	members := st.Members
	if st.RunGroupID == "" {
		members = []StackMember{{TemplateID: st.TemplateID, TemplateVersion: st.TemplateVersion, TemplateRevision: st.TemplateRevision}}
	}
	values := st.Parameters
	st.Parameters = nil
	if len(members) == 0 {
		return
	}
	public := make(map[string]bool)
	for _, m := range members {
		if m.TemplateID == "" || m.TemplateVersion == "" || m.TemplateRevision == "" {
			return
		}
		h, cached := histories[m.TemplateID]
		if !cached {
			var err error
			h, err = s.history(ctx, q, m.TemplateID, false)
			if err != nil {
				return
			}
			if histories != nil {
				histories[m.TemplateID] = h
			}
		}
		x, ok := s.pinned(h, m.TemplateID, m.TemplateVersion, m.TemplateRevision)
		if !ok {
			return
		}
		for _, param := range x.Parameters {
			key := strings.TrimSpace(param.Key)
			if allowed, seen := public[key]; !seen || allowed {
				public[key] = !param.Sensitive && !param.rawSensitiveInvalid
			}
		}
		for key := range stackparams.ProtectedKeys(x.doc) {
			public[key] = false
		}
	}
	for key := range values {
		if !public[key] {
			delete(values, key)
		}
	}
	st.Parameters = values
}

func stackRunSharedWithOther(ctx context.Context, envDB *sql.DB, stackID, runID string) (bool, error) {
	if envDB == nil || stackID == "" || runID == "" {
		return false, nil
	}
	var shared bool
	err := envDB.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM deploy_stacks WHERE family='dp_stack_v1' AND id<>$1 AND payload->>'executionRunId'=$2)`,
		stackID, runID,
	).Scan(&shared)
	return shared, err
}

// stackRunMatches checks whether a live execution run (or legacy embedded snapshot)
// provably belongs to this stack's environment, kind, source template/run-group,
// pinned version/revision, members, and creator.
func stackRunMatches(envID string, st StackRecord, run *execution.Run, live bool) bool {
	if st.ExecutionRunID == "" || run == nil || run.ID == "" || run.ID != st.ExecutionRunID {
		return false
	}
	if live {
		if run.EnvID != envID || run.Kind != execution.KindTemplate {
			return false
		}
	} else {
		if run.EnvID != "" && run.EnvID != envID {
			return false
		}
		if run.Kind != "" && run.Kind != execution.KindTemplate {
			return false
		}
	}
	if st.CreatedBy != "" && run.Actor != "" && run.Actor != st.CreatedBy {
		return false
	}
	isRunGroup := st.RunGroupID != ""
	if isRunGroup && st.TemplateID != "" {
		return false
	}
	expectedRef := st.TemplateID
	if isRunGroup {
		expectedRef = st.RunGroupID
	}
	if expectedRef != "" {
		if live {
			if run.SourceRef != expectedRef {
				return false
			}
		} else if run.SourceRef != "" && run.SourceRef != expectedRef {
			return false
		}
	}
	rawInputs := bytes.TrimSpace(run.Inputs)
	var inputs map[string]any
	if len(rawInputs) > 0 && !bytes.Equal(rawInputs, []byte("null")) {
		if err := json.Unmarshal(rawInputs, &inputs); err != nil || inputs == nil {
			return false
		}
	}
	if len(inputs) == 0 {
		if live && (st.TemplateRevision != "" || st.RunGroupVersion != "" || len(st.Members) > 0) {
			return false
		}
		return true
	}
	strField := func(k string) (string, bool) {
		v, ok := inputs[k]
		if !ok || v == nil {
			return "", false
		}
		s, ok := v.(string)
		return s, ok
	}
	if isRunGroup {
		if tid, ok := strField("templateId"); ok && tid != "" {
			return false
		}
		if rgID, ok := strField("runGroupId"); ok && rgID != "" && rgID != st.RunGroupID {
			return false
		} else if !ok && live {
			return false
		}
		if st.RunGroupVersion != "" {
			rgVer, ok := strField("runGroupVersion")
			if !ok || rgVer != st.RunGroupVersion {
				return false
			}
		}
		if len(st.Members) > 0 {
			rawMem, exists := inputs["members"]
			if !exists {
				return false
			}
			enc, err := json.Marshal(rawMem)
			if err != nil {
				return false
			}
			var gotMembers []StackMember
			if json.Unmarshal(enc, &gotMembers) != nil || !slices.Equal(gotMembers, st.Members) {
				return false
			}
		}
		return true
	}
	if rgID, ok := strField("runGroupId"); ok && rgID != "" {
		return false
	}
	if _, hasMembers := inputs["members"]; hasMembers {
		return false
	}
	tplID, hasTplID := strField("templateId")
	if hasTplID && tplID != "" && st.TemplateID != "" && tplID != st.TemplateID {
		return false
	}
	if live && st.TemplateRevision != "" && (!hasTplID || tplID != st.TemplateID) {
		return false
	}
	if st.TemplateVersion != "" {
		tplVer, hasTplVer := strField("templateVersion")
		if (hasTplVer || hasTplID) && tplVer != st.TemplateVersion {
			return false
		}
	}
	if st.TemplateRevision != "" {
		tplRev, hasTplRev := strField("templateRevision")
		if !hasTplRev || tplRev != st.TemplateRevision {
			return false
		}
	}
	return true
}

func (s *Service) resolveStackRun(ctx context.Context, envDB *sql.DB, envID string, st *StackRecord) {
	if !stackRunMatches(envID, *st, st.Run, false) {
		st.Run = nil
	}
	if st.ExecutionRunID == "" || s.ExecutionService == nil {
		return
	}
	shared, err := stackRunSharedWithOther(ctx, envDB, st.ID, st.ExecutionRunID)
	if err != nil {
		return
	}
	if shared {
		st.Run = nil
		return
	}
	run, rerr := s.ExecutionService.GetRun(ctx, envID, st.ExecutionRunID)
	if rerr != nil {
		return
	}
	if !stackRunMatches(envID, *st, &run, true) {
		st.Run = nil
		return
	}
	st.Status = run.Status
	st.Run = &run
}

// Only a missing v1 row reaches this read. The ops snapshot also checks
// for a newly created v1 record, so a collision cannot bind an old member.
func readLegacyStackDetail(w http.ResponseWriter, r *http.Request, db *sql.DB, scope stack.CheckScope) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	if err = scope.Authorize(ctx, tx, false); err != nil {
		if errors.Is(err, stack.ErrCheckDenied) {
			httpx.Fail(w, http.StatusForbidden, stack.ErrCheckDenied.Error())
		} else {
			httpx.InternalError(w, err)
		}
		return
	}
	b, err := scope.Read(ctx, tx, false)
	if err != nil && !errors.Is(err, sql.ErrNoRows) && !errors.Is(err, stack.ErrCheckChanged) && !errors.Is(err, stack.ErrCheckConfig) {
		httpx.InternalError(w, err)
		return
	}
	member := err == nil && b.Legacy && b.Binding != "" && len(b.Members) == 1 && b.Members[0].MemberID == scope.ID
	if err == nil && !member {
		member, err = b.SaltCommandAvailable(ctx, tx)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
	}
	if !member ||
		b.Config.TemplateID == "" || b.Config.TemplateVersion == "" ||
		!templateDoc(b.Doc).matches(scope.ID, "id") || !templateDoc(b.Doc).matches(b.Config.TemplateID, "templateId") ||
		!templateDoc(b.Doc).matches(b.Config.TemplateVersion, "templateVersion") {
		httpx.Fail(w, http.StatusNotFound, "部署堆栈不存在")
		return
	}
	// The legacy member has no kernel run. Never expose its stored document.
	httpx.WriteJSON(w, http.StatusOK, StackRecord{ID: scope.ID, Name: scope.ID, Status: "unknown",
		TemplateID: b.Config.TemplateID, TemplateVersion: b.Config.TemplateVersion})
}

func (s *Service) handleGetStackLogs(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	envID, id := r.PathValue("project"), r.PathValue("id")
	envDB, appID, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	var raw []byte
	if err := envDB.QueryRowContext(r.Context(), `SELECT payload FROM deploy_stacks WHERE family='dp_stack_v1' AND id=$1`, id).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			httpx.Fail(w, http.StatusNotFound, "部署堆栈不存在")
		} else {
			httpx.InternalError(w, err)
		}
		return
	}
	var st StackRecord
	if !(templateScope{envID, appID}).boundRecord(id, raw, &st) {
		httpx.Fail(w, 404, "部署堆栈不存在")
		return
	}
	st.ID = id
	events := make([]execution.Event, 0)
	if st.ExecutionRunID != "" {
		if s.ExecutionService == nil {
			httpx.InternalError(w, errors.New("执行记录读取服务不可用"))
			return
		}
		shared, serr := stackRunSharedWithOther(r.Context(), envDB, st.ID, st.ExecutionRunID)
		if serr != nil {
			httpx.InternalError(w, serr)
			return
		}
		if shared {
			httpx.Fail(w, http.StatusConflict, "堆栈关联的执行记录归属不一致，请核对执行记录")
			return
		}
		run, rerr := s.ExecutionService.GetRun(r.Context(), envID, st.ExecutionRunID)
		if rerr != nil {
			if errors.Is(rerr, sql.ErrNoRows) {
				httpx.WriteJSON(w, http.StatusOK, map[string]any{"stackId": id, "executionRunId": st.ExecutionRunID, "events": events})
				return
			}
			httpx.InternalError(w, rerr)
			return
		}
		if !stackRunMatches(envID, st, &run, true) {
			httpx.Fail(w, http.StatusConflict, "堆栈关联的执行记录归属不一致，请核对执行记录")
			return
		}
		var lerr error
		events, lerr = s.ExecutionService.ListEventsAfter(r.Context(), envID, st.ExecutionRunID, 0, 200)
		if lerr != nil {
			httpx.InternalError(w, lerr)
			return
		}
		if events == nil {
			events = make([]execution.Event, 0)
		}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"stackId": id, "executionRunId": st.ExecutionRunID, "events": events})
}

func deployAPIRequestID(w http.ResponseWriter, r *http.Request) string {
	src := w.Header()
	if src.Get(httpx.RequestIDHeader) == "" && r != nil {
		src = r.Header
	}
	return httpx.SetRequestID(w.Header(), src)
}

// stackActionPublicMessage extracts only typed, sentinel, or known unwrapped
// business rejections from CancelRun/RetryRun. Database, driver, or wrapped
// internal errors are never forwarded.
func stackActionPublicMessage(action string, err error) (string, bool) {
	var conflict execution.TargetLockConflict
	if errors.As(err, &conflict) {
		return conflict.Error(), true
	}
	if errors.Is(err, execution.ErrTargetLocked) {
		return execution.ErrTargetLocked.Error(), true
	}
	if errors.Is(err, execution.ErrAPICallUnknown) {
		return execution.ErrAPICallUnknown.Error(), true
	}
	if errors.Is(err, sql.ErrNoRows) {
		return "当前环境的堆栈执行记录不存在", true
	}
	if errors.Unwrap(err) != nil {
		return "", false
	}
	msg := err.Error()
	if action == "cancel" {
		if msg == "执行已处于终态，不能取消" {
			return msg, true
		}
		return "", false
	}
	switch msg {
	case "文件收集请重新选择目标并确认授权后新建作业",
		"执行尚在运行中，不能重复重试",
		"接口请求已有发送记录，不能重发，请先核对上游结果",
		"请核对主机操作原回执，不能重复执行",
		"接口调用的原授权、规则或能力已变化，请重新核对",
		"没有可重试的失败步骤":
		return msg, true
	}
	if strings.HasPrefix(msg, "目标 ") && strings.HasSuffix(msg, " 处于待核对状态，先对待核对项做核对、确认成功或放弃") {
		return "存在处于待核对状态的目标，请先核对、确认成功或放弃", true
	}
	if strings.HasPrefix(msg, "目标 ") && strings.HasSuffix(msg, "仍在运行中，拒绝重复重试") {
		return "目标上一次关联作业仍在运行中，拒绝重复重试", true
	}
	return "", false
}

func writeStackActionError(w http.ResponseWriter, r *http.Request, action string, err error) {
	if fe, ok := httpx.AsFieldErrors(err); ok {
		httpx.FailFields(w, fe.List())
		return
	}
	var re *httpx.ReleaseError
	if errors.As(err, &re) {
		httpx.RespondReleaseError(w, re)
		return
	}
	if msg, ok := stackActionPublicMessage(action, err); ok {
		httpx.Fail(w, http.StatusConflict, msg)
		return
	}
	reqID := deployAPIRequestID(w, r)
	log.Printf("request failed id=%s: deploy stack action=%s (type=%T)", reqID, action, err)
	if action == "cancel" {
		httpx.Fail(w, http.StatusConflict, "取消部署堆栈执行未能确认，请核对执行记录")
		return
	}
	httpx.Fail(w, http.StatusConflict, "重试部署堆栈执行未能确认，请核对执行记录")
}

func (s *Service) handleStackAction(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	envID, id, action := r.PathValue("project"), r.PathValue("id"), strings.TrimSpace(r.PathValue("action"))
	envDB, appID, err := s.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	var raw []byte
	if err := envDB.QueryRowContext(r.Context(), `SELECT payload FROM deploy_stacks WHERE family='dp_stack_v1' AND id=$1`, id).Scan(&raw); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			reqID := deployAPIRequestID(w, r)
			log.Printf("request failed id=%s: deploy stack lookup (type=%T)", reqID, err)
		}
		httpx.Fail(w, http.StatusNotFound, "部署堆栈不存在")
		return
	}
	var st StackRecord
	if !(templateScope{envID, appID}).boundRecord(id, raw, &st) {
		httpx.Fail(w, 404, "部署堆栈不存在")
		return
	}
	st.ID = id
	switch action {
	case "cancel", "retry", "resume", "reconcile", "confirm-succeeded", "abandon":
	default:
		httpx.Fail(w, http.StatusBadRequest, "不支持的堆栈操作: "+action)
		return
	}
	var body DeployStackActionRequest
	if !deploymentBody(w, r, &body, true) {
		return
	}
	if action == "retry" || action == "resume" {
		if err := httpx.RequireProductionConfirm(r.Context(), s.ControlDB, envID, body.ConfirmEnvironment); err != nil {
			httpx.RespondReleaseError(w, err)
			return
		}
	}
	if st.ExecutionRunID == "" || s.ExecutionService == nil {
		httpx.Fail(w, http.StatusConflict, "无法读取当前环境的堆栈执行记录")
		return
	}
	shared, serr := stackRunSharedWithOther(r.Context(), envDB, st.ID, st.ExecutionRunID)
	if serr != nil {
		reqID := deployAPIRequestID(w, r)
		log.Printf("request failed id=%s: deploy stack action=%s ownership check (type=%T)", reqID, action, serr)
		httpx.Fail(w, http.StatusConflict, "无法读取当前环境的堆栈执行记录")
		return
	}
	if shared {
		httpx.Fail(w, http.StatusConflict, "堆栈关联的执行记录归属不一致，拒绝执行控制操作")
		return
	}
	current, readErr := s.ExecutionService.GetRun(r.Context(), envID, st.ExecutionRunID)
	if readErr != nil {
		if action == "cancel" && !errors.Is(readErr, sql.ErrNoRows) {
			writeStackActionError(w, r, action, readErr)
			return
		}
		if !errors.Is(readErr, sql.ErrNoRows) {
			reqID := deployAPIRequestID(w, r)
			log.Printf("request failed id=%s: deploy stack action=%s read run (type=%T)", reqID, action, readErr)
		}
		httpx.Fail(w, http.StatusConflict, "无法读取当前环境的堆栈执行记录")
		return
	}
	if !stackRunMatches(envID, st, &current, true) {
		httpx.Fail(w, http.StatusConflict, "堆栈关联的执行记录归属不一致，拒绝执行控制操作")
		return
	}
	in := execution.ResolutionInput{
		StepID:    body.StepID,
		TargetID:  body.TargetID,
		Rationale: body.Rationale,
		ActorID:   actor.ID,
		ActorName: actor.Username,
		ActorType: actor.SubjectType,
	}
	var run execution.Run
	switch action {
	case "cancel":
		run, err = s.ExecutionService.CancelRun(r.Context(), envID, st.ExecutionRunID, in)
	case "retry", "resume":
		availability, checkErr := s.loadStepAvailability(r.Context(), envID, envDB, appID)
		if checkErr != nil {
			httpx.InternalError(w, checkErr)
			return
		}
		if fields := append(availability.retryFields(current, body.StepID), s.validateConfigRetry(r, envDB, appID, current, body.StepID)...); len(fields) > 0 {
			httpx.FailFields(w, fields)
			return
		}
		run, err = s.ExecutionService.RetryRun(r.Context(), envID, st.ExecutionRunID, in)
		if err == nil {
			_, _ = s.ExecutionService.AdvanceRun(r.Context(), run.ID)
			run, _ = s.ExecutionService.GetRun(r.Context(), envID, run.ID)
		}
	// P-08: results that are unconfirmed or wait for a person can be settled from
	// the stack itself, as on the execution page.
	case "reconcile":
		run, err = s.ExecutionService.ReconcileTarget(r.Context(), envID, st.ExecutionRunID, in)
	case "confirm-succeeded":
		run, err = s.ExecutionService.ConfirmSucceeded(r.Context(), envID, st.ExecutionRunID, in)
	case "abandon":
		run, err = s.ExecutionService.AbandonTarget(r.Context(), envID, st.ExecutionRunID, in)
	}
	if err == nil && (action == "reconcile" || action == "confirm-succeeded" || action == "abandon") {
		_, _ = s.ExecutionService.AdvanceRun(r.Context(), run.ID)
		run, _ = s.ExecutionService.GetRun(r.Context(), envID, run.ID)
	}
	if err != nil {
		var reason httpx.Rejection
		if (action == "reconcile" || action == "confirm-succeeded" || action == "abandon") && errors.As(err, &reason) {
			httpx.Fail(w, http.StatusConflict, string(reason))
			return
		}
		writeStackActionError(w, r, action, err)
		return
	}
	st.Status = run.Status
	st.Run = &run
	s.recordEnvAudit(r.Context(), envID, actor, "deploy.stack."+action, id, map[string]any{"executionRunId": run.ID})
	(templateScope{envID, appID}).filterStackParameters(r.Context(), envDB, &st, nil)
	httpx.WriteJSON(w, http.StatusOK, st)
}

func encodeTemplatePayload(appID string, tpl TemplateRecord) []byte {
	params := make([]TemplateParam, len(tpl.Parameters))
	for i, p := range tpl.Parameters {
		params[i] = normalizeTemplateParamForRead(p)
	}
	doc := map[string]any{
		"appId":           appID,
		"name":            tpl.Name,
		"amName":          tpl.Name,
		"version":         tpl.Version,
		"amVersion":       tpl.Version,
		"description":     tpl.Description,
		"descInfo":        tpl.Description,
		"readOnly":        tpl.ReadOnly,
		"sourceVersionId": tpl.SourceVersionID,
		"parameters":      params,
		"steps":           storedDeploymentSteps(tpl.Steps),
		"createdBy":       tpl.CreatedBy,
		"updatedAt":       tpl.UpdatedAt,
	}
	raw, _ := json.Marshal(doc)
	return raw
}

func decodeTemplatePayload(id string, raw []byte) TemplateRecord {
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	var tpl TemplateRecord
	_ = json.Unmarshal(raw, &tpl)
	tpl.ID = id
	tpl.storedApp, _ = m["appId"].(string)
	if tpl.Name == "" {
		tpl.Name, _ = m["amName"].(string)
	}
	if tpl.Version == "" {
		tpl.Version, _ = m["amVersion"].(string)
	}
	if tpl.Description == "" {
		tpl.Description, _ = m["descInfo"].(string)
	}
	if _, hasParams := m["parameters"]; hasParams {
		if tpl.Parameters == nil {
			tpl.Parameters = []TemplateParam{}
		} else {
			for i, p := range tpl.Parameters {
				tpl.Parameters[i] = normalizeTemplateParamForRead(p)
			}
		}
	} else {
		tpl.Parameters = decodeLegacyTemplateParams(m)
	}
	if tpl.Steps == nil {
		tpl.Steps = []TemplateStep{}
	}
	for i := range tpl.Steps {
		tpl.Steps[i].fromStore = true
		tpl.Steps[i].readHostCredential()
		protectLegacyConfig(&tpl.Steps[i])
		protectLegacyAPI(&tpl.Steps[i])
	}
	if tpl.SourceVersionID != "" {
		projectVersionTemplate(&tpl)
	}
	return tpl
}

func projectVersionTemplate(tpl *TemplateRecord) {
	hasParam := func(key string) bool {
		for _, p := range tpl.Parameters {
			if p.Key == key {
				return true
			}
		}
		return false
	}
	ensureParam := func(p TemplateParam) {
		if !hasParam(p.Key) {
			tpl.Parameters = append(tpl.Parameters, p)
		}
	}
	for i := range tpl.Steps {
		st := &tpl.Steps[i]
		if st.Config == nil {
			st.Config = map[string]any{}
		}
		switch st.Type {
		case "sqlTool":
			delete(st.Config, "connectionUrl")
			delete(st.Config, "username")
			delete(st.Config, "password")
			delete(st.Config, "paramSnapshotId")
			if ref, _ := st.Config["connectionRef"].(string); strings.TrimSpace(ref) == "" {
				st.Config["connectionRef"] = "${DB_CONNECTION_REF}"
				ensureParam(TemplateParam{
					Key:         "DB_CONNECTION_REF",
					Type:        ParamTypeString,
					Required:    true,
					Description: "本环境已登记数据库连接名称",
				})
			}
		case "script":
			if _, provided, _ := contract.FormatHostParamValue(st.Config["hosts"]); !provided {
				st.Config["hosts"] = "${TARGET_HOSTS}"
				ensureParam(TemplateParam{
					Key:         "TARGET_HOSTS",
					Type:        ParamTypeHost,
					Required:    true,
					Description: "目标部署主机",
				})
			}
		}
	}
}

func (s *Service) recordEnvAudit(ctx context.Context, envID string, actor httpx.Actor, action, resID string, detail map[string]any) {
	if s.ControlDB == nil {
		return
	}
	actorType := actor.SubjectType
	if actorType == "" || actorType == store.SubjectTypePersonalToken {
		actorType = "user"
	}
	_ = audit.RecordEnv(ctx, s.ControlDB, audit.Event{
		ProjectID:    envID,
		ActorType:    actorType,
		ActorID:      actor.ID,
		ActorName:    actor.Username,
		Action:       action,
		ResourceType: "deploy",
		ResourceID:   resID,
		Outcome:      "success",
		Detail:       detail,
	})
}

// StackMember identifies the exact content admitted for one group member.
type StackMember struct {
	Key              string `json:"key"`
	TemplateID       string `json:"templateId"`
	TemplateName     string `json:"templateName"`
	TemplateVersion  string `json:"templateVersion"`
	TemplateRevision string `json:"templateRevision"`
	SourceVersionID  string `json:"sourceVersionId,omitempty"`
}

// An omitted selector chooses the current version. Null, blank, or a
// duplicate selector may not accidentally turn a pinned request into one.
func deploymentBody(w http.ResponseWriter, r *http.Request, dst any, optional bool) bool {
	if r.Body == nil || r.Body == http.NoBody {
		if optional {
			return true
		}
		httpx.Fail(w, 400, "请求体 JSON 格式无效")
		return false
	}
	dec := json.NewDecoder(r.Body)
	var raw json.RawMessage
	err := dec.Decode(&raw)
	if optional && errors.Is(err, io.EOF) {
		return true
	}
	if err != nil || dec.Decode(new(any)) != io.EOF || len(raw) == 0 || raw[0] != '{' {
		httpx.Fail(w, 400, "请求体 JSON 格式无效")
		return false
	}
	if field := invalidSelector(raw, "", r.Method == http.MethodPut); field != "" {
		httpx.FailField(w, field, "请明确填写唯一有效的版本或修订")
		return false
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		httpx.Fail(w, 400, "请求体字段格式无效")
		return false
	}
	return true
}

func invalidSelector(raw []byte, path string, edit bool) string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return path + "body"
	}
	seen := map[string]bool{}
	for dec.More() {
		name, _ := dec.Token()
		key, _ := name.(string)
		var value json.RawMessage
		if dec.Decode(&value) != nil {
			return path + "body"
		}
		lower := strings.ToLower(key)
		switch lower {
		case "templateversion", "baseversion", "baserevision", "expectedrevision", "version", "templateid", "members", "steps", "removedlegacystepkeys":
			if seen[lower] {
				return path + key
			}
			seen[lower] = true
		default:
			continue
		}
		if lower == "members" && path == "" {
			var members []json.RawMessage
			if json.Unmarshal(value, &members) != nil {
				return key
			}
			for i, m := range members {
				if field := invalidSelector(m, fmt.Sprintf("members[%d].", i), false); field != "" {
					return field
				}
			}
		} else if lower == "templateversion" || lower == "baseversion" || lower == "baserevision" || lower == "expectedrevision" || (edit && lower == "version") {
			var v string
			if json.Unmarshal(value, &v) != nil || strings.TrimSpace(v) == "" {
				return path + key
			}
		}
	}
	return ""
}

func (s templateScope) boundRecord(id string, raw []byte, dst any) bool {
	d, err := parseDoc(raw)
	if err != nil || !s.owns(d) || !d.matches(id, "id") {
		return false
	}
	if _, group := dst.(*RunGroupRecord); group && !d.matches(id, "groupId") {
		return false
	}
	for _, m := range d.children("members") {
		if !s.owns(m) {
			return false
		}
	}
	return json.Unmarshal(raw, dst) == nil
}

func (s templateScope) group(ctx context.Context, q componentReader, id string, lock bool) (RunGroupRecord, []byte, error) {
	query := `SELECT payload FROM deploy_run_groups WHERE family='dp_appgroup_t' AND id=$1`
	if lock {
		query += " FOR UPDATE"
	}
	var raw []byte
	var g RunGroupRecord
	if err := q.QueryRowContext(ctx, query, id).Scan(&raw); err != nil {
		return g, nil, err
	}
	if !s.boundRecord(id, raw, &g) {
		return g, nil, errScope
	}
	return g, raw, nil
}

func (s templateScope) members(w http.ResponseWriter, r *http.Request, q componentReader, members []RunGroupMember, lock bool) ([]TemplateRecord, bool) {
	cache := map[string]*templateHistory{}
	var fields httpx.FieldErrors
	templates := make([]TemplateRecord, len(members))
	for i, m := range members {
		h := cache[m.TemplateID]
		if h == nil {
			var err error
			h, err = s.history(r.Context(), q, m.TemplateID, lock)
			if errors.Is(err, sql.ErrNoRows) || errors.Is(err, errScope) {
				fields.Add(fmt.Sprintf("members[%d].templateId", i), "找不到当前环境中的模板，请重新选择")
				continue
			}
			if err != nil {
				versionFailure(w, err)
				return nil, false
			}
			cache[m.TemplateID] = h
		}
		selected, err := h.selectVersion(m.TemplateVersion)
		if err != nil {
			fields.Add(fmt.Sprintf("members[%d].templateVersion", i), "模板版本不存在，请重新选择")
			continue
		}
		templates[i] = selected.TemplateRecord
		// Typed parameters omit legacy protection flags. Restore them from
		// the pinned revision before merging same-name group parameters.
		if protected := stackparams.ProtectedKeys(selected.doc); len(protected) > 0 {
			params := slices.Clone(selected.Parameters)
			for j := range params {
				if protected[strings.TrimSpace(params[j].Key)] {
					params[j].Sensitive = true
				}
			}
			templates[i].Parameters = params
		}
	}
	if fields.Any() {
		httpx.FailFields(w, fields.List())
		return nil, false
	}
	return templates, true
}

type stackPlan struct {
	selection *stackSelection
	stack     StackRecord
	groupRaw  []byte
	templates []TemplateRecord
	members   []RunGroupMember
	steps     []execution.StepSpec
	confirm   *string
}

// Keep preflight outside the transaction (it may query other services).
// After the lock, repeat resolution including every implicit current choice.
func (s *Service) admitStack(w http.ResponseWriter, r *http.Request, db *sql.DB, scope templateScope, actor httpx.Actor, plan stackPlan) {
	ctx := r.Context()
	tx := scope.begin(w, r, db, actor, perm.PermDeployStackExecute, plan.confirm)
	if tx == nil {
		return
	}
	defer tx.Rollback()
	st := plan.stack
	ref, action := st.TemplateID, "deploy.stack.create"
	if st.RunGroupID != "" {
		ref, action = st.RunGroupID, "deploy.rungroup.execute"
		_, raw, err := scope.group(ctx, tx, ref, true)
		if err != nil {
			versionFailure(w, err)
			return
		}
		if !bytes.Equal(raw, plan.groupRaw) {
			versionFailure(w, errRevision)
			return
		}
	}
	var locked []TemplateRecord
	if x := plan.selection; x != nil {
		h, err := scope.history(ctx, tx, ref, true)
		if errors.Is(err, sql.ErrNoRows) {
			stackparams.Changed(w)
			return
		}
		if err != nil {
			versionFailure(w, err)
			return
		}
		selected, err := h.selectVersion(x.binding.Request.TemplateVersion)
		if err != nil || selected.Revision != x.binding.Request.TemplateRevision {
			stackparams.Changed(w)
			return
		}
		if selected.storedApp != scope.app || selected.ReadOnly {
			versionFailure(w, errScope)
			return
		}
		if _, ok := x.binding.Resolve(w, ctx, tx, x.defs, s.ConfigCredentialKey, x.revision, true); !ok {
			return
		}
		locked = []TemplateRecord{selected.TemplateRecord}
	} else {
		var ok bool
		locked, ok = scope.members(w, r, tx, plan.members, true)
		if !ok {
			return
		}
	}
	for i, t := range locked {
		if t.Revision != plan.templates[i].Revision {
			versionFailure(w, errRevision)
			return
		}
		if st.RunGroupID != "" {
			st.Members = append(st.Members, StackMember{
				Key: RunGroupMemberKey(plan.members[i], i), TemplateID: t.ID, TemplateName: t.Name,
				TemplateVersion: t.Version, TemplateRevision: t.Revision, SourceVersionID: t.SourceVersionID,
			})
		}
	}
	versionSQL := map[string]boundVersionSQL{}
	for i, t := range locked {
		if !t.ReadOnly || strings.TrimSpace(t.SourceVersionID) == "" {
			continue
		}
		prefix := ""
		if st.RunGroupID != "" {
			prefix = RunGroupMemberKey(plan.members[i], i) + ":"
		}
		for stepIdx, spec := range plan.steps {
			if spec.ExecutorType != "sqlTool" {
				continue
			}
			if prefix != "" && !strings.HasPrefix(spec.Key, prefix) {
				continue
			}
			var in struct {
				SQLFile string `json:"sqlFile"`
			}
			if json.Unmarshal(spec.Input, &in) != nil {
				continue
			}
			sqlFile := strings.TrimSpace(in.SQLFile)
			if sqlFile == "" {
				continue
			}
			digest, msg, err := loadVersionSQLDigest(ctx, s.ControlDB, scope.env, t.SourceVersionID, sqlFile)
			if err != nil {
				versionFailure(w, err)
				return
			}
			if msg != "" {
				field := fmt.Sprintf("steps[%d].config.sqlFile", stepIdx)
				if st.RunGroupID != "" {
					field = fmt.Sprintf("members[%d].steps[0].config.sqlFile", i)
				}
				httpx.FailField(w, field, msg)
				return
			}
			versionSQL[spec.Key] = boundVersionSQL{VersionID: t.SourceVersionID, SQLFile: sqlFile, SHA256: digest}
		}
	}
	for i, spec := range plan.steps {
		if spec.PreparedHostAction {
			if err := hostaction.Recheck(ctx, tx, scope.env, scope.app, actor.ID, spec); err != nil {
				httpx.FailField(w, fmt.Sprintf("steps[%d].config.hosts", i), "主机、脚本登记或权限已变化，请重新核对")
				return
			}
		}
	}
	// The actor-scoped HTTP response cache handles normal replay. If it
	// disappears, a committed deployment must not create a second stack.
	key, alternate := stackRunKeys(r, actor.ID, plan.steps)
	if key != "" {
		var id string
		err := tx.QueryRowContext(ctx, `SELECT id FROM exec_runs WHERE env_id=$1 AND idempotency_key IN ($2,$3) LIMIT 1`, scope.env, key, alternate).Scan(&id)
		if err == nil {
			httpx.Fail(w, 409, "部署已受理，请核对原执行记录")
			return
		}
		if !errors.Is(err, sql.ErrNoRows) {
			versionFailure(w, err)
			return
		}
	}
	detail := map[string]any{}
	if st.RunGroupID == "" {
		detail["templateId"], detail["templateVersion"], detail["templateRevision"] = st.TemplateID, st.TemplateVersion, st.TemplateRevision
	} else {
		detail["runGroupId"], detail["runGroupVersion"], detail["members"] = st.RunGroupID, st.RunGroupVersion, st.Members
	}
	binding, err := json.Marshal(detail)
	if err != nil {
		versionFailure(w, err)
		return
	}
	run, err := s.ExecutionService.CreateRunTx(ctx, tx, execution.CreateRunRequest{
		EnvID: scope.env, Kind: execution.KindTemplate, Name: st.Name, ServiceName: st.ServiceName, SourceRef: ref, Actor: actor.ID, ActorType: actor.SubjectType,
		Inputs: binding, Steps: plan.steps, IdempotencyKey: key,
	})
	if err != nil {
		reqID := deployAPIRequestID(w, r)
		log.Printf("request failed id=%s: deploy stack admit run (type=%T)", reqID, err)
		httpx.Fail(w, 409, "部署执行未受理，请核对依赖、执行状态与重复请求")
		return
	}
	st.ID, st.ExecutionRunID, st.Status, st.CreatedBy, st.CreatedAt = store.UID(), run.ID, run.Status, actor.ID, time.Now().UTC().Format(time.RFC3339)
	raw, err := json.Marshal(struct {
		StackRecord
		App        string                     `json:"appId"`
		VersionSQL map[string]boundVersionSQL `json:"versionSqlBindings,omitempty"`
	}{st, scope.app, versionSQL})
	if err == nil {
		_, err = (versionWriter{tx}).ExecContext(ctx, `INSERT INTO deploy_stacks(family,id,payload) VALUES('dp_stack_v1',$1,$2)`, st.ID, raw)
	}
	if err != nil {
		versionFailure(w, err)
		return
	}
	detail["executionRunId"] = run.ID
	if !scope.commit(w, r, tx, actor, action, st.ID, detail) {
		return
	}
	// No dispatch before commit. If refresh fails, keep the committed IDs.
	_, _ = s.ExecutionService.AdvanceRun(ctx, run.ID)
	if fresh, err := s.ExecutionService.GetRun(ctx, scope.env, run.ID); err == nil {
		run = fresh
	}
	st.Run, st.Status = &run, run.Status
	httpx.WriteJSON(w, 202, st)
}
