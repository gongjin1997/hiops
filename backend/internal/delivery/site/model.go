// Package site implements environment-scoped Deployment Planning, Prechecks,
// and the Live Inventory Ledger (方案 6.14, P5-17).
package site

import (
	"encoding/json"
	"strings"
	"time"

	"hiops/internal/delivery/version"
)

const (
	PrecheckPassed  = "passed"
	PrecheckWarning = "warning"
	PrecheckFailed  = "failed"
	PrecheckWaived  = "waived"
)

// ServiceBinding maps one service in an environment to hosts (or a dynamic CMDB group),
// replica count and resource specs.
type ServiceBinding struct {
	CreateOnly     bool              `json:"createOnly,omitempty" label:"仅新增未设置的服务" desc:"保存时核对该服务尚无部署绑定"`
	TargetKind     string            `json:"targetKind,omitempty" enum:"host,container" label:"部署目标类型"`
	ID             string            `json:"id" label:"绑定编号"`
	EnvID          string            `json:"envId" label:"环境编号"`
	Product        string            `json:"product" label:"产品名称"`
	ServiceName    string            `json:"serviceName" label:"服务名称" required:"true"`
	Hosts          []string          `json:"hosts" label:"目标主机"`
	DynamicGroupID string            `json:"dynamicGroupId,omitempty" label:"动态分组"`
	GroupHosts     []string          `json:"groupHosts,omitempty" label:"分组主机" desc:"动态分组现在匹配到的主机名，读取时算出来，保存时忽略"`
	GroupMissing   bool              `json:"groupMissing,omitempty" label:"分组不存在" desc:"选的动态分组已经被删除"`
	Replicas       int               `json:"replicas" label:"期望副本数"`
	Spec           map[string]string `json:"spec,omitempty" label:"资源规格"`
	Port           int               `json:"port,omitempty" label:"服务端口"`
	UpdatedBy      string            `json:"updatedBy,omitempty" label:"更新人"`
	UpdatedAt      time.Time         `json:"updatedAt" label:"更新时间"`
}

// TargetHosts 是服务实际要装到的主机：直接选的，加上动态分组现在匹配到的。
func (b ServiceBinding) TargetHosts() []string {
	hosts := make([]string, 0, len(b.Hosts)+len(b.GroupHosts))
	seen := make(map[string]bool, cap(hosts))
	for _, group := range [][]string{b.Hosts, b.GroupHosts} {
		for _, host := range group {
			if host = strings.TrimSpace(host); host != "" && !seen[host] {
				seen[host] = true
				hosts = append(hosts, host)
			}
		}
	}
	return hosts
}

// ConfigSource 标识用户在确认时看到的配置，不包含参数值。
type ConfigSource struct {
	ID       string `json:"id" label:"配置项编号" required:"true"`
	Revision int    `json:"revision" label:"配置项修订号" required:"true" minimum:"1"`
	Service  string `json:"service,omitempty" label:"配置所属服务"`
}

// ParamValueInput is submitted when saving environment or service parameter values.
type ParamValueInput struct {
	Key          string        `json:"key" label:"参数名" required:"true"`
	Scope        string        `json:"scope" label:"作用域" enum:"environment,service"` // "environment" or "service"
	Service      string        `json:"service,omitempty" label:"服务名称"`
	Value        string        `json:"value,omitempty" label:"手填参数值"`
	ConfigSource *ConfigSource `json:"configSource,omitempty" label:"采用的配置来源"`
	Sensitive    bool          `json:"sensitive,omitempty" label:"是否敏感"`
}

// ParamValueView is returned in API responses; sensitive values are writeOnly (redacted!).
type ParamValueView struct {
	foundationNodeChanged bool
	FoundationStackID     string    `json:"foundationStackId,omitempty" label:"采用基础软件时的检查记录"`
	FoundationHost        string    `json:"foundationHost,omitempty" label:"仅限同机使用的节点"`
	FoundationName        string    `json:"foundationName,omitempty" label:"参数来自的实例"`
	Key                   string    `json:"key"`
	Scope                 string    `json:"scope" enum:"environment,service"`
	Service               string    `json:"service,omitempty"`
	Value                 string    `json:"value,omitempty"` // omitted when Sensitive=true
	Sensitive             bool      `json:"sensitive"`
	HasValue              bool      `json:"hasValue"`
	UpdatedAt             time.Time `json:"updatedAt,omitempty"`
}

// ParameterSnapshotView 以最近一次快照标识工程，明细按实际下发的快照区分。敏感值不解密。
type ParameterSnapshotView struct {
	ID      string               `json:"id" label:"参数快照编号"`
	Entries []RedactedParamEntry `json:"entries" label:"脱敏参数"`
}

