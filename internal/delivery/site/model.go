// Package site implements environment-scoped Deployment Planning, Prechecks,
// and the Live Inventory Ledger with drift detection (方案 6.14, P5-17).
package site

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
)

const (
	PrecheckPassed  = "passed"
	PrecheckWarning = "warning"
	PrecheckFailed  = "failed"
	PrecheckWaived  = "waived"

	LedgerSourceVerified   = "verified"
	LedgerSourceInferred   = "inferred"
	LedgerSourceReconciled = "reconciled"
)

// ServiceBinding maps one service in an environment to hosts (or a dynamic CMDB group),
// replica count, resource specs, and deployment target.
type ServiceBinding struct {
	ID                string            `json:"id" label:"绑定编号"`
	EnvID             string            `json:"envId" label:"环境编号"`
	Product           string            `json:"product" label:"产品名称"`
	ServiceName       string            `json:"serviceName" label:"服务名称" required:"true"`
	TargetEnvironment string            `json:"targetEnvironment" label:"部署目标"` // staging / production
	Hosts             []string          `json:"hosts" label:"目标主机"`
	DynamicGroupID    string            `json:"dynamicGroupId,omitempty" label:"动态分组"`
	GroupHosts        []string          `json:"groupHosts,omitempty" label:"分组主机" desc:"动态分组现在匹配到的主机名，读取时算出来，保存时忽略"`
	GroupMissing      bool              `json:"groupMissing,omitempty" label:"分组不存在" desc:"选的动态分组已经被删除"`
	Replicas          int               `json:"replicas" label:"期望副本数"`
	Spec              map[string]string `json:"spec,omitempty" label:"资源规格"`
	Port              int               `json:"port,omitempty" label:"服务端口"`
	WorkPath          string            `json:"workPath,omitempty" label:"工作目录"`
	UpdatedBy         string            `json:"updatedBy,omitempty" label:"更新人"`
	UpdatedAt         time.Time         `json:"updatedAt" label:"更新时间"`
}

// TargetHosts 是服务实际要装到的主机：直接选的，加上动态分组现在匹配到的。
func (b ServiceBinding) TargetHosts() []string {
	hosts := []string{}
	for _, host := range slices.Concat(b.Hosts, b.GroupHosts) {
		if host = strings.TrimSpace(host); host != "" && !slices.Contains(hosts, host) {
			hosts = append(hosts, host)
		}
	}
	return hosts
}

// ParamValueInput is submitted when saving environment or service parameter values.
type ParamValueInput struct {
	Key       string `json:"key" label:"参数名" required:"true"`
	Scope     string `json:"scope" label:"作用域" enum:"environment,service"` // "environment" or "service"
	Service   string `json:"service,omitempty" label:"服务名称"`
	Value     string `json:"value" label:"参数值"`
	Sensitive bool   `json:"sensitive,omitempty" label:"是否敏感"`
}

// ParamValueView is returned in API responses; sensitive values are writeOnly (redacted!).
type ParamValueView struct {
	Key       string    `json:"key"`
	Scope     string    `json:"scope"`
	Service   string    `json:"service,omitempty"`
	Value     string    `json:"value,omitempty"` // omitted when Sensitive=true
	Sensitive bool      `json:"sensitive"`
	HasValue  bool      `json:"hasValue"`
	Generated bool      `json:"generated,omitempty"` // true for host params auto-generated from planning
	UpdatedAt time.Time `json:"updatedAt,omitempty"`
}

