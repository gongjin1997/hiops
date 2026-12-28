package contract

import (
	"hiops/internal/observe"
)

type IACScriptRejection string

func (e IACScriptRejection) Error() string { return string(e) }

type StackOpsCommand struct {
	ID              string            `json:"id" label:"命令编号"`
	TemplateID      string            `json:"-"`
	TemplateVersion string            `json:"-"`
	CommandName     string            `json:"commandName" label:"运维命令名称" required:"true" minLength:"1" maxLength:"64"`
	ScriptID        string            `json:"scriptId" label:"绑定脚本编号" required:"true" minLength:"1" maxLength:"128"`
	ScriptName      string            `json:"scriptName" label:"绑定脚本名称"`
	ScriptStatus    string            `json:"scriptStatus" label:"脚本登记状态"`
	ParamMappings   map[string]string `json:"paramMappings" label:"参数映射" desc:"脚本登记的每个参数都要给值，值里可用 ${stackId} 和 ${模板参数}"`
	TimeoutSeconds  int               `json:"timeoutSeconds" label:"超时时间（秒）" minimum:"0" maximum:"86400" desc:"0 或省略默认 300 秒"`
	ExecUser        string            `json:"execUser" label:"执行账号" desc:"由脚本登记的账号决定，提交的值不采用"`
	UpdatedAt       string            `json:"updatedAt,omitempty" label:"更新时间"`
}

type StackOpsCheck struct {
	ID              string              `json:"id" label:"检查编号"`
	TemplateID      string              `json:"-"`
	TemplateVersion string              `json:"-"`
	Name            string              `json:"name" label:"状态检查名称" required:"true" minLength:"1" maxLength:"64"`
	CheckType       string              `json:"checkType" label:"检查类型" required:"true" enum:"http,tcp,process,script"`
	Config          observe.CheckConfig `json:"config" label:"检查配置"`
	TimeoutSeconds  int                 `json:"timeoutSeconds" label:"超时时间（秒）" minimum:"0" maximum:"120" desc:"0 或省略默认 15 秒"`
	UpdatedAt       string              `json:"updatedAt,omitempty" label:"更新时间"`
}

type StackOpsConfig struct {
	TemplateID        string            `json:"templateId" label:"模板编号" required:"true"`
	TemplateVersion   string            `json:"templateVersion" label:"模板版本" required:"true"`
	Commands          []StackOpsCommand `json:"commands" label:"运维命令列表" required:"true"`
	StatusChecks      []StackOpsCheck   `json:"statusChecks" label:"状态检查列表" required:"true"`
	HasNewerOpsConfig bool              `json:"hasNewerOpsConfig,omitempty" label:"模板其他版本有运维配置"`
}
