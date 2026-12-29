package api

import (
	"encoding/json"
	"hiops/internal/deploy/contract"

	"hiops/internal/deploy/api/listpage"
	"hiops/internal/execution"
	"hiops/internal/httpx"
)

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

	passwordRef string // deploy_template_passwords
	inputErrors []httpx.FieldError
}

// DeployTemplateCreateRequest is the request payload for POST /environments/{environment}/deploy/templates (G01).
type DeployTemplateCreateRequest struct {
	Name        string                   `json:"name" label:"模板名称" required:"true" minLength:"1"`
	Version     string                   `json:"version,omitempty" label:"模板版本号" maxLength:"64" desc:"留空默认 1.0.0"`
	Description string                   `json:"description,omitempty" label:"模板描述"`
	Parameters  []contract.TemplateParam `json:"parameters,omitempty" label:"模板参数列表"`
	Steps       []TemplateStep           `json:"steps" label:"部署步骤列表" required:"true"`
}

// DeployTemplateSaveAsRequest is the optional request payload for POST /environments/{environment}/deploy/templates/{id}/save-as (G01).
type DeployTemplateSaveAsRequest struct {
	Name        string `json:"name,omitempty" label:"新模板名称" desc:"留空时在原模板名称后追加“-本地副本”"`
	Version     string `json:"version,omitempty" label:"新模板版本号" maxLength:"64" desc:"留空时沿用原模板版本号"`
	Description string `json:"description,omitempty" label:"模板描述" desc:"留空时沿用原模板描述"`
}

// DeployTemplateImportRequest is the request payload for POST /environments/{environment}/deploy/templates/import (G01).
type DeployTemplateImportRequest struct {
	FormatVersion int                         `json:"formatVersion" label:"导出格式版本" required:"true" minimum:"1"`
	Template      DeployTemplateCreateRequest `json:"template" label:"部署模板内容" required:"true"`
}

// DeployRunGroupCreateRequest is the request payload for POST /environments/{environment}/deploy/run-groups (G01).
type DeployRunGroupCreateRequest struct {
	Name        string           `json:"name" label:"运行组名称" required:"true" minLength:"1"`
	Description string           `json:"description,omitempty" label:"运行组描述"`
	Members     []RunGroupMember `json:"members" label:"模板成员列表" required:"true"`
}

// DeployRunGroupExecuteRequest is the optional request payload for POST /environments/{environment}/deploy/run-groups/{id}/execute (G01).
type DeployRunGroupExecuteRequest struct {
	ExpectedRevision   string                     `json:"expectedRevision,omitempty" label:"核对的运行组修订" desc:"从运行组详情读取，已变更则拒绝启动"`
	Version            string                     `json:"version,omitempty" label:"运行组版本" maxLength:"64" desc:"省略时启动当前版本"`
	Name               string                     `json:"name,omitempty" label:"堆栈名称" desc:"留空时自动按运行组名称与时间生成"`
	ServiceName        string                     `json:"serviceName,omitempty" label:"服务名称"`
	Parameters         map[string]json.RawMessage `json:"parameters,omitempty" label:"部署参数值" desc:"按成员模板声明的参数键提供字符串、布尔或主机列表值"`
	ConfirmEnvironment string                     `json:"confirmEnvironment,omitempty" label:"生产环境确认名称" desc:"生产环境执行含主机或接口调用步骤时须填写当前环境名称"`
}

// TemplateRecord is one version of a deployment template.
type TemplateRecord struct {
	ID              string                   `json:"id"`
	Revision        string                   `json:"revision"`
	Name            string                   `json:"name"`
	Version         string                   `json:"version"`
	Description     string                   `json:"description,omitempty"`
	ReadOnly        bool                     `json:"readOnly"`
	SourceVersionID string                   `json:"sourceVersionId,omitempty"`
	Parameters      []contract.TemplateParam `json:"parameters" required:"true"`
	Steps           []TemplateStep           `json:"steps" required:"true"`
	CreatedBy       string                   `json:"createdBy,omitempty"`
	UpdatedAt       string                   `json:"updatedAt"`
}

// RunGroupMember references one template inside a composite run group.
type RunGroupMember struct {
	Key             string   `json:"key" label:"成员标识" desc:"留空时按顺序默认 m1、m2..."`
	TemplateID      string   `json:"templateId" label:"成员模板编号" required:"true" minLength:"1"`
	TemplateVersion string   `json:"templateVersion,omitempty" label:"成员模板版本" maxLength:"64"`
	DependsOn       []string `json:"dependsOn,omitempty" label:"前置依赖成员标识列表"`
}

// RunGroupRecord represents a composite run group executed as one kernel DAG run.
type RunGroupRecord struct {
	ID          string           `json:"id" label:"运行组编号"`
	Name        string           `json:"name" label:"运行组名称" required:"true"`
	Description string           `json:"description,omitempty" label:"运行组描述"`
	Members     []RunGroupMember `json:"members" label:"模板成员列表" required:"true"`
	UpdatedAt   string           `json:"updatedAt" label:"更新时间" required:"true"`
	Version     string           `json:"version" label:"运行组版本" required:"true"`
	UpdatedBy   string           `json:"updatedBy,omitempty" label:"更新人"`
	Revision    string           `json:"revision" label:"修订" required:"true" desc:"修改、另存新版本和删除时回传，用于并发编辑校验"`
}

