// Package workflow implements Track-2 backend-authoritative delivery workflows,
// deterministic scenario planning, execution kernel orchestration, service check
// verification, immutable acceptance reports, delivery ledgers, and cross-site
// delivery return packages (方案 6.14 / P5-03 / P5-18).
package workflow

import (
	"encoding/json"
	"time"
)

const (
	ScenarioDeploy      = "deploy"
	ScenarioUpgrade     = "upgrade"
	ScenarioScaleOut    = "scaleOut"
	ScenarioDialingTest = "dialingTest"
	ScenarioRollback    = "rollback"
)

const (
	StatusDraft             = "draft"
	StatusPlanned           = "planned"
	StatusRunning           = "running"
	StatusStopped           = "stopped"
	StatusVerifying         = "verifying"
	StatusVerifyFailed      = "verify_failed"
	StatusPendingAcceptance = "pending_acceptance"
	StatusAccepted          = "accepted"
	StatusFailed            = "failed"
	StatusAbandoned         = "abandoned"
)

const (
	ActionInstall  = "install"
	ActionUpgrade  = "upgrade"
	ActionSkip     = "skip"
	ActionScaleOut = "scale_out"
	ActionCheck    = "check"
	ActionRollback = "rollback"
	ActionRemove   = "remove"

	ExecStatusPendingManualConfirm = "pending_manual_confirm"
)

const (
	StepStatusPending = "pending"
	StepStatusActive  = "active"
	StepStatusDone    = "done"
	StepStatusBlocked = "blocked"
	StepStatusSkipped = "skipped"
	StepStatusFailed  = "failed"
)

// ValidScenario reports whether code is one of the 5 registered Track-2 scenarios.
func ValidScenario(code string) bool {
	_, ok := scenarioRegistryMap[code]
	return ok
}

// ScenarioDefinition describes one delivery scenario and its backend-owned step tree.
type ScenarioDefinition struct {
	Code            string         `json:"code" enum:"deploy,upgrade,scaleOut,dialingTest,rollback"`
	RequiresVersion bool           `json:"requiresVersion" label:"须选择目标产品版本"`
	Label           string         `json:"label"`
	Description     string         `json:"description"`
	StageCount      int            `json:"stageCount"`
	Steps           []StepTemplate `json:"steps" required:"true"`
}

// StepTemplate declares one step node in a scenario's step tree.
type StepTemplate struct {
	Key         string         `json:"key"`
	Label       string         `json:"label"`
	Stage       string         `json:"stage"`
	Description string         `json:"description"`
	DataSource  string         `json:"dataSource"`
	ActionHint  string         `json:"actionHint"`
	Children    []StepTemplate `json:"children,omitempty"`
}

// StepNode is one backend-evaluated node in a delivery project's live step tree.
type StepNode struct {
	Key           string     `json:"key"`
	Label         string     `json:"label"`
	Stage         string     `json:"stage"`
	Description   string     `json:"description"`
	DataSource    string     `json:"dataSource"`
	ActionHint    string     `json:"actionHint"`
	Status        string     `json:"status"`
	GateSatisfied bool       `json:"gateSatisfied"`
	GateReason    string     `json:"gateReason,omitempty"`
	Children      []StepNode `json:"children,omitempty"`
}

