package api

import (
	"encoding/json"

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

	wrongType []string // fields that hold another JSON type
}

// DeployTemplateCreateRequest is the request payload for POST /environments/{environment}/deploy/templates (G01).
type DeployTemplateCreateRequest struct {
	Name        string          `json:"name" label:"模板名称" required:"true" minLength:"1"`
	Version     string          `json:"version,omitempty" label:"模板版本号" maxLength:"64" desc:"留空默认 1.0.0"`
	Description string          `json:"description,omitempty" label:"模板描述"`
	Parameters  []TemplateParam `json:"parameters,omitempty" label:"模板参数列表"`
	Steps       []TemplateStep  `json:"steps" label:"部署步骤列表" required:"true"`
}

// DeployTemplateSaveAsRequest is the optional request payload for POST /environments/{environment}/deploy/templates/{id}/save-as (G01).
type DeployTemplateSaveAsRequest struct {
	Name        string `json:"name,omitempty" label:"新模板名称" desc:"留空时在原模板名称后追加“-本地副本”"`
	Version     string `json:"version,omitempty" label:"新模板版本号" maxLength:"64" desc:"留空时沿用原模板版本号"`
	Description string `json:"description,omitempty" label:"模板描述" desc:"留空时沿用原模板描述"`
}

// DeployTemplateImportPayload is the template inside an exported file. Its
// number, revision and product origin are ignored: an import is a new template.
type DeployTemplateImportPayload struct {
	Name        string          `json:"name" label:"模板名称" required:"true" minLength:"1"`
	Version     string          `json:"version,omitempty" label:"模板版本号" maxLength:"64" desc:"留空默认 1.0.0"`
	Description string          `json:"description,omitempty" label:"模板描述"`
	Parameters  []TemplateParam `json:"parameters,omitempty" label:"模板参数列表"`
	Steps       []TemplateStep  `json:"steps" label:"部署步骤列表" required:"true"`
}

// DeployTemplateImportRequest is the request payload for POST /environments/{environment}/deploy/templates/import (G01).
type DeployTemplateImportRequest struct {
	FormatVersion int                         `json:"formatVersion" label:"导出格式版本" required:"true" minimum:"1"`
	Template      DeployTemplateImportPayload `json:"template" label:"部署模板内容" required:"true"`
}

// DeployRunGroupCreateRequest is the request payload for POST /environments/{environment}/deploy/run-groups (G01).
type DeployRunGroupCreateRequest struct {
	Name        string           `json:"name" label:"运行组名称" required:"true" minLength:"1"`
	Description string           `json:"description,omitempty" label:"运行组描述"`
	Members     []RunGroupMember `json:"members" label:"模板成员列表" required:"true"`
}

// DeployRunGroupExecuteRequest is the optional request payload for POST /environments/{environment}/deploy/run-groups/{id}/execute (G01).
type DeployRunGroupExecuteRequest struct {
	Version            string                     `json:"version,omitempty" label:"运行组版本" maxLength:"64" desc:"省略时启动当前版本"`
	Name               string                     `json:"name,omitempty" label:"堆栈名称" desc:"留空时自动按运行组名称与时间生成"`
	ServiceName        string                     `json:"serviceName,omitempty" label:"服务名称"`
	Parameters         map[string]json.RawMessage `json:"parameters,omitempty" label:"部署参数值" desc:"按成员模板声明的参数键提供字符串、布尔或主机列表值"`
	ConfirmEnvironment string                     `json:"confirmEnvironment,omitempty" label:"生产环境确认名称" desc:"生产环境执行含主机或接口调用步骤时须填写当前环境名称"`
}

// DeployStackActionRequest is the optional request payload for POST /environments/{environment}/deploy/stacks/{id}/actions/{action} (G01).
type DeployStackActionRequest struct {
	StepID             string `json:"stepId,omitempty" label:"目标步骤标识" desc:"重试时可选指定单个失败步骤"`
	TargetID           string `json:"targetId,omitempty" label:"目标编号" desc:"核对、确认成功、确认失败时可选指定单个待核对目标"`
	Rationale          string `json:"rationale,omitempty" label:"操作原因"`
	ConfirmEnvironment string `json:"confirmEnvironment,omitempty" label:"生产环境确认名称" desc:"生产环境重试时须填写当前环境名称"`
}

