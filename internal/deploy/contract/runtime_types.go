package contract

import "time"

const (
	ModelUpdateConfigPlugin = "local-model-update-config"
	ModelUpdateConfigPrefix = "model-update-config:"
	ModelFilePlugin         = "local-model-file"
	ModelFilePrefix         = "model-send-file:"
	ModelScriptPlugin       = "local-model-script"
	ModelScriptPrefix       = "model-script:"
	ModelSendAPIPlugin      = "local-model-sendapi"
	ModelSendAPIPrefix      = "model-sendapi:"
	ModelResourcePlugin     = "local-model-resource"
	ModelResourcePrefix     = "model-resource:"
	CatalogStepType         = "createStack"
	CatalogPlugin           = "local-model-catalog"
	CatalogBindingPrefix    = "stack-catalog:"
	ModelInstallPlugin      = "local-model-minion"
	ModelInstallPrefix      = "model-install-v1:"
	ModelInstallJobPrefix   = "model-install-"
	ControlPollDelay        = 3 * time.Second
	OriginalControlTimeout  = 6000
)

// ControlPlugin reports whether a job plugin type participates in local control reconciliation.
// saltstack is the name stored by older templates; those jobs run on hiops-agent too.
func ControlPlugin(plugin string) bool {
	return plugin == "" || plugin == "local" || plugin == "saltstack" || plugin == "local-environment" ||
		plugin == "local-work-v2" || plugin == ModelUpdateConfigPlugin || plugin == ModelFilePlugin ||
		plugin == ModelScriptPlugin || plugin == ModelSendAPIPlugin || plugin == ModelResourcePlugin ||
		plugin == CatalogPlugin || plugin == ModelInstallPlugin
}

func SupportsModelMinion(plugin string) bool {
	return plugin == ModelInstallPlugin
}

func ControlJobOutcome(state string) string {
	if state == "timeout" {
		return "fail"
	}
	return state
}

// ModelUpdateConfigItem mirrors one entry of the deployment template's
// configs list. PID is the parameter ID in the selected environment.
type ModelUpdateConfigItem struct {
	PID   string `json:"pid"`
	Key   string `json:"key"`
	Value string `json:"value"`
	Type  string `json:"type"`
	Name  string `json:"name"`
}

type AdmittedModelUpdateConfig struct {
	ModelID         string
	FunctionFields  []string
	Deadline        time.Time
	Timeout         int
	Items           []ModelUpdateConfigItem
	Disabled        bool
	Result, Message string
}

type ModelFileStep struct {
	ModelID                    string
	Spec                       Document
	Disabled                   bool
	Timeout                    int
	Order                      *ModelFileOrder
	Leases                     map[string]string
	StageAttempt               string
	Signature, Result, Message string
	Observations               map[string]ModelFileObservation
}

type ModelScriptExport struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type ModelScriptStep struct {
	ModelID      string                            `json:"modelId"`
	Disabled     bool                              `json:"disabled,omitempty"`
	Spec         Document                          `json:"spec,omitempty"`
	Exports      []ModelScriptExport               `json:"exports,omitempty"`
	Timeout      int                               `json:"timeout,omitempty"`
	Order        *ModelScriptOrder                 `json:"order,omitempty"`
	Leases       map[string]string                 `json:"leases,omitempty"`
	Observations map[string]ModelScriptObservation `json:"observations,omitempty"`
	Result       string                            `json:"result,omitempty"`
	Message      string                            `json:"message,omitempty"`
}

type SendAPIHeader struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type ModelSendAPIStep struct {
	ModelID             string          `json:"modelId"`
	Disabled            bool            `json:"disabled,omitempty"`
	Method              string          `json:"method,omitempty"`
	URL                 string          `json:"url,omitempty"`
	Headers             []SendAPIHeader `json:"headers,omitempty"`
	Receive             []SendAPIHeader `json:"receive,omitempty"`
	Body                string          `json:"body,omitempty"`
	SuccessCode         string          `json:"successCode,omitempty"`
	SuccessTexts        []string        `json:"successTexts,omitempty"`
	OutParam            string          `json:"outParam,omitempty"`
	AuthMigrationStatus string          `json:"authMigrationStatus,omitempty"`
	Timeout             int             `json:"timeout,omitempty"`
	Result              string          `json:"result,omitempty"`
	Message             string          `json:"message,omitempty"`
}