// SitePlanView 返回可编辑的现场规划，或只读的工程参数快照。
type SitePlanView struct {
	Databases        []DatabasePlan            `json:"databases,omitempty" label:"本次需要的数据库连接"`
	Snapshot         *ParameterSnapshotView    `json:"snapshot,omitempty" label:"已冻结的工程参数"`
	ProjectID        string                    `json:"projectId,omitempty" label:"限定服务范围的工程"`
	Services         []version.PlanningService `json:"services,omitempty" label:"部署规划服务"`
	Definitions      []version.ParamDefinition `json:"definitions,omitempty" label:"生效的参数定义"`
	EnvID            string                    `json:"envId"`
	Product          string                    `json:"product"`
	VersionID        string                    `json:"versionId,omitempty"`
	Bindings         []ServiceBinding          `json:"bindings"`
	Parameters       []ParamValueView          `json:"parameters"`
	ValidationErrors []string                  `json:"validationErrors,omitempty"`
	// 配置中心只为未绑定的参数提供预填建议。
	Suggestions []ParamSuggestion      `json:"suggestions,omitempty"`
	Foundations []FoundationSuggestion `json:"foundations,omitempty" label:"可按实例整体采用的连接参数"`
	// 参数或规格改过、还没重新部署的服务，只有查询时返回。
	Outdated []OutdatedService `json:"outdated,omitempty"`
}

// ParamSuggestion is a prefill value for an unsaved, non-sensitive parameter.
type ParamSuggestion struct {
	ConfigSource ConfigSource `json:"configSource" label:"配置来源"`
	Key          string       `json:"key"`
	Scope        string       `json:"scope" enum:"environment,service"`
	Service      string       `json:"service,omitempty"`
	Value        string       `json:"value"`
}

// SavePlanRequest updates service bindings and/or parameter values against a ProductVersion.
type SavePlanRequest struct {
	Foundation *FoundationChoice `json:"foundation,omitempty" label:"采用已核对实例，不能和其他修改同时提交"`
	Databases  []DatabaseChoice  `json:"databases,omitempty" label:"为产品选择现场数据库"`
	ProjectID  string            `json:"projectId,omitempty" label:"限定服务范围的工程" maxLength:"128"`
	Product    string            `json:"product" label:"产品名称" maxLength:"128"`
	VersionID  string            `json:"versionId,omitempty" label:"产品版本编号"`
	Bindings   []ServiceBinding  `json:"bindings,omitempty" label:"服务部署绑定"`
	Parameters []ParamValueInput `json:"parameters,omitempty" label:"参数取值列表"`
}

// RunPrecheckRequest initiates a pre-deployment site precheck against a product version.
type RunPrecheckRequest struct {
	VersionID string `json:"versionId" label:"目标产品版本" required:"true"`
	ProjectID string `json:"projectId,omitempty" label:"交付工程" desc:"选填；填写时只检查该工程从此版本部署的服务" maxLength:"128"`
}

// WaivePrecheckRequest records a rationale for waiving a single failed precheck item.
type WaivePrecheckRequest struct {
	Reason string `json:"reason,omitempty" label:"豁免理由" desc:"选填，不填记为“操作员豁免”" maxLength:"500"`
}

type AcknowledgeExternalEventsRequest struct {
	ServiceName string   `json:"serviceName" label:"服务名称" required:"true"`
	TargetKey   string   `json:"targetKey" label:"主机或工作负载" required:"true"`
	EventIDs    []string `json:"eventIds" label:"本次已核对的变更编号" required:"true"`
}

type InventoryExternalEvent struct {
	ID             string     `json:"id" label:"变更编号"`
	SourceKind     string     `json:"sourceKind" label:"变更来源" enum:"release,deploy_stack,ops_job,stack_ops,delivery_remove,k8s_drift"`
	ServiceName    string     `json:"serviceName,omitempty" label:"关联服务，空表示主机级操作"`
	RunID          string     `json:"runId,omitempty" label:"来源记录编号"`
	StackID        string     `json:"stackId,omitempty" label:"堆栈编号"`
	Summary        string     `json:"summary,omitempty" label:"变更说明"`
	Actor          string     `json:"actor,omitempty" label:"操作人"`
	At             time.Time  `json:"at" label:"变更时间"`
	AcknowledgedBy string     `json:"acknowledgedBy,omitempty" label:"核对人"`
	AcknowledgedAt *time.Time `json:"acknowledgedAt,omitempty" label:"核对时间"`
}

type InventoryEventPage struct {
	Items    []InventoryExternalEvent `json:"items" label:"变更记录" required:"true"`
	Total    int                      `json:"total" label:"记录数" required:"true"`
	Page     int                      `json:"page" label:"页码"`
	PageSize int                      `json:"pageSize" label:"每页条数"`
}

