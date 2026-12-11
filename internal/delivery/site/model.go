// Package site implements environment-scoped Deployment Planning, Prechecks,
// and the Live Inventory Ledger with drift detection (方案 6.14, P5-17).
package site

import (
	"encoding/json"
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
	ID                string            `json:"id"`
	EnvID             string            `json:"envId"`
	Product           string            `json:"product"`
	ServiceName       string            `json:"serviceName"`
	TargetEnvironment string            `json:"targetEnvironment"` // staging / production
	Hosts             []string          `json:"hosts"`
	DynamicGroupID    string            `json:"dynamicGroupId,omitempty"`
	Replicas          int               `json:"replicas"`
	Spec              map[string]string `json:"spec,omitempty"`
	Port              int               `json:"port,omitempty"`
	WorkPath          string            `json:"workPath,omitempty"`
	UpdatedBy         string            `json:"updatedBy,omitempty"`
	UpdatedAt         time.Time         `json:"updatedAt"`
}

// ParamValueInput is submitted when saving environment or service parameter values.
type ParamValueInput struct {
	Key       string `json:"key"`
	Scope     string `json:"scope"` // "environment" or "service"
	Service   string `json:"service,omitempty"`
	Value     string `json:"value"`
	Sensitive bool   `json:"sensitive,omitempty"`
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
}

// SavePlanRequest updates service bindings and/or parameter values against a ProductVersion.
type SavePlanRequest struct {
	Product    string            `json:"product"`
	VersionID  string            `json:"versionId,omitempty"`
	Bindings   []ServiceBinding  `json:"bindings,omitempty"`
	Parameters []ParamValueInput `json:"parameters,omitempty"`
}

// PrecheckItem represents one host-level or environment-level precheck result.
type PrecheckItem struct {
	ID          string          `json:"id"`
	RunID       string          `json:"runId"`
	Category    string          `json:"category"` // node_online, exec_channel, host_resources, port_check, connectivity_db, connectivity_store, scripts_approved, params_valid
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
	Status        string         `json:"status"` // passed, failed, waived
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
	EnvID               string            `json:"envId"`
	ServiceName         string            `json:"serviceName"`
	TargetKey           string            `json:"targetKey"`
	TargetKind          string            `json:"targetKind"` // host or container
	Product             string            `json:"product"`
	Version             string            `json:"version"`
	VersionID           string            `json:"versionId,omitempty"`
	PreviousVersion     string            `json:"previousVersion,omitempty"`
	PreviousVersionID   string            `json:"previousVersionId,omitempty"`
	TemplateRef         string            `json:"templateRef,omitempty"`
	TemplateVersion     string            `json:"templateVersion,omitempty"`
	ArtifactDigest      string            `json:"artifactDigest,omitempty"`
	ParamSnapshotDigest string            `json:"paramSnapshotDigest,omitempty"`
	RunningReplicas     int               `json:"runningReplicas"`
	RunningSpec         map[string]string `json:"runningSpec,omitempty"`
	ManagedFiles        map[string]string `json:"managedFiles,omitempty"` // path -> expected sha256
	ExpectedProcess     string            `json:"expectedProcess,omitempty"`
	LastExecutionID     string            `json:"lastExecutionId,omitempty"`
	LastCheckStatus     string            `json:"lastCheckStatus,omitempty"`
	LastCheckAt         *time.Time        `json:"lastCheckAt,omitempty"`
	SourceStatus        string            `json:"sourceStatus"` // verified, inferred, reconciled
	ConfirmedBy         string            `json:"confirmedBy,omitempty"`
	ConfirmedAt         *time.Time        `json:"confirmedAt,omitempty"`
	UpdatedAt           time.Time         `json:"updatedAt"`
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
