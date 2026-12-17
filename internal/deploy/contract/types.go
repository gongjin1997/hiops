package contract

import (
	"context"
	"database/sql"
	"net/http"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/exec"
	"hiops/internal/httpx"
	"hiops/internal/observe"
)

const (
	ServicePrefix              = httpx.LegacyPrefix + "/opsAppDeploy/api"
	Prefix                     = ServicePrefix + "/appModel"
	DeployPrefix               = ServicePrefix + "/deploy"
	GroupPrefix                = ServicePrefix + "/appModelGroup"
	StackPrefix                = ServicePrefix + "/stack"
	StackStatusDeployPath      = StackPrefix + "/deployStack"
	ModelFileTransportPrefix   = "model-file-"
	ModelScriptTransportPrefix = "modelscript-"
	IACInstallMinionExecutor   = "native-install-minion"
	IACInstallMinionIDPrefix   = "iac-minion-"
	ModelInstallIDPrefix       = "model-minion-"
)

type IACNode struct{ Address, Binding string }

type IACAgentBatch struct {
	ID, Environment, App, Actor string
	Timeout                     int
	Hosts                       []string
	Nodes                       map[string]IACNode
}

type IACFileHandoff struct {
	IACAgentBatch
	Target, User, SHA256 string
	Mode                 uint32
}

type IACScriptRejection string

func (e IACScriptRejection) Error() string { return string(e) }

type IACScriptRule struct {
	Environment string   `json:"environment"`
	App         string   `json:"appId"`
	User        string   `json:"execUser"`
	Type        string   `json:"scriptType"`
	Digest      string   `json:"sha256"`
	Outputs     []string `json:"outputs,omitempty"`
}

type StackConfigOrigin struct {
	StackID, LogID, Command, ConfigID, GroupID, Host, Address, WorkPath, RunUser string
	Revision                                                                     int
	Size                                                                         int64
}

type ModelFileOrder struct {
	IACFileHandoff
	StackConfig                                                      *StackConfigOrigin `json:"stackConfig,omitempty"`
	Action, ModelJob, ModelTask, Registration, Binding, RiskApproval string
	Deadline                                                         time.Time
	Dictionary, Global, ProtectedDefaults                            bool
}

type ModelFileReceipt struct {
	SHA256, Target, User, Mode string
	OwnerPrimaryGroup          bool
}

type ModelFileObservation struct {
	State   string
	Receipt *ModelFileReceipt
}

type ModelFileTransport struct {
	Bind    func(context.Context, *sql.Tx, string, string, string, string, []string) (map[string]IACNode, error)
	Queue   func(context.Context, *sql.Tx, ModelFileOrder) (map[string]string, error)
	Observe func(context.Context, *sql.Tx, ModelFileOrder, map[string]string) (map[string]ModelFileObservation, error)
	Cancel  func(context.Context, *sql.Tx, ModelFileOrder) error
	Approve func(*http.Request, *sql.Tx, string, string, string) (string, error)
}

// MatchIACFileReceipt verifies the registered file properties against the node's receipt.
func MatchIACFileReceipt(out agentproto.OperationResult, target, user, digest, mode string) *ModelFileReceipt {
	if !out.Success || !out.OwnerPrimaryGroup || out.SHA256 != digest || out.Message != target ||
		out.FileUser != user || out.FileMode != mode || out.IACScript != nil || out.StackStatus != nil {
		return nil
	}
	return &ModelFileReceipt{SHA256: digest, Target: target, User: user, Mode: mode, OwnerPrimaryGroup: true}
}

type ModelScriptOrder struct {
	IACAgentBatch
	Action            string
	ModelJob          string
	ModelTask         string
	User              string
	ScriptType        string
	Script            string
	Digest            string
	Parameters        map[string]string `json:"parameters,omitempty"`
	Outputs           []string
	RiskApproval      string
	Deadline          time.Time
	Dictionary        bool
	Global            bool
	ProtectedDefaults bool
}

type ModelScriptObservation struct {
	State    string            `json:"state"`
	ExitCode int               `json:"exitCode,omitempty"`
	Message  string            `json:"message,omitempty"`
	Outputs  map[string]string `json:"outputs,omitempty"`
}