// PendingModelSendAPI persists ONLY the rule reference and request metadata;
// credentials are never written into pending_request or execution logs.
type PendingModelSendAPI struct {
	Method       string          `json:"method"`
	URL          string          `json:"url"`
	Headers      []SendAPIHeader `json:"headers,omitempty"`
	Body         string          `json:"body,omitempty"`
	SuccessCode  string          `json:"successCode,omitempty"`
	SuccessTexts []string        `json:"successTexts,omitempty"`
	OutParam     string          `json:"outParam,omitempty"`
	RuleID       string          `json:"ruleId,omitempty"`
	AuthType     string          `json:"authType,omitempty"`
	Timeout      int             `json:"timeout,omitempty"`
}

type SQLToolRequest struct {
	ConnectionRef           string `json:"connectionRef,omitempty"`
	ConnectionURL           string `json:"connectionUrl"`
	Username                string `json:"username"`
	Password                string `json:"password"`
	CAFile                  string `json:"caFile,omitempty"`
	SQLFile                 string `json:"sqlFile,omitempty"`
	SQLContent              string `json:"sqlContent,omitempty"`
	SQLVersion              string `json:"sqlVersion,omitempty"`
	ForceExecute            bool   `json:"forceExecute,omitempty"`
	LockTimeoutSeconds      int    `json:"lockTimeoutSeconds,omitempty"`
	StatementTimeoutSeconds int    `json:"statementTimeoutSeconds,omitempty"`
}

type ModelResourceStep struct {
	Kind     string   `json:"kind"`
	ModelID  string   `json:"modelId"`
	Disabled bool     `json:"disabled,omitempty"`
	Spec     Document `json:"spec,omitempty"`
	Timeout  int      `json:"timeout,omitempty"`
	Stage    string   `json:"stage,omitempty"`
	Result   string   `json:"result,omitempty"`
	Message  string   `json:"message,omitempty"`
}

type PendingModelResource struct {
	Kind    string          `json:"kind"`
	Action  string          `json:"action"`
	SQLTool *SQLToolRequest `json:"sqlTool,omitempty"`
}

type CatalogStep struct {
	ModelID  string   `json:"modelId"`
	Spec     Document `json:"spec,omitempty"`
	Disabled bool     `json:"disabled,omitempty"`
	Result   string   `json:"result,omitempty"`
	GroupID  string   `json:"groupId,omitempty"`
}

type ModelInstallSpec struct {
	Address, Name, Output string
	Timeout               int
}

type AdmittedInstallStep struct {
	Disabled bool `json:"disabled,omitempty"`
	Spec     ModelInstallSpec
	Result   string `json:"result,omitempty"`
}

type VerifiedInstallHost struct {
	Name, Address string
}

func (host VerifiedInstallHost) Value() []any {
	return []any{map[string]any{"hostName": host.Name, "ip": host.Address, "desc": "true"}}
}

type DeploymentJob struct {
	UpdatesConfig             bool
	UpdateConfigBinding       string
	SendsFiles                bool
	FileBinding, FileApproval string
	FileRules                 map[string]string
	RunsScripts               bool
	ScriptBinding             string
	ScriptApproval            string
	SendsAPIs                 bool
	APIBinding                string
	RunsResources             bool
	ResourceBinding           string
	Job                       Document
	Model                     Document
	Steps                     []DeploymentStep
	Inputs                    map[string]Document
	Mapped                    map[string]bool
	Recovery                  bool
	InstallsMinion            bool
	MinionBinding             string
	RecordsStacks             bool
	CatalogBinding            string
	ProtectedDefaults         bool
}

type DeploymentStep struct {
	Point   Document
	Child   *DeploymentJob
	Skip    bool
	Task    Document
	Message string
}

type DeploymentStepCall struct {
	ModelFile                *ModelFileOrder
	ModelSendAPI             *PendingModelSendAPI
	ModelResource            *PendingModelResource
	App, Job, Actor, Binding string
	Task, Attempt            string
	Item                     int
}

func (call DeploymentStepCall) OwnerArgs() []any {
	return []any{call.Job, call.App, call.Actor, call.Binding, call.Task, call.Item, call.Attempt}
}