// SiteCertificate tracks TLS/service certificates and expiry alerts in an environment.
type SiteCertificate struct {
	ID            string    `json:"id"`
	EnvID         string    `json:"envId"`
	Name          string    `json:"name"`
	ServiceName   string    `json:"serviceName,omitempty"`
	Subject       string    `json:"subject,omitempty"`
	ExpiresAt     time.Time `json:"expiresAt"`
	DaysRemaining int       `json:"daysRemaining"`
	ExpiryStatus  string    `json:"expiryStatus"` // "ok", "expiring_soon", "expired"
	UpdatedBy     string    `json:"updatedBy,omitempty"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

// SitePlanView aggregates service bindings, validated/generated params, and certificates.
type SitePlanView struct {
	EnvID              string            `json:"envId"`
	Product            string            `json:"product"`
	VersionID          string            `json:"versionId,omitempty"`
	Bindings           []ServiceBinding  `json:"bindings"`
	Parameters         []ParamValueView  `json:"parameters"`
	GeneratedHostParam map[string]any    `json:"generatedHostParams"`
	Certificates       []SiteCertificate `json:"certificates"`
	ValidationErrors   []string          `json:"validationErrors,omitempty"`
	// Suggestions are values from the parameter page's environment and
	// service tabs for planned parameters with no saved value (D-02). They
	// only prefill the form.
	Suggestions []ParamSuggestion `json:"suggestions,omitempty"`
}

// ParamSuggestion is one prefill value for a planned parameter. Source is
// "environment" or "service": the parameter page tab it came from.
type ParamSuggestion struct {
	Key     string `json:"key"`
	Scope   string `json:"scope"`
	Service string `json:"service,omitempty"`
	Value   string `json:"value"`
	Source  string `json:"source"`
}

// SavePlanRequest updates service bindings and/or parameter values against a ProductVersion.
type SavePlanRequest struct {
	Product    string            `json:"product" label:"产品名称" maxLength:"128"`
	VersionID  string            `json:"versionId,omitempty" label:"产品版本编号"`
	Bindings   []ServiceBinding  `json:"bindings,omitempty" label:"服务部署绑定"`
	Parameters []ParamValueInput `json:"parameters,omitempty" label:"参数取值列表"`
}

// UpsertCertificateRequest registers or updates one TLS/service certificate expiration record.
type UpsertCertificateRequest struct {
	ID          string    `json:"id,omitempty" label:"证书编号"`
	Name        string    `json:"name" label:"证书名称" required:"true" minLength:"1" maxLength:"128"`
	ServiceName string    `json:"serviceName,omitempty" label:"关联服务" maxLength:"128"`
	Subject     string    `json:"subject,omitempty" label:"证书主题" maxLength:"256"`
	ExpiresAt   time.Time `json:"expiresAt" label:"过期时间" required:"true"`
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

// BootstrapInferredRequest triggers best-effort live inventory bootstrapping from historical runs.
type BootstrapInferredRequest struct {
	Product string `json:"product,omitempty" label:"产品名称" maxLength:"128"`
}

// ConfirmInferredRequest confirms an inferred live inventory entry as verified.
type ConfirmInferredRequest struct {
	ServiceName string `json:"serviceName" label:"服务名称" required:"true"`
	TargetKey   string `json:"targetKey" label:"目标标识" required:"true"`
}

// DriftCheckRequest requests a drift check scoped to an optional product name.
type DriftCheckRequest struct {
	Product string `json:"product,omitempty" label:"产品名称" maxLength:"128"`
}

// AcknowledgeExternalEventsRequest marks all unacknowledged external change events on a tracked host as reviewed (B09).
type AcknowledgeExternalEventsRequest struct {
	TargetKey string `json:"targetKey" label:"目标主机" required:"true"`
}

// InventoryExternalEvent records one out-of-band change (release, deploy_stack, ops_job, stack_ops)
// executed against a host tracked in delivery_live_inventory (B09).
type InventoryExternalEvent struct {
	ID             string     `json:"id"`
	EnvID          string     `json:"envId"`
	TargetKey      string     `json:"targetKey"`
	SourceKind     string     `json:"sourceKind"` // release, deploy_stack, ops_job, stack_ops
	RunID          string     `json:"runId,omitempty"`
	Summary        string     `json:"summary,omitempty"`
	Actor          string     `json:"actor,omitempty"`
	At             time.Time  `json:"at"`
	AcknowledgedBy string     `json:"acknowledgedBy,omitempty"`
	AcknowledgedAt *time.Time `json:"acknowledgedAt,omitempty"`
}

// PrecheckItem represents one host-level or environment-level precheck result.
type PrecheckItem struct {
	ID          string          `json:"id"`
	RunID       string          `json:"runId"`
	Category    string          `json:"category"` // node_online, port_check, connectivity_db, connectivity_store, deploy_mode, params_valid, k8s_cluster, planning_hosts, certificate_expiry
	TargetHost  string          `json:"targetHost,omitempty"`
	ServiceName string          `json:"serviceName,omitempty"`
	CheckName   string          `json:"checkName"`
	Status      string          `json:"status"` // passed, warning, failed, waived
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
	EnvID                string                   `json:"envId"`
	ServiceName          string                   `json:"serviceName"`
	TargetKey            string                   `json:"targetKey"`
	TargetKind           string                   `json:"targetKind"` // host or container
	Product              string                   `json:"product"`
	Version              string                   `json:"version"`
	VersionID            string                   `json:"versionId,omitempty"`
	PreviousVersion      string                   `json:"previousVersion,omitempty"`
	PreviousVersionID    string                   `json:"previousVersionId,omitempty"`
	TemplateRef          string                   `json:"templateRef,omitempty"`
	TemplateVersion      string                   `json:"templateVersion,omitempty"`
	ArtifactDigest       string                   `json:"artifactDigest,omitempty"`
	ParamSnapshotDigest  string                   `json:"paramSnapshotDigest,omitempty"`
	RunningReplicas      int                      `json:"runningReplicas"`
	RunningSpec          map[string]string        `json:"runningSpec,omitempty"`
	ManagedFiles         map[string]string        `json:"managedFiles,omitempty"` // path -> expected sha256
	ExpectedProcess      string                   `json:"expectedProcess,omitempty"`
	LastExecutionID      string                   `json:"lastExecutionId,omitempty"`
	LastCheckStatus      string                   `json:"lastCheckStatus,omitempty"`
	LastCheckAt          *time.Time               `json:"lastCheckAt,omitempty"`
	SourceStatus         string                   `json:"sourceStatus"` // verified, inferred, reconciled
	ConfirmedBy          string                   `json:"confirmedBy,omitempty"`
	ConfirmedAt          *time.Time               `json:"confirmedAt,omitempty"`
	UpdatedAt            time.Time                `json:"updatedAt"`
	ExternalChanges      int                      `json:"externalChanges"`
	RecentExternalEvents []InventoryExternalEvent `json:"recentExternalEvents,omitempty"`
}

// DriftFinding reports one detected discrepancy between a node's actual files/processes and the ledger.
type DriftFinding struct {
	ServiceName    string `json:"serviceName"`
	TargetKey      string `json:"targetKey"`
	Kind           string `json:"kind"` // file_modified, file_missing, process_missing
	PathOrProcess  string `json:"pathOrProcess"`
	ExpectedDigest string `json:"expectedDigest,omitempty"`
	ActualDigest   string `json:"actualDigest,omitempty"`
	Message        string `json:"message"`
}

// DriftCheckReport summarizes drift check results across an environment's live ledger.
type DriftCheckReport struct {
	EnvID        string         `json:"envId"`
	CheckedCount int            `json:"checkedCount"`
	DriftedCount int            `json:"driftedCount"`
	Drifted      bool           `json:"drifted"`
	Findings     []DriftFinding `json:"findings"`
	CheckedAt    time.Time      `json:"checkedAt"`
}
