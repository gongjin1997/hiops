package jobsapi

import "hiops/internal/execution"

// CreateOpsAccountRequest is the JSON request body for POST /environments/{project}/ops/accounts (E/G01).
type CreateOpsAccountRequest struct {
	Name        string `json:"name" label:"账号名称" required:"true" minLength:"1"`
	Username    string `json:"username" label:"系统用户名" required:"true" minLength:"1"`
	AuthKind    string `json:"authKind,omitempty" label:"凭据类型" desc:"认证方式，留空默认 os_user" enum:"os_user,password,ssh_key"`
	Secret      string `json:"secret,omitempty" label:"凭据内容" desc:"仅写入不回显，加密存储" writeOnly:"true"`
	Description string `json:"description,omitempty" label:"说明"`
}

// OpsCommandRequest is the ordinary registered-script command. Parameterized
// commands keep their separate schema, admission and execution policy.
type OpsCommandRequest struct {
	Name               string        `json:"name,omitempty" label:"作业名称" desc:"留空按脚本名称生成"`
	Hosts              []string      `json:"hosts" label:"目标主机" required:"true" desc:"至少一个目标，不允许空白主机名"`
	ScriptName         string        `json:"scriptName,omitempty" label:"脚本名称"`
	ScriptDigest       string        `json:"scriptDigest" label:"登记脚本摘要" required:"true" minLength:"1"`
	ScriptType         string        `json:"scriptType,omitempty" label:"脚本语言"`
	ExecuteUser        string        `json:"executeUser,omitempty" label:"执行账号"`
	Timeout            int           `json:"timeout,omitempty" label:"超时秒数" minimum:"0"`
	Policy             OpsStepPolicy `json:"policy,omitempty" label:"执行策略"`
	ConfirmEnvironment string        `json:"confirmEnvironment,omitempty" label:"生产环境确认名称" desc:"生产环境执行时须填写当前环境名称"`
}

// OpsStepPolicy mirrors execution.StepPolicy with G01 Chinese labels and bounds
// for OpenAPI request schema reflection without changing execution semantics.
type OpsStepPolicy struct {
	RetryCount              int    `json:"retryCount,omitempty" label:"失败重试次数" minimum:"0"`
	RetryIntervalSeconds    int    `json:"retryIntervalSeconds,omitempty" label:"重试间隔（秒）" minimum:"0"`
	StartAfterSeconds       int    `json:"startAfterSeconds,omitempty" label:"延迟派发时间（秒）" minimum:"0"`
	OnFailure               string `json:"onFailure,omitempty" label:"失败处理策略" desc:"默认 fail；continue 表示单步失败后继续" enum:"fail,continue"`
	TimeoutSeconds          int    `json:"timeoutSeconds,omitempty" label:"单步超时时间（秒）" minimum:"0"`
	BatchSize               int    `json:"batchSize,omitempty" label:"分批主机数量" minimum:"0"`
	MaxConcurrency          int    `json:"maxConcurrency,omitempty" label:"最大并发主机数" minimum:"0"`
	FailureTolerancePercent int    `json:"failureTolerancePercent,omitempty" label:"失败容忍比例（%）" minimum:"0" maximum:"100"`
	CancelOthersOnFailure   *bool  `json:"cancelOthersOnFailure,omitempty" label:"超容忍后取消其余目标" desc:"留空默认 true"`
}

func (p OpsStepPolicy) toExecutionPolicy() execution.StepPolicy {
	return execution.StepPolicy{
		RetryCount:              p.RetryCount,
		RetryIntervalSeconds:    p.RetryIntervalSeconds,
		StartAfterSeconds:       p.StartAfterSeconds,
		OnFailure:               p.OnFailure,
		TimeoutSeconds:          p.TimeoutSeconds,
		BatchSize:               p.BatchSize,
		MaxConcurrency:          p.MaxConcurrency,
		FailureTolerancePercent: p.FailureTolerancePercent,
		CancelOthersOnFailure:   p.CancelOthersOnFailure,
	}
}

// FileDispatchRequest is the JSON request body for POST /environments/{project}/ops/file-dispatch (E/G01).
type FileDispatchRequest struct {
	Name               string        `json:"name,omitempty" label:"作业名称" desc:"留空时自动按目标路径生成"`
	Hosts              []string      `json:"hosts" label:"目标主机" required:"true"`
	Path               string        `json:"path" label:"目标绝对路径" required:"true" minLength:"1"`
	Content            string        `json:"content,omitempty" label:"文件内容"`
	ExecuteUser        string        `json:"executeUser,omitempty" label:"目标文件属主" desc:"目标文件属主的系统用户名，省略时不指定属主，不切换执行身份"`
	Group              string        `json:"group,omitempty" label:"目标属组"`
	Mode               int           `json:"mode,omitempty" label:"文件权限模式" desc:"UNIX 权限整型值（上限 511，对应八进制 0777；0 或省略沿用 0600）" minimum:"0" maximum:"511"`
	Backup             bool          `json:"backup,omitempty" label:"覆盖前备份原文件" desc:"备份和目标文件在同一目录，文件名加 .backup- 和作业目标编号"`
	Policy             OpsStepPolicy `json:"policy,omitempty" label:"执行策略"`
	ConfirmEnvironment string        `json:"confirmEnvironment,omitempty" label:"生产环境确认名称" desc:"生产环境执行时须填写当前环境名称以完成二次确认"`
}

// FileCollectRequest is the JSON request body for POST /environments/{project}/ops/file-collect (E/G01).
type FileCollectRequest struct {
	DirectoryID        *string  `json:"directoryId,omitempty" label:"授权目录编号"`
	DirectoryRevision  *int64   `json:"directoryRevision,omitempty" label:"目录修订" minimum:"1"`
	TailBytes          *int64   `json:"tailBytes,omitempty" label:"仅读取末尾字节" minimum:"1" maximum:"1073741824"`
	Name               string   `json:"name,omitempty" label:"作业名称"`
	Hosts              []string `json:"hosts" label:"当前环境受管节点" required:"true"`
	Path               string   `json:"path" label:"待收集的单个文件" required:"true" minLength:"1" desc:"默认使用 /opt/hiops/files/ 内路径，选目录后传目录内的相对路径"`
	ExecuteUser        string   `json:"executeUser,omitempty" label:"执行账号（已停用）" desc:"不再使用，传了也忽略：每台节点用节点程序自己的运行账号读文件，root 也可以"`
	ConfirmEnvironment string   `json:"confirmEnvironment,omitempty" label:"生产环境确认名称"`
}
