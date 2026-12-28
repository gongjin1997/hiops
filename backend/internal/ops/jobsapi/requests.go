package jobsapi

import "hiops/internal/execution"

// CreateOpsAccountRequest is the JSON request body for POST /environments/{environment}/ops/accounts (E/G01).
type CreateOpsAccountRequest struct {
	Name        string `json:"name" label:"账号名称" required:"true" minLength:"1"`
	Username    string `json:"username" label:"系统用户名" required:"true" minLength:"1"`
	Description string `json:"description,omitempty" label:"说明"`
}

// FileDispatchRequest is the JSON request body for POST /environments/{environment}/ops/file-dispatch (E/G01).
type FileDispatchRequest struct {
	Name               string               `json:"name,omitempty" label:"作业名称" desc:"留空时自动按目标路径生成"`
	Hosts              []string             `json:"hosts" label:"目标主机" required:"true"`
	Path               string               `json:"path" label:"目标绝对路径" required:"true" minLength:"1"`
	Content            string               `json:"content,omitempty" label:"文件内容"`
	ExecuteUser        string               `json:"executeUser,omitempty" label:"目标文件属主" desc:"目标文件属主的系统用户名，省略时不指定属主，不切换执行身份"`
	Group              string               `json:"group,omitempty" label:"目标属组"`
	Mode               int                  `json:"mode,omitempty" label:"文件权限模式" desc:"UNIX 权限整型值（上限 511，对应八进制 0777；0 或省略沿用 0600）" minimum:"0" maximum:"511"`
	Backup             bool                 `json:"backup,omitempty" label:"覆盖前备份原文件" desc:"备份和目标文件在同一目录，文件名加 .backup- 和作业目标编号"`
	Policy             execution.StepPolicy `json:"policy,omitempty" label:"执行策略"`
	ConfirmEnvironment string               `json:"confirmEnvironment,omitempty" label:"生产环境确认名称" desc:"生产环境执行时须填写当前环境名称以完成二次确认"`
}

// FileCollectRequest is the JSON request body for POST /environments/{environment}/ops/file-collect (E/G01).
type FileCollectRequest struct {
	DirectoryID        *string  `json:"directoryId,omitempty" label:"授权目录编号"`
	DirectoryRevision  *int64   `json:"directoryRevision,omitempty" label:"目录修订" minimum:"1"`
	TailBytes          *int64   `json:"tailBytes,omitempty" label:"仅读取末尾字节" minimum:"1" maximum:"1073741824"`
	Name               string   `json:"name,omitempty" label:"作业名称"`
	Hosts              []string `json:"hosts" label:"当前环境受管节点" required:"true"`
	Path               string   `json:"path" label:"待收集的单个文件" required:"true" minLength:"1" desc:"默认使用 /opt/hiops/files/ 内路径，选目录后传目录内的相对路径"`
	ConfirmEnvironment string   `json:"confirmEnvironment,omitempty" label:"生产环境确认名称"`
}