// TemplateRecord is one version of a deployment template.
type TemplateRecord struct {
	ID              string          `json:"id"`
	Revision        string          `json:"revision"`
	Name            string          `json:"name"`
	Version         string          `json:"version"`
	Description     string          `json:"description,omitempty"`
	ReadOnly        bool            `json:"readOnly"`
	SourceVersionID string          `json:"sourceVersionId,omitempty"`
	Parameters      []TemplateParam `json:"parameters" required:"true"`
	Steps           []TemplateStep  `json:"steps" required:"true"`
	CreatedBy       string          `json:"createdBy,omitempty"`
	UpdatedAt       string          `json:"updatedAt"`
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

// StackRecord is a deployment stack. Its status is the one of its run.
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
	RunGroupName     string            `json:"runGroupName,omitempty"`
	ServiceName      string            `json:"serviceName,omitempty"`
	ExecutionRunID   string            `json:"executionRunId"`
	Status           string            `json:"status"`
	Parameters       map[string]string `json:"parameters,omitempty"`
	CreatedBy        string            `json:"createdBy,omitempty"`
	CreatedAt        string            `json:"createdAt"`
	StartedAt        string            `json:"startedAt,omitempty"`
	Run              *execution.Run    `json:"run,omitempty"`
}

// DeployTemplateListItem adds read-only metadata scoped to the list.
// The editable template, version detail and export keep their original wire format.
type DeployTemplateListItem struct {
	TemplateRecord
	DeployCount   int64  `json:"deployCount" label:"当前版本部署次数" minimum:"0" required:"true"`
	UpdatedByName string `json:"updatedByName,omitempty" label:"当前版本最后更新人姓名"`
}

type DeployRunGroupList struct {
	Items []RunGroupRecord `json:"items" label:"运行组" required:"true"`
	listpage.Metadata
}

type DeployTemplateList struct {
	listpage.Metadata
	Items []DeployTemplateListItem `json:"items" label:"当前版本模板" required:"true"`
}

// DeployTemplateUpdateRequest is the request payload for PUT /environments/{environment}/deploy/templates/{id} (G01).
type DeployTemplateUpdateRequest struct {
	Name             string          `json:"name,omitempty" label:"模板名称"`
	Version          string          `json:"version,omitempty" label:"模板版本号" maxLength:"64" desc:"省略时沿用当前版本"`
	BaseVersion      string          `json:"baseVersion,omitempty" label:"基础版本号" maxLength:"64"`
	ExpectedRevision string          `json:"expectedRevision,omitempty" label:"期望当前修订" desc:"用于并发编辑乐观锁校验"`
	BaseRevision     string          `json:"baseRevision,omitempty" label:"基础版本修订"`
	Description      *string         `json:"description,omitempty" label:"模板描述"`
	Steps            []TemplateStep  `json:"steps,omitempty" label:"部署步骤列表"`
	Parameters       []TemplateParam `json:"parameters,omitempty" label:"模板参数列表"`
}

// DeployTemplateVersionCreateRequest is the request payload for POST /environments/{environment}/deploy/templates/{id}/versions (G01).
type DeployTemplateVersionCreateRequest struct {
	Name             string          `json:"name,omitempty" label:"模板名称"`
	Version          string          `json:"version" label:"新模板版本号" required:"true" minLength:"1" maxLength:"64"`
	BaseVersion      string          `json:"baseVersion,omitempty" label:"基础版本号" maxLength:"64"`
	ExpectedRevision string          `json:"expectedRevision,omitempty" label:"期望当前修订" desc:"用于并发编辑乐观锁校验"`
	BaseRevision     string          `json:"baseRevision,omitempty" label:"基础版本修订"`
	Description      *string         `json:"description,omitempty" label:"模板描述"`
	Steps            []TemplateStep  `json:"steps,omitempty" label:"部署步骤列表"`
	Parameters       []TemplateParam `json:"parameters,omitempty" label:"模板参数列表"`
}