// Project represents one Track-2 delivery workflow project.
type Project struct {
	hasUnsettledRun            bool
	ID                         string                  `json:"id"`
	EnvID                      string                  `json:"envId"`
	Name                       string                  `json:"name"`
	Product                    string                  `json:"product"`
	Scenario                   string                  `json:"scenario"`
	ScenarioLabel              string                  `json:"scenarioLabel"`
	StageCount                 int                     `json:"stageCount"`
	TargetVersionID            string                  `json:"targetVersionId"`
	TargetVersion              string                  `json:"targetVersion"`
	Status                     string                  `json:"status"`
	CurrentStep                string                  `json:"currentStep"`
	SelectedServices           []string                `json:"selectedServices"`
	ForceReinstall             []string                `json:"forceReinstallServices"`
	PlanDigest                 string                  `json:"planDigest,omitempty"`
	ExecutionRevision          string                  `json:"executionRevision,omitempty" label:"执行范围版本" desc:"开始或重试时原样传回，以核对操作者看到的计划和执行结果"`
	PlanFrozen                 bool                    `json:"planFrozen"`
	PrecheckRunID              string                  `json:"precheckRunId,omitempty"`
	ExecutionRunID             string                  `json:"executionRunId,omitempty"`
	VerifyRunID                string                  `json:"verifyRunId,omitempty"`
	ParamSnapshotID            string                  `json:"paramSnapshotId,omitempty"`
	Description                string                  `json:"description,omitempty"`
	ReadOnly                   bool                    `json:"readOnly"`
	CreatedBy                  string                  `json:"createdBy"`
	CreatedAt                  time.Time               `json:"createdAt"`
	UpdatedAt                  time.Time               `json:"updatedAt"`
	FinishedAt                 *time.Time              `json:"finishedAt,omitempty"`
	StepTree                   []StepNode              `json:"stepTree,omitempty"`
	PlanItems                  []PlanItem              `json:"planItems,omitempty"`
	Waivers                    []StepWaiver            `json:"waivers,omitempty"`
	AllowedActions             []string                `json:"allowedActions,omitempty"`
	AcceptanceReportID         string                  `json:"acceptanceReportId,omitempty"`
	SuggestedTimeoutSeconds    int                     `json:"suggestedTimeoutSeconds,omitempty"`
	RolloutPolicies            []ServiceRolloutSummary `json:"rolloutPolicies,omitempty"`
	SkippedRollbackDatabases   []string                `json:"skippedRollbackDatabases,omitempty"`
	ReinstallItems             []string                `json:"reinstallItems,omitempty"`
	AffectedDownstreamServices []string                `json:"affectedDownstreamServices,omitempty"`
	Warnings                   []string                `json:"warnings,omitempty"`
	Summary                    *ProjectSummary         `json:"summary,omitempty"`
}

// ServiceRolloutSummary describes one kernel step in the plan preview (B11).
type ServiceRolloutSummary struct {
	ToVersionID             string `json:"toVersionId"`
	Action                  string `json:"action"`
	ServiceName             string `json:"serviceName"`
	Tier                    string `json:"tier"`
	InstanceCount           int    `json:"instanceCount"`
	BatchSize               int    `json:"batchSize"`
	MaxConcurrency          int    `json:"maxConcurrency"`
	FailureTolerancePercent int    `json:"failureTolerancePercent"`
	Summary                 string `json:"summary"`
}

// ProjectSummary summarizes plan execution & check progress derived purely from evidence.
type ProjectSummary struct {
	TotalItems       int    `json:"totalItems"`
	ExecutableItems  int    `json:"executableItems"`
	SkippedItems     int    `json:"skippedItems"`
	SucceededItems   int    `json:"succeededItems"`
	FailedItems      int    `json:"failedItems"`
	CancelledItems   int    `json:"cancelledItems"`
	RunningItems     int    `json:"runningItems"`
	UnconfirmedItems int    `json:"unconfirmedItems"`
	WaivedItems      int    `json:"waivedItems"`
	ChecksPassed     int    `json:"checksPassed"`
	ChecksFailed     int    `json:"checksFailed"`
	ChecksPending    int    `json:"checksPending"`
	ChecksUnconfig   int    `json:"checksUnconfigured"`
	ChecksSkipped    int    `json:"checksSkipped"`
	ChecksWaived     int    `json:"checksWaived"`
	CanAccept        bool   `json:"canAccept"`
	AcceptBlocker    string `json:"acceptBlocker,omitempty"`
}

// The database uses separate columns. A separator inside a name or target
// must never make two instances share an inventory record.
type instanceKey struct{ service, target string }
type planVersionRef struct{ id, label string }

