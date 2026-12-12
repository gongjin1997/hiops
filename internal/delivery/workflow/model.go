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
	StatusApproved          = "approved"
	StatusRunning           = "running"
	StatusPaused            = "paused"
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
	Code        string         `json:"code"`
	Label       string         `json:"label"`
	Description string         `json:"description"`
	StageCount  int            `json:"stageCount"`
	Steps       []StepTemplate `json:"steps"`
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
	ID                 string          `json:"id"`
	EnvID              string          `json:"envId"`
	Name               string          `json:"name"`
	Product            string          `json:"product"`
	Scenario           string          `json:"scenario"`
	ScenarioLabel      string          `json:"scenarioLabel"`
	StageCount         int             `json:"stageCount"`
	TargetVersionID    string          `json:"targetVersionId"`
	TargetVersion      string          `json:"targetVersion"`
	Status             string          `json:"status"`
	CurrentStep        string          `json:"currentStep"`
	SelectedServices   []string        `json:"selectedServices"`
	ForceReinstall     []string        `json:"forceReinstallServices"`
	PauseAfterServices []string        `json:"pauseAfterServices"`
	PlanDigest         string          `json:"planDigest,omitempty"`
	PlanFrozen         bool            `json:"planFrozen"`
	ApprovedChangeID   string          `json:"approvedChangeId,omitempty"`
	ApprovedBy         string          `json:"approvedBy,omitempty"`
	ApprovedAt         *time.Time      `json:"approvedAt,omitempty"`
	PrecheckRunID      string          `json:"precheckRunId,omitempty"`
	ExecutionRunID     string          `json:"executionRunId,omitempty"`
	ParamSnapshotID    string          `json:"paramSnapshotId,omitempty"`
	Description        string          `json:"description,omitempty"`
	ReadOnly           bool            `json:"readOnly"`
	CreatedBy          string          `json:"createdBy"`
	CreatedAt          time.Time       `json:"createdAt"`
	UpdatedAt          time.Time       `json:"updatedAt"`
	FinishedAt         *time.Time      `json:"finishedAt,omitempty"`
	StepTree           []StepNode      `json:"stepTree,omitempty"`
	PlanItems          []PlanItem      `json:"planItems,omitempty"`
	Waivers            []StepWaiver    `json:"waivers,omitempty"`
	AllowedActions     []string        `json:"allowedActions,omitempty"`
	AcceptanceReportID string          `json:"acceptanceReportId,omitempty"`
	Summary            *ProjectSummary `json:"summary,omitempty"`
}

// ProjectSummary summarizes plan execution & check progress derived purely from evidence.
type ProjectSummary struct {
	TotalItems       int    `json:"totalItems"`
	ExecutableItems  int    `json:"executableItems"`
	SkippedItems     int    `json:"skippedItems"`
	SucceededItems   int    `json:"succeededItems"`
	FailedItems      int    `json:"failedItems"`
	RunningItems     int    `json:"runningItems"`
	UnconfirmedItems int    `json:"unconfirmedItems"`
	WaivedItems      int    `json:"waivedItems"`
	ChecksPassed     int    `json:"checksPassed"`
	ChecksFailed     int    `json:"checksFailed"`
	ChecksPending    int    `json:"checksPending"`
	ChecksUnconfig   int    `json:"checksUnconfigured"`
	CanAccept        bool   `json:"canAccept"`
	AcceptBlocker    string `json:"acceptBlocker,omitempty"`
}

// PlanItem describes one planned service-instance action derived from scenario x version x inventory x site plan.
type PlanItem struct {
	ID              string            `json:"id"`
	ProjectID       string            `json:"projectId"`
	EnvID           string            `json:"envId"`
	Seq             int               `json:"seq"`
	ServiceName     string            `json:"serviceName"`
	TargetKey       string            `json:"targetKey"`
	TargetKind      string            `json:"targetKind"`
	Action          string            `json:"action"`
	FromVersion     string            `json:"fromVersion,omitempty"`
	ToVersion       string            `json:"toVersion,omitempty"`
	ToVersionID     string            `json:"toVersionId,omitempty"`
	Tier            string            `json:"tier"`
	DependsOn       []string          `json:"dependsOn,omitempty"`
	DeployMode      string            `json:"deployMode"`
	TemplateRef     string            `json:"templateRef,omitempty"`
	ArtifactRef     string            `json:"artifactRef,omitempty"`
	ArtifactDigest  string            `json:"artifactDigest,omitempty"`
	Replicas        int               `json:"replicas"`
	Spec            map[string]string `json:"spec,omitempty"`
	ExecutionStatus string            `json:"executionStatus"`
	CheckStatus     string            `json:"checkStatus"`
	CheckDetails    json.RawMessage   `json:"checkDetails,omitempty"`
	ExecutionID     string            `json:"executionId,omitempty"`
	ExecutionStepID string            `json:"executionStepId,omitempty"`
	AttemptCount    int               `json:"attemptCount"`
	Waived          bool              `json:"waived"`
	WaiveReason     string            `json:"waiveReason,omitempty"`
	WaivedBy        string            `json:"waivedBy,omitempty"`
	WaivedAt        *time.Time        `json:"waivedAt,omitempty"`
	LastError       string            `json:"lastError,omitempty"`
	DurationMS      int64             `json:"durationMs"`
	StartedAt       *time.Time        `json:"startedAt,omitempty"`
	FinishedAt      *time.Time        `json:"finishedAt,omitempty"`
	Reason          string            `json:"reason,omitempty"`
}