// 只有该实例最后一次实际执行所属的工程可以说明这次交付是否已验收。
type InventoryProject struct {
	ID         string     `json:"id" label:"工程编号"`
	Name       string     `json:"name" label:"工程名称"`
	Status     string     `json:"status" label:"工程状态"`
	AcceptedAt *time.Time `json:"acceptedAt,omitempty" label:"报告验收时间"`
	SignedAt   *time.Time `json:"signedAt,omitempty" label:"客户签收时间"`
}

// 节点最后确认的独立安装，不能充当交付工程的验收依据。
type InventoryInstallation struct {
	ReleaseID       string    `json:"releaseId" label:"发布编号"`
	Application     string    `json:"application" label:"应用标识"`
	ArtifactName    string    `json:"artifactName" label:"制品名称"`
	ArtifactVersion string    `json:"artifactVersion" label:"制品版本"`
	ArtifactSHA256  string    `json:"artifactSha256" label:"制品摘要"`
	ConfigVersionID string    `json:"configVersionId" label:"配置修订编号"`
	ConfigSHA256    string    `json:"configSha256" label:"配置摘要"`
	InstalledAt     time.Time `json:"installedAt" label:"节点安装回执时间"`
}

// PrecheckItem represents one host-level or environment-level precheck result.
type PrecheckItem struct {
	ID          string          `json:"id"`
	RunID       string          `json:"runId"`
	Category    string          `json:"category"`
	TargetHost  string          `json:"targetHost,omitempty"`
	ServiceName string          `json:"serviceName,omitempty"`
	CheckName   string          `json:"checkName"`
	Status      string          `json:"status"` // passed, warning, failed, waived
	Waivable    bool            `json:"waivable" label:"允许豁免" desc:"当前检查失败且属于可豁免的类别"`
	Message     string          `json:"message"`
	Details     json.RawMessage `json:"details,omitempty"`
	WaivedBy    string          `json:"waivedBy,omitempty"`
	WaiveReason string          `json:"waiveReason,omitempty"`
	WaivedAt    *time.Time      `json:"waivedAt,omitempty"`
	CheckedAt   time.Time       `json:"checkedAt"`
}

// PrecheckRun summarizes a complete pre-deployment precheck execution.
type PrecheckRun struct {
	ID            string         `json:"id"`
	EnvID         string         `json:"envId"`
	Product       string         `json:"product"`
	VersionID     string         `json:"versionId"`
	InputDigest   string         `json:"inputDigest,omitempty"`
	ProjectID     string         `json:"projectId,omitempty"`
	Services      []string       `json:"services,omitempty"` // checked services; empty means the whole version
	Status        string         `json:"status"`             // passed, failed, waived
	GateSatisfied bool           `json:"gateSatisfied"`
	PassedCount   int            `json:"passedCount"`
	WarningCount  int            `json:"warningCount"`
	FailedCount   int            `json:"failedCount"`
	WaivedCount   int            `json:"waivedCount"`
	Actor         string         `json:"actor"`
	CreatedAt     time.Time      `json:"createdAt"`
	Items         []PrecheckItem `json:"items,omitempty"`
}

// LiveInventoryEntry represents one live service instance in delivery_live_inventory.
type LiveInventoryEntry struct {
	EnvID               string                 `json:"envId"`
	ServiceName         string                 `json:"serviceName"`
	TargetKey           string                 `json:"targetKey"`
	TargetKind          string                 `json:"targetKind"` // host / database / container
	Product             string                 `json:"product"`
	Version             string                 `json:"version"`
	VersionID           string                 `json:"versionId,omitempty"`
	PreviousVersion     string                 `json:"previousVersion,omitempty"`
	PreviousVersionID   string                 `json:"previousVersionId,omitempty"`
	TemplateRef         string                 `json:"templateRef,omitempty"`
	TemplateVersion     string                 `json:"templateVersion,omitempty"`
	ArtifactDigest      string                 `json:"artifactDigest,omitempty"`
	ParamSnapshotDigest string                 `json:"paramSnapshotDigest,omitempty"`
	Port                int                    `json:"port,omitempty" label:"实例端口"`
	RunningReplicas     int                    `json:"runningReplicas"`
	RunningSpec         map[string]string      `json:"runningSpec,omitempty"`
	LastExecutionID     string                 `json:"lastExecutionId,omitempty"`
	LastCheckStatus     string                 `json:"lastCheckStatus,omitempty"`
	LastCheckAt         *time.Time             `json:"lastCheckAt,omitempty"`
	UpdatedAt           time.Time              `json:"updatedAt"`
	ExternalChanges     int                    `json:"externalChanges"`
	Project             *InventoryProject      `json:"project,omitempty" label:"交付工程与验收"`
	Installation        *InventoryInstallation `json:"installation,omitempty" label:"节点安装回执"`
}