// PlanItem describes one planned service-instance action derived from scenario x version x inventory x site plan.
type PlanItem struct {
	ID                 string            `json:"id" label:"计划项编号"`
	ProjectID          string            `json:"projectId" label:"工程编号"`
	EnvID              string            `json:"envId" label:"环境编号"`
	Seq                int               `json:"seq" label:"执行序号"`
	ServiceName        string            `json:"serviceName" label:"服务名称"`
	TargetKey          string            `json:"targetKey" label:"目标标识"`
	TargetKind         string            `json:"targetKind" label:"目标类型"`
	Action             string            `json:"action" label:"计划动作"`
	Reinstall          bool              `json:"reinstall,omitempty" label:"是否重装已有实例"`
	DiffCategories     []string          `json:"diffCategories,omitempty" label:"版本差异类别"`
	FromVersion        string            `json:"fromVersion,omitempty" label:"当前版本"`
	ToVersion          string            `json:"toVersion,omitempty" label:"目标版本"`
	ToVersionID        string            `json:"toVersionId,omitempty" label:"目标版本编号"`
	Tier               string            `json:"tier" label:"部署层级"`
	DependsOn          []string          `json:"dependsOn,omitempty" label:"依赖服务"`
	DeployMode         string            `json:"deployMode" label:"部署方式"`
	TemplateRef        string            `json:"templateRef,omitempty" label:"模板引用"`
	TemplateVersion    string            `json:"templateVersion,omitempty" label:"计划生成时的模板版本"`
	ScriptName         string            `json:"scriptName,omitempty" label:"执行脚本"`
	ManifestRevisionID string            `json:"manifestRevisionId,omitempty" label:"容器清单修订编号"`
	RenderDigest       string            `json:"renderDigest,omitempty" label:"容器渲染摘要"`
	ArtifactRef        string            `json:"artifactRef,omitempty" label:"制品引用"`
	ArtifactDigest     string            `json:"artifactDigest,omitempty" label:"制品摘要"`
	Replicas           int               `json:"replicas" label:"期望副本数"`
	Spec               map[string]string `json:"spec,omitempty" label:"资源规格"`
	ExecutionStatus    string            `json:"executionStatus" label:"执行状态"`
	CheckStatus        string            `json:"checkStatus" label:"检查状态"`
	// The rollback chain digest already covers all hop timeouts.
	rollbackTimeoutSeconds int
	PlanIssue              string            `json:"planIssue,omitempty" label:"计划问题" desc:"这一行不能执行的原因；修好后重新规划或跳过这一行才能启动"`
	CheckDetails           json.RawMessage   `json:"checkDetails,omitempty" label:"检查明细"`
	ExecutionID            string            `json:"executionId,omitempty" label:"内核执行编号"`
	ExecutionStepID        string            `json:"executionStepId,omitempty" label:"内核步骤编号"`
	AttemptCount           int               `json:"attemptCount" label:"尝试次数"`
	PendingTransfer        *PendingTransfer  `json:"pendingTransfer,omitempty" label:"当前待核对的制品分发"`
	Waived                 bool              `json:"waived" label:"是否豁免"`
	WaiveReason            string            `json:"waiveReason,omitempty" label:"豁免理由"`
	WaivedBy               string            `json:"waivedBy,omitempty" label:"豁免人"`
	WaivedAt               *time.Time        `json:"waivedAt,omitempty" label:"豁免时间"`
	LastError              string            `json:"lastError,omitempty" label:"最近错误"`
	DurationMS             int64             `json:"durationMs" label:"耗时毫秒"`
	StartedAt              *time.Time        `json:"startedAt,omitempty" label:"开始时间"`
	FinishedAt             *time.Time        `json:"finishedAt,omitempty" label:"结束时间"`
	Reason                 string            `json:"reason,omitempty" label:"说明"`
	Attempts               []PlanItemAttempt `json:"attempts,omitempty" label:"尝试历史"`
}