// DeliveryPlan is the previewable & freezable plan for a Track-2 project.
type DeliveryPlan struct {
	ProjectID       string     `json:"projectId"`
	EnvID           string     `json:"envId"`
	Product         string     `json:"product"`
	Scenario        string     `json:"scenario"`
	TargetVersionID string     `json:"targetVersionId"`
	TargetVersion   string     `json:"targetVersion"`
	PlanDigest      string     `json:"planDigest"`
	Frozen          bool       `json:"frozen"`
	ExecutableCount int        `json:"executableCount"`
	SkippedCount    int        `json:"skippedCount"`
	Items           []PlanItem `json:"items"`
}

// StepWaiver records an audited waiver or skip rationale.
type StepWaiver struct {
	ID         string    `json:"id"`
	ProjectID  string    `json:"projectId"`
	EnvID      string    `json:"envId"`
	StepKey    string    `json:"stepKey"`
	PlanItemID string    `json:"planItemId,omitempty"`
	Reason     string    `json:"reason"`
	ActorID    string    `json:"actorId"`
	ActorName  string    `json:"actorName,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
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
	ProjectID      string               `json:"projectId"`
	ProjectName    string               `json:"projectName"`
	EnvID          string               `json:"envId"`
	Product        string               `json:"product"`
	Scenario       string               `json:"scenario"`
	ScenarioLabel  string               `json:"scenarioLabel"`
	VersionID      string               `json:"versionId"`
	Version        string               `json:"version"`
	ManifestDigest string               `json:"manifestDigest"`
	PlanDigest     string               `json:"planDigest"`
	Items          []PlanItem           `json:"items"`
	Waivers        []StepWaiver         `json:"waivers"`
	RedactedParams []RedactedParamEntry `json:"redactedParams"`
	Artifacts      []ReportArtifact     `json:"artifacts"`
	Executor       string               `json:"executor"`
	Approver       string               `json:"approver,omitempty"`
	ApprovedChange string               `json:"approvedChangeId,omitempty"`
	AcceptedBy     string               `json:"acceptedBy"`
	AcceptedAt     time.Time            `json:"acceptedAt"`
}

// RedactedParamEntry captures a parameter snapshot entry with secrets redacted as "已设置".
type RedactedParamEntry struct {
	Scope       string `json:"scope"`
	ServiceName string `json:"serviceName,omitempty"`
	Key         string `json:"key"`
	Value       string `json:"value"`
	Sensitive   bool   `json:"sensitive"`
}

// ReportArtifact records one delivered artifact digest in the immutable acceptance report.
type ReportArtifact struct {
	ServiceName string `json:"serviceName"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	SHA256      string `json:"sha256"`
	Size        int64  `json:"size"`
}

// AcceptanceReport wraps the immutable snapshot together with optional customer sign-off metadata.
type AcceptanceReport struct {
	ID             string             `json:"id"`
	ProjectID      string             `json:"projectId"`
	EnvID          string             `json:"envId"`
	Product        string             `json:"product"`
	Scenario       string             `json:"scenario"`
	VersionID      string             `json:"versionId"`
	Version        string             `json:"version"`
	ManifestDigest string             `json:"manifestDigest"`
	PlanDigest     string             `json:"planDigest"`
	ReportDigest   string             `json:"reportDigest"`
	Snapshot       AcceptanceSnapshot `json:"snapshot"`
	Executor       string             `json:"executor"`
	Approver       string             `json:"approver,omitempty"`
	AcceptedBy     string             `json:"acceptedBy"`
	AcceptedAt     time.Time          `json:"acceptedAt"`
	SignedBy       string             `json:"signedBy,omitempty"`
	SignedAt       *time.Time         `json:"signedAt,omitempty"`
	SignoffNote    string             `json:"signoffNote,omitempty"`
}