type ModelScriptTransport struct {
	Bind    func(context.Context, *sql.Tx, string, string, string, string, []string) (map[string]IACNode, error)
	Approve func(*http.Request, *sql.Tx, string, string, string) (string, error)
	Queue   func(context.Context, *sql.Tx, ModelScriptOrder) (map[string]string, error)
	Observe func(context.Context, *sql.Tx, ModelScriptOrder, map[string]string) (map[string]ModelScriptObservation, error)
	Cancel  func(context.Context, *sql.Tx, ModelScriptOrder) error
}

type IACInstallTarget struct {
	ID, Name, Address, AssetID string
}

type IACInstallOrder struct {
	Project, App, Actor, Agent, MasterIP, MasterBinding string
	Action, ModelJob, ModelTask                         string
	Deadline                                            time.Time
}

type IACInstallBinding struct {
	Master string
	Assets map[string]string
}

type IACInstallMinionBackend struct {
	ExpireModel    func(context.Context, *sql.Tx, IACInstallOrder, IACInstallTarget) error
	AuthorizeModel func(context.Context, *sql.Tx, string, string, string, string) (bool, error)
	AdmitModel     func(context.Context, *sql.Tx, IACInstallOrder, []IACInstallTarget) (IACInstallBinding, error)
	Observe        func(context.Context, *sql.Tx, IACInstallOrder, IACInstallTarget) (string, error)
}

type IACInstallRejection string

func (e IACInstallRejection) Error() string { return string(e) }

type StackStatusRequest struct {
	ID, App, Actor, Stack, Host, Address, Port, Rule string
	PendingID                                        string
}

type StackStatusBackend struct {
	Queue func(context.Context, *sql.Tx, StackStatusRequest) error
	State func(context.Context, *sql.Tx, string, string) (string, error)
}

type StackOpsCommand struct {
	ID              string            `json:"id,omitempty" label:"命令编号"`
	TemplateID      string            `json:"templateId,omitempty" label:"模板编号"`
	TemplateVersion string            `json:"templateVersion,omitempty" label:"模板版本"`
	CommandName     string            `json:"commandName" label:"运维命令名称" required:"true" minLength:"1" maxLength:"64"`
	ScriptID        string            `json:"scriptId" label:"绑定脚本编号" required:"true" minLength:"1" maxLength:"128"`
	ScriptName      string            `json:"scriptName,omitempty" label:"绑定脚本名称"`
	ScriptStatus    string            `json:"scriptStatus,omitempty" label:"脚本登记状态"`
	ParamMappings   map[string]string `json:"paramMappings,omitempty" label:"参数映射"`
	TimeoutSeconds  int               `json:"timeoutSeconds,omitempty" label:"超时时间（秒）" minimum:"0" maximum:"86400" desc:"0 或省略默认 300 秒"`
	ExecUser        string            `json:"execUser,omitempty" label:"执行账号" maxLength:"32"`
	UpdatedAt       string            `json:"updatedAt,omitempty" label:"更新时间"`
}

type StackOpsCheck struct {
	ID              string              `json:"id,omitempty" label:"检查编号"`
	TemplateID      string              `json:"templateId,omitempty" label:"模板编号"`
	TemplateVersion string              `json:"templateVersion,omitempty" label:"模板版本"`
	Name            string              `json:"name" label:"状态检查名称" required:"true" minLength:"1" maxLength:"64"`
	CheckType       string              `json:"checkType" label:"检查类型" required:"true" enum:"http,tcp,process,script"`
	Config          observe.CheckConfig `json:"config" label:"检查配置"`
	TimeoutSeconds  int                 `json:"timeoutSeconds,omitempty" label:"超时时间（秒）" minimum:"0" maximum:"300" desc:"0 或省略默认 15 秒"`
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

type StackCommandStatus struct {
	Status   string
	Channel  exec.Channel
	ExitCode *int
	Message  string
	Outputs  map[string]string
}

type StackCommandBackend struct {
	Queue func(ctx context.Context, tx *sql.Tx, req StackCommandRequest) (exec.Receipt, error)
	State func(ctx context.Context, tx *sql.Tx, jobID, app string) (StackCommandStatus, error)
}

type StackCheckRunner func(ctx context.Context, app, actor, stackID, hostName, address string, checks []StackOpsCheck) ([]observe.CheckResult, string, error)
