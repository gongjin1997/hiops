package contract

import (
	"net/http"

	"hiops/internal/observe"
)

type IACScriptRejection string

func (e IACScriptRejection) Error() string { return string(e) }

type StackOpsCommand struct {
	ID              string            `json:"id" label:"命令编号"`
	TemplateID      string            `json:"templateId" label:"模板编号"`
	TemplateVersion string            `json:"templateVersion" label:"模板版本"`
	CommandName     string            `json:"commandName" label:"运维命令名称" required:"true" minLength:"1" maxLength:"64"`
	ScriptID        string            `json:"scriptId" label:"绑定脚本编号" required:"true" minLength:"1" maxLength:"128"`
	ScriptName      string            `json:"scriptName" label:"绑定脚本名称"`
	ScriptStatus    string            `json:"scriptStatus,omitempty" label:"脚本登记状态"`
	ParamMappings   map[string]string `json:"paramMappings" label:"参数映射"`
	TimeoutSeconds  int               `json:"timeoutSeconds" label:"超时时间（秒）" minimum:"0" maximum:"86400" desc:"0 或省略默认 300 秒"`
	ExecUser        string            `json:"execUser,omitempty" label:"执行账号" maxLength:"32"`
	UpdatedAt       string            `json:"updatedAt,omitempty" label:"更新时间"`
}

type StackOpsCheck struct {
	ID              string              `json:"id" label:"检查编号"`
	TemplateID      string              `json:"templateId" label:"模板编号"`
	TemplateVersion string              `json:"templateVersion" label:"模板版本"`
	Name            string              `json:"name" label:"状态检查名称" required:"true" minLength:"1" maxLength:"64"`
	CheckType       string              `json:"checkType" label:"检查类型" required:"true" enum:"http,tcp,process,script"`
	Config          observe.CheckConfig `json:"config" label:"检查配置"`
	TimeoutSeconds  int                 `json:"timeoutSeconds" label:"超时时间（秒）" minimum:"0" maximum:"300" desc:"0 或省略默认 15 秒"`
	UpdatedAt       string              `json:"updatedAt,omitempty" label:"更新时间"`
}

type StackOpsConfig struct {
	TemplateID        string            `json:"templateId"`
	TemplateVersion   string            `json:"templateVersion"`
	Commands          []StackOpsCommand `json:"commands"`
	StatusChecks      []StackOpsCheck   `json:"statusChecks"`
	HasNewerOpsConfig bool              `json:"hasNewerOpsConfig,omitempty"`
}

type StackCommandRequest struct {
	JobID       string
	App         string
	Actor       string
	StackID     string
	CommandName string
	HostName    string
	Address     string
	ExecUser    string
	ScriptID    string
	ScriptType  string
	Script      string
	Digest      string
	Parameters  map[string]string
	TimeoutSec  int
	Request     *http.Request
}