// PlanItemAttempt summarizes one historical kernel execution attempt for a plan item (B19).
type PlanItemAttempt struct {
	AttemptNo   int        `json:"attemptNo" label:"尝试次序"`
	Status      string     `json:"status" label:"结果状态"`
	ExternalRef string     `json:"externalRef,omitempty" label:"外部作业引用"`
	Message     string     `json:"message,omitempty" label:"输出摘要"`
	StartedAt   time.Time  `json:"startedAt" label:"开始时间"`
	FinishedAt  *time.Time `json:"finishedAt,omitempty" label:"结束时间"`
}

// DeliveryPlan is the previewable & freezable plan for a Track-2 project.
type DeliveryPlan struct {
	ProjectID                string                  `json:"projectId"`
	EnvID                    string                  `json:"envId"`
	Product                  string                  `json:"product"`
	Scenario                 string                  `json:"scenario"`
	TargetVersionID          string                  `json:"targetVersionId"`
	TargetVersion            string                  `json:"targetVersion"`
	PlanDigest               string                  `json:"planDigest"`
	Frozen                   bool                    `json:"frozen"`
	ExecutableCount          int                     `json:"executableCount"`
	SkippedCount             int                     `json:"skippedCount"`
	SuggestedTimeoutSeconds  int                     `json:"suggestedTimeoutSeconds,omitempty"`
	RolloutPolicies          []ServiceRolloutSummary `json:"rolloutPolicies,omitempty"`
	SkippedRollbackDatabases []string                `json:"skippedRollbackDatabases,omitempty"`
	ReinstallItems           []string                `json:"reinstallItems,omitempty"`
	Warnings                 []string                `json:"warnings,omitempty"`
	Items                    []PlanItem              `json:"items"`
}

// StepWaiver records an audited waiver or skip rationale.
type StepWaiver struct {
	ID         string    `json:"id" label:"豁免记录编号"`
	ProjectID  string    `json:"projectId" label:"工程编号"`
	EnvID      string    `json:"envId" label:"环境编号"`
	StepKey    string    `json:"stepKey" label:"步骤键"`
	PlanItemID string    `json:"planItemId,omitempty" label:"计划项编号"`
	Reason     string    `json:"reason" label:"理由"`
	ActorID    string    `json:"actorId" label:"操作人编号"`
	ActorName  string    `json:"actorName,omitempty" label:"操作人姓名"`
	CreatedAt  time.Time `json:"createdAt" label:"创建时间"`
}

// ProjectEvent is one append-only SSE event for a Track-2 project.
type ProjectEvent struct {
	Seq       int64           `json:"seq"`
	ProjectID string          `json:"projectId"`
	EnvID     string          `json:"envId"`
	EventType string          `json:"eventType"`
	StepKey   string          `json:"stepKey,omitempty"`
	Status    string          `json:"status,omitempty"`
	Message   string          `json:"message"`
	Payload   json.RawMessage `json:"payload,omitempty"`
	ActorID   string          `json:"actorId,omitempty"`
	CreatedAt time.Time       `json:"createdAt"`
}

// AcceptanceSnapshot is the immutable JSON content sealed inside delivery_acceptance_reports.
type AcceptanceSnapshot struct {
	ProjectID        string               `json:"projectId" label:"工程编号"`
	ProjectName      string               `json:"projectName" label:"工程名称"`
	EnvID            string               `json:"envId" label:"环境编号"`
	Product          string               `json:"product" label:"产品名称"`
	Scenario         string               `json:"scenario" label:"交付场景"`
	ScenarioLabel    string               `json:"scenarioLabel" label:"场景名称"`
	VersionID        string               `json:"versionId" label:"版本编号"`
	Version          string               `json:"version" label:"版本号"`
	ManifestDigest   string               `json:"manifestDigest" label:"清单摘要"`
	PlanDigest       string               `json:"planDigest" label:"计划摘要"`
	Items            []PlanItem           `json:"items" label:"计划项列表"`
	Waivers          []StepWaiver         `json:"waivers" label:"豁免记录"`
	RedactedParams   []RedactedParamEntry `json:"redactedParams" label:"脱敏参数列表"`
	Artifacts        []ReportArtifact     `json:"artifacts" label:"制品摘要列表"`
	RollbackVersions []RollbackVersion    `json:"rollbackVersions,omitempty" label:"实际回滚版本"`
	Executor         string               `json:"executor" label:"执行人"`
	AcceptedBy       string               `json:"acceptedBy" label:"验收人"`
	AcceptedAt       time.Time            `json:"acceptedAt" label:"验收时间"`
}

