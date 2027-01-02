// Package foundation 将基础软件的安装和已有服务的检查绑定到环境模板。
// 执行状态和普通参数始终从被核对的部署堆栈读取。
package foundation

import "hiops/internal/deploy/contract"

const (
	HostParam     = "software.host"
	InstanceParam = "INSTANCE_ID"
	Install       = "install"
	Existing      = "existing"
	Recheck       = "recheck"
)

// FoundationSetup 不接收脚本正文。内置方案按代号选择，自定义只引用本环境已登记的脚本。
type FoundationSetup struct {
	Preset          string   `json:"preset,omitempty" label:"内置软件代号"`
	ExecuteUser     string   `json:"executeUser" label:"脚本执行账号"`
	Name            string   `json:"name,omitempty" label:"自定义软件名称"`
	Version         string   `json:"version,omitempty" label:"自定义版本"`
	Description     string   `json:"description,omitempty" label:"适用条件"`
	InstallScriptID string   `json:"installScriptId,omitempty" label:"安装脚本"`
	InstallRevision int64    `json:"installRevision,omitempty" label:"安装脚本修订"`
	CheckScriptID   string   `json:"checkScriptId,omitempty" label:"就绪检查脚本"`
	CheckRevision   int64    `json:"checkRevision,omitempty" label:"检查脚本修订"`
	Outputs         []string `json:"outputs,omitempty" label:"检查通过后可供产品选用的普通参数"`
	LocalOnly       bool     `json:"localOnly" label:"仅限同一主机"`
}

type FoundationPreset struct {
	RequiredUser string   `json:"requiredUser,omitempty" label:"限定执行账号"`
	Code         string   `json:"code"`
	Name         string   `json:"name"`
	Version      string   `json:"version"`
	Description  string   `json:"description"`
	Outputs      []string `json:"outputs" required:"true"`
	LocalOnly    bool     `json:"localOnly"`
}

type FoundationPlan struct {
	installID, checkID string
	ID                 string                   `json:"id" label:"方案和模板编号"`
	Preset             string                   `json:"preset,omitempty"`
	Name               string                   `json:"name"`
	Version            string                   `json:"version"`
	Description        string                   `json:"description"`
	Outputs            []string                 `json:"outputs" required:"true"`
	LocalOnly          bool                     `json:"localOnly"`
	RequiresMedia      bool                     `json:"requiresMedia" label:"安装需要平台介质"`
	Media              []FoundationMedia        `json:"media,omitempty" label:"可用安装介质"`
	Available          bool                     `json:"available"`
	InstallUser        string                   `json:"installUser"`
	CheckUser          string                   `json:"checkUser"`
	InstallRevision    string                   `json:"installRevision"`
	CheckVersion       string                   `json:"checkVersion"`
	CheckRevision      string                   `json:"checkRevision"`
	InstallInputs      []contract.TemplateParam `json:"installInputs" required:"true"`
	CheckInputs        []contract.TemplateParam `json:"checkInputs" required:"true"`
}

// FoundationUse 只列出当前产品规划中仍保留来源的普通参数。产品运行状态由交付台账说明。
type FoundationUse struct {
	Product string   `json:"product"`
	Service string   `json:"service,omitempty"`
	Keys    []string `json:"keys" required:"true"`
}

type FoundationInstance struct {
	Uses      []FoundationUse   `json:"uses,omitempty" label:"当前采用过本实例参数的产品规划"`
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	PlanID    string            `json:"planId"`
	Software  string            `json:"software"`
	Version   string            `json:"version"`
	Host      string            `json:"host"`
	LocalOnly bool              `json:"localOnly"`
	Source    string            `json:"source" enum:"install,existing" label:"首次登记方式"`
	StackID   string            `json:"stackId" label:"最近一次检查对应的堆栈"`
	Status    string            `json:"status"`
	CheckedAt string            `json:"checkedAt,omitempty" label:"最近一次检查通过时间"`
	Reason    string            `json:"reason,omitempty" label:"暂不可复用的原因"`
	Values    map[string]string `json:"values" required:"true" label:"经检查可采用的普通参数"`
}

type FoundationCatalog struct {
	Presets   []FoundationPreset   `json:"presets" required:"true"`
	Plans     []FoundationPlan     `json:"plans" required:"true"`
	Instances []FoundationInstance `json:"instances" required:"true"`
}

type FoundationStart struct {
	MediaID            string            `json:"mediaId,omitempty" label:"安装前确认的介质编号"`
	PlanID             string            `json:"planId" required:"true" label:"方案编号"`
	Action             string            `json:"action" required:"true" enum:"install,existing,recheck" label:"安装、接入已有或复核"`
	Name               string            `json:"name,omitempty" label:"新实例名称"`
	Host               string            `json:"host,omitempty" label:"执行节点名"`
	Parameters         map[string]string `json:"parameters,omitempty" label:"本次普通参数"`
	PreviousStackID    string            `json:"previousStackId,omitempty" label:"复核时的原堆栈编号"`
	ConfirmEnvironment string            `json:"confirmEnvironment,omitempty" label:"生产环境确认名称"`
}