// StackInfo 是列表与详情共用的堆栈来源和执行状态。
type StackInfo struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	TemplateID       string `json:"templateId,omitempty"`
	TemplateVersion  string `json:"templateVersion,omitempty"`
	TemplateRevision string `json:"templateRevision,omitempty"`
	TemplateName     string `json:"templateName,omitempty"`
	RunGroupID       string `json:"runGroupId,omitempty"`
	RunGroupVersion  string `json:"runGroupVersion,omitempty"`
	RunGroupName     string `json:"runGroupName,omitempty"`
	ServiceName      string `json:"serviceName,omitempty"`
	ExecutionRunID   string `json:"executionRunId"`
	Status           string `json:"status"`
	CreatedBy        string `json:"createdBy,omitempty"`
	CreatedAt        string `json:"createdAt"`
	StartedAt        string `json:"startedAt,omitempty"`
	CanRetry         bool   `json:"canRetry" label:"存在可重试步骤" required:"true"`
}

// StackListItem 只包含展示和操作入口需要的摘要。
type StackListItem struct {
	StackInfo
	MemberCount int `json:"memberCount" label:"成员数量" required:"true"`
}

// StackRecord 是建栈、操作和详情使用的完整堆栈。
type StackRecord struct {
	StackInfo
	execution.ResolutionOptions
	SourceVersionID string            `json:"sourceVersionId,omitempty"`
	Members         []StackMember     `json:"members,omitempty"`
	Parameters      map[string]string `json:"parameters,omitempty"`
	Run             *execution.Run    `json:"run,omitempty"`
}

type StackLogs struct {
	StackID        string            `json:"stackId"`
	ExecutionRunID string            `json:"executionRunId"`
	Events         []execution.Event `json:"events" label:"最近执行事件" required:"true"`
}

// The list needs counts and availability, never the editable documents.
type DeployTemplateListItem struct {
	ID              string `json:"id"`
	Revision        string `json:"revision"`
	Version         string `json:"version"`
	Name            string `json:"name"`
	Description     string `json:"description,omitempty"`
	ReadOnly        bool   `json:"readOnly"`
	SourceVersionID string `json:"sourceVersionId,omitempty"`
	UpdatedAt       string `json:"updatedAt"`
	StepCount       int    `json:"stepCount" label:"步骤数量" minimum:"0" required:"true"`
	ParameterCount  int    `json:"parameterCount" label:"参数数量" minimum:"0" required:"true"`
	Runnable        bool   `json:"runnable" label:"至少有一个启用的步骤" required:"true"`
	DeployCount     int64  `json:"deployCount" label:"当前版本部署次数" minimum:"0" required:"true"`
	UpdatedByName   string `json:"updatedByName,omitempty" label:"当前版本最后更新人姓名"`
}

type RunGroupSummary struct {
	ID          string `json:"id" label:"运行组编号"`
	Name        string `json:"name" label:"运行组名称"`
	Version     string `json:"version" label:"当前版本"`
	Revision    string `json:"revision" label:"运行组修订"`
	MemberCount int    `json:"memberCount" label:"成员数量" minimum:"0" required:"true"`
	Description string `json:"description,omitempty" label:"运行组描述"`
	UpdatedAt   string `json:"updatedAt" label:"更新时间"`
}

type DeployRunGroupList struct {
	Items []RunGroupSummary `json:"items" label:"运行组" required:"true"`
	listpage.Metadata
}

type DeployTemplateList struct {
	listpage.Metadata
	Items []DeployTemplateListItem `json:"items" label:"当前版本模板" required:"true"`
}

// DeployTemplateUpdateRequest is the request payload for PUT /environments/{environment}/deploy/templates/{id} (G01).
type DeployTemplateUpdateRequest struct {
	Name             string                   `json:"name,omitempty" label:"模板名称"`
	Version          string                   `json:"version,omitempty" label:"模板版本号" maxLength:"64" desc:"省略时沿用当前版本"`
	BaseVersion      string                   `json:"baseVersion,omitempty" label:"基础版本号" maxLength:"64"`
	ExpectedRevision string                   `json:"expectedRevision,omitempty" label:"期望当前修订" desc:"用于并发编辑乐观锁校验"`
	BaseRevision     string                   `json:"baseRevision,omitempty" label:"基础版本修订"`
	Description      *string                  `json:"description,omitempty" label:"模板描述"`
	Steps            []TemplateStep           `json:"steps,omitempty" label:"部署步骤列表"`
	Parameters       []contract.TemplateParam `json:"parameters,omitempty" label:"模板参数列表"`
}

// DeployTemplateVersionCreateRequest is the request payload for POST /environments/{environment}/deploy/templates/{id}/versions (G01).
type DeployTemplateVersionCreateRequest struct {
	Name             string                   `json:"name,omitempty" label:"模板名称"`
	Version          string                   `json:"version" label:"新模板版本号" required:"true" minLength:"1" maxLength:"64"`
	BaseVersion      string                   `json:"baseVersion,omitempty" label:"基础版本号" maxLength:"64"`
	ExpectedRevision string                   `json:"expectedRevision,omitempty" label:"期望当前修订" desc:"用于并发编辑乐观锁校验"`
	BaseRevision     string                   `json:"baseRevision,omitempty" label:"基础版本修订"`
	Description      *string                  `json:"description,omitempty" label:"模板描述"`
	Steps            []TemplateStep           `json:"steps,omitempty" label:"部署步骤列表"`
	Parameters       []contract.TemplateParam `json:"parameters,omitempty" label:"模板参数列表"`
}