// RollbackVersion links a delivered version to successful instances in snapshot.items.
type RollbackVersion struct {
	VersionID      string             `json:"versionId"`
	Version        string             `json:"version"`
	ManifestDigest string             `json:"manifestDigest"`
	PlanItemIDs    []string           `json:"planItemIds"`
	Artifacts      []RollbackArtifact `json:"artifacts"`
}

type RollbackArtifact struct {
	ArtifactID string `json:"artifactId"`
	ReportArtifact
}

// RedactedParamEntry captures a parameter snapshot entry with secrets redacted as "已设置".
type RedactedParamEntry struct {
	VersionID   string `json:"versionId,omitempty" label:"仅该版本生效的默认值所属版本编号"`
	Scope       string `json:"scope" label:"作用域"`
	ServiceName string `json:"serviceName,omitempty" label:"服务名称"`
	Key         string `json:"key" label:"参数名"`
	Value       string `json:"value" label:"参数值"`
	Sensitive   bool   `json:"sensitive" label:"是否敏感"`
}

// ReportArtifact records one delivered artifact digest in the immutable acceptance report.
type ReportArtifact struct {
	ServiceName string `json:"serviceName" label:"服务名称"`
	Name        string `json:"name" label:"制品名称"`
	Version     string `json:"version" label:"制品版本"`
	SHA256      string `json:"sha256" label:"文件摘要"`
	Size        int64  `json:"size" label:"文件大小"`
}

// AcceptanceReport wraps the immutable snapshot together with optional customer sign-off metadata.
type AcceptanceReport struct {
	ID             string             `json:"id" label:"报告编号"`
	ProjectID      string             `json:"projectId" label:"工程编号"`
	EnvID          string             `json:"envId" label:"环境编号"`
	Product        string             `json:"product" label:"产品名称"`
	Scenario       string             `json:"scenario" label:"交付场景"`
	VersionID      string             `json:"versionId" label:"版本编号"`
	Version        string             `json:"version" label:"版本号"`
	ManifestDigest string             `json:"manifestDigest" label:"清单摘要"`
	PlanDigest     string             `json:"planDigest" label:"计划摘要"`
	ReportDigest   string             `json:"reportDigest" label:"报告摘要"`
	Snapshot       AcceptanceSnapshot `json:"snapshot" label:"验收快照"`
	Executor       string             `json:"executor" label:"执行人"`
	AcceptedBy     string             `json:"acceptedBy" label:"验收人"`
	AcceptedAt     time.Time          `json:"acceptedAt" label:"验收时间"`
	SignedBy       string             `json:"signedBy,omitempty" label:"签收人"`
	SignedAt       *time.Time         `json:"signedAt,omitempty" label:"签收时间"`
	SignoffNote    string             `json:"signoffNote,omitempty" label:"签收备注"`
}

// LedgerEntry is one row in the environment or platform delivery history ledger (P5-18 / D2).
type LedgerEntry struct {
	ID           string     `json:"id"`
	EnvID        string     `json:"envId"`
	ProjectID    string     `json:"projectId"`
	ProjectName  string     `json:"projectName"`
	Product      string     `json:"product"`
	Version      string     `json:"version"`
	Scenario     string     `json:"scenario"`
	Status       string     `json:"status"`
	PlanDigest   string     `json:"planDigest,omitempty"`
	ReportDigest string     `json:"reportDigest,omitempty"`
	AcceptedBy   string     `json:"acceptedBy,omitempty"`
	AcceptedAt   *time.Time `json:"acceptedAt,omitempty"`
	SignedBy     string     `json:"signedBy,omitempty"`
	SignedAt     *time.Time `json:"signedAt,omitempty"`
}