// LedgerEntry is one row in the environment or platform delivery history ledger (P5-18).
type LedgerEntry struct {
	ID                 string     `json:"id"`
	SourceSite         string     `json:"sourceSite"`
	EnvID              string     `json:"envId"`
	ProjectID          string     `json:"projectId"`
	ProjectName        string     `json:"projectName"`
	Product            string     `json:"product"`
	Version            string     `json:"version"`
	Scenario           string     `json:"scenario"`
	Status             string     `json:"status"`
	PlanDigest         string     `json:"planDigest,omitempty"`
	ReportDigest       string     `json:"reportDigest,omitempty"`
	AcceptedBy         string     `json:"acceptedBy,omitempty"`
	AcceptedAt         *time.Time `json:"acceptedAt,omitempty"`
	SignedBy           string     `json:"signedBy,omitempty"`
	SignedAt           *time.Time `json:"signedAt,omitempty"`
	ImportedFromReturn bool       `json:"importedFromReturn"`
}

// ReturnPackage is a cross-site Delivery Return Package per Decision D2 (export/import without instance peering).
type ReturnPackage struct {
	FormatVersion int              `json:"formatVersion"`
	PackageID     string           `json:"packageId"`
	SourceSite    string           `json:"sourceSite"`
	ExportedAt    time.Time        `json:"exportedAt"`
	ExportedBy    string           `json:"exportedBy"`
	EnvID         string           `json:"envId"`
	ProjectID     string           `json:"projectId"`
	ProjectName   string           `json:"projectName"`
	Product       string           `json:"product"`
	Version       string           `json:"version"`
	Scenario      string           `json:"scenario"`
	Report        AcceptanceReport `json:"report"`
	PackageDigest string           `json:"packageDigest"`
}

// ReturnPackageRecord is the persisted audit/history record of an exported or imported return package.
type ReturnPackageRecord struct {
	ID            string    `json:"id"`
	SourceSite    string    `json:"sourceSite"`
	EnvID         string    `json:"envId"`
	ProjectID     string    `json:"projectId"`
	Product       string    `json:"product"`
	Version       string    `json:"version"`
	Scenario      string    `json:"scenario"`
	PackageDigest string    `json:"packageDigest"`
	Direction     string    `json:"direction"`
	ActorID       string    `json:"actorId"`
	CreatedAt     time.Time `json:"createdAt"`
}

// CreateProjectRequest creates a Track-2 delivery workflow project.
type CreateProjectRequest struct {
	Name                   string   `json:"name"`
	Product                string   `json:"product"`
	Scenario               string   `json:"scenario"`
	TargetVersionID        string   `json:"targetVersionId"`
	Description            string   `json:"description,omitempty"`
	SelectedServices       []string `json:"selectedServices,omitempty"`
	ForceReinstallServices []string `json:"forceReinstallServices,omitempty"`
	PauseAfterServices     []string `json:"pauseAfterServices,omitempty"`
}

// UpdateProjectConfigRequest updates editable configuration ONLY while draft and unfrozen.
type UpdateProjectConfigRequest struct {
	Description            *string  `json:"description,omitempty"`
	SelectedServices       []string `json:"selectedServices,omitempty"`
	ForceReinstallServices []string `json:"forceReinstallServices,omitempty"`
	PauseAfterServices     []string `json:"pauseAfterServices,omitempty"`
}

// ActionRequest carries optional parameters for imperative project commands.
type ActionRequest struct {
	PlanItemID         string   `json:"planItemId,omitempty"`
	StepKey            string   `json:"stepKey,omitempty"`
	Reason             string   `json:"reason,omitempty"`
	ApprovedChangeID   string   `json:"approvedChangeId,omitempty"`
	ConfirmEnvironment string   `json:"confirmEnvironment,omitempty"`
	ForceStop          bool     `json:"forceStop,omitempty"`
	UseLatestParams    bool     `json:"useLatestParams,omitempty"`
	ForceReinstall     []string `json:"forceReinstallServices,omitempty"`
}

// SignoffRequest records customer sign-off on an immutable acceptance report.
type SignoffRequest struct {
	SignedBy    string `json:"signedBy"`
	SignoffNote string `json:"signoffNote,omitempty"`
}