// CreateProjectRequest creates a Track-2 delivery workflow project.
type CreateProjectRequest struct {
	Name                   string   `json:"name" label:"工程名称" required:"true" minLength:"1" maxLength:"256"`
	Product                string   `json:"product" label:"产品名称" maxLength:"128"`
	Scenario               string   `json:"scenario" label:"交付场景" required:"true" enum:"deploy,upgrade,scaleOut,dialingTest,rollback"`
	TargetVersionID        string   `json:"targetVersionId" label:"目标产品版本"`
	Description            string   `json:"description,omitempty" label:"说明" maxLength:"500"`
	SelectedServices       []string `json:"selectedServices,omitempty" label:"选择的服务"`
	ForceReinstallServices []string `json:"forceReinstallServices,omitempty" label:"强制重装服务"`
}

// UpdateProjectConfigRequest edits an unfrozen proposal before execution.
type UpdateProjectConfigRequest struct {
	ExpectedProjectUpdatedAt *time.Time `json:"expectedProjectUpdatedAt,omitempty" label:"已核对的工程更新时间"`
	Description              *string    `json:"description,omitempty" label:"说明" maxLength:"500"`
	SelectedServices         []string   `json:"selectedServices,omitempty" label:"选择的服务"`
	ForceReinstallServices   []string   `json:"forceReinstallServices,omitempty" label:"强制重装服务"`
}

// ActionRequest carries optional parameters for imperative project commands.
type ActionRequest struct {
	ExpectedProjectUpdatedAt     *time.Time `json:"expectedProjectUpdatedAt,omitempty" label:"已核对的工程更新时间"`
	ExpectedTransferTargetID     string     `json:"expectedTransferTargetId,omitempty" label:"已核对的制品分发目标编号"`
	ExpectedTransferAttemptCount *int       `json:"expectedTransferAttemptCount,omitempty" label:"已核对的制品分发尝试次数"`
	ExpectedExecutionRevision    string     `json:"expectedExecutionRevision,omitempty" label:"已确认的执行范围版本"`
	ExpectedAttemptCount         *int       `json:"expectedAttemptCount,omitempty" label:"当前计划项尝试次数"`
	ExpectedExecutionRunID       *string    `json:"expectedExecutionRunId,omitempty" label:"当前执行编号"`
	ExpectedVerifyRunID          *string    `json:"expectedVerifyRunId,omitempty" label:"当前调测编号"`
	PlanItemID                   string     `json:"planItemId,omitempty" label:"计划项编号"`
	StepKey                      string     `json:"stepKey,omitempty" label:"步骤键"`
	Reason                       string     `json:"reason,omitempty" label:"操作理由" maxLength:"500"`
	ConfirmEnvironment           string     `json:"confirmEnvironment,omitempty" label:"生产环境名称确认"`
	UseLatestParams              bool       `json:"useLatestParams,omitempty" label:"使用最新现场参数"`
	ForceReinstall               []string   `json:"forceReinstallServices,omitempty" label:"强制重装服务"`
	OverallTimeoutSeconds        int        `json:"overallTimeoutSeconds,omitempty" label:"整体超时秒数"`
	BatchSize                    *int       `json:"batchSize,omitempty" label:"每批主机数"`
	MaxConcurrency               *int       `json:"maxConcurrency,omitempty" label:"最大并发数"`
	FailureTolerancePercent      *int       `json:"failureTolerancePercent,omitempty" label:"失败容错百分比"`
}

// ExecutionOverrides holds optional operator overrides passed at execution start/retry (B10/B11).
type ExecutionOverrides struct {
	ExpectedExecutionRevision string
	OverallTimeoutSeconds     int
	BatchSize                 *int
	MaxConcurrency            *int
	FailureTolerancePercent   *int
}

// SignoffRequest records customer sign-off on an immutable acceptance report.
type SignoffRequest struct {
	SignedBy    string `json:"signedBy" label:"签收人" required:"true" minLength:"1" maxLength:"128"`
	SignoffNote string `json:"signoffNote,omitempty" label:"签收备注" maxLength:"500"`
}
