// Package version implements the immutable Product Version library, Manifest v2
// parsing/verification, streaming artifact transfer, version diffing, and
// version-scoped batch script registration (方案 5.8 & 6.14, P5-16).
package version

import (
	"encoding/json"
	"strings"
	"time"

	"hiops/internal/execution"
)

// ParamDefinition defines a typed parameter shipped with a product version.
type ParamDefinition struct {
	Key          string `json:"key"`
	Scope        string `json:"scope"` // "environment" or "service"
	Service      string `json:"service,omitempty"`
	Type         string `json:"type"` // "string", "int", "bool", "host_list", "secret", "jdbc"
	Required     bool   `json:"required"`
	DefaultValue string `json:"defaultValue,omitempty"`
	HasDefault   bool   `json:"hasDefault,omitempty" label:"敏感参数已设置默认值"`
	Sensitive    bool   `json:"sensitive,omitempty"`
	Description  string `json:"description,omitempty"`
}

// IsSensitive also covers older manifests that only specified the secret type.
func (p ParamDefinition) IsSensitive() bool {
	return p.Sensitive || strings.EqualFold(strings.TrimSpace(p.Type), "secret")
}

// CheckSpec defines a service health check shipped with a product version.
type CheckSpec struct {
	Name            string `json:"name"`
	Kind            string `json:"kind"`      // "http", "tcp", "process", "script"
	Execution       string `json:"execution"` // "platform" or "node"
	Target          string `json:"target"`
	ExpectedCode    int    `json:"expectedCode,omitempty"`
	ExpectedContent string `json:"expectedContent,omitempty"`
	TimeoutSeconds  int    `json:"timeoutSeconds,omitempty"`
	Retries         int    `json:"retries,omitempty"`
	IntervalSeconds int    `json:"intervalSeconds,omitempty"`
	StartupWaitSec  int    `json:"startupWaitSeconds,omitempty"`
}

// FailurePolicySpec specifies default step/host failure policy for a service.
type FailurePolicySpec struct {
	RetryCount              int    `json:"retryCount,omitempty"`
	RetryIntervalSeconds    int    `json:"retryIntervalSeconds,omitempty"`
	OnFailure               string `json:"onFailure,omitempty"` // "fail" or "continue"
	BatchSize               int    `json:"batchSize,omitempty"`
	MaxConcurrency          int    `json:"maxConcurrency,omitempty"`
	FailureTolerancePercent int    `json:"failureTolerancePercent,omitempty"`
	CancelOthersOnFailure   *bool  `json:"cancelOthersOnFailure,omitempty"`
}

// StepPolicy 把清单允许的失败策略投影到执行内核，供引入、预览和执行共用。
func (p FailurePolicySpec) StepPolicy() execution.StepPolicy {
	return execution.StepPolicy{
		RetryCount: p.RetryCount, RetryIntervalSeconds: p.RetryIntervalSeconds, OnFailure: p.OnFailure,
		BatchSize: p.BatchSize, MaxConcurrency: p.MaxConcurrency, FailureTolerancePercent: p.FailureTolerancePercent,
		CancelOthersOnFailure: p.CancelOthersOnFailure,
	}
}

// ScriptEntry describes a script shipped in Manifest v2 with its SHA-256 digest.
type ScriptEntry struct {
	Name    string   `json:"name"`
	Service string   `json:"service"`
	Action  string   `json:"action,omitempty"` // "install" (default), "upgrade", "rollback", "uninstall"
	Type    string   `json:"type"`             // "shell", "sh", "python", "sql"
	Path    string   `json:"path"`
	Content string   `json:"-"`
	SHA256  string   `json:"sha256"`
	Params  []string `json:"params,omitempty"`
}

// ArtifactEntry describes one artifact in the product manifest.
type ArtifactEntry struct {
	ID             string `json:"id"`
	Type           string `json:"type"`
	Name           string `json:"name"`
	ServiceName    string `json:"service_name"`
	Version        string `json:"version"`
	Path           string `json:"path"`
	Pathname       string `json:"pathname,omitempty"`
	TagInfo        string `json:"tag_info,omitempty"`
	ChecksumSHA256 string `json:"checksum_sha256"`
	Size           int64  `json:"size,omitempty"`

	Transferred bool `json:"transferred,omitempty"`
}

// ConnectionSpec declares a named external/database connection in Manifest v2 (B15).
// Services reference it by name via ServiceSpec.Connection so precheck, sqlTool, and
// service checks resolve parameter keys dynamically instead of hardcoding DB_*.
type ConnectionSpec struct {
	Name          string `json:"name"`
	Type          string `json:"type"` // e.g. "postgres"
	URLParam      string `json:"urlParam"`
	UserParam     string `json:"userParam,omitempty"`
	PasswordParam string `json:"passwordParam,omitempty"`
}

// ServiceSpec describes one service in a product version.
type ServiceSpec struct {
	Name                 string            `json:"name"`
	App                  string            `json:"app"`
	Tier                 string            `json:"tier"` // M1, M2, M3
	DependsOn            []string          `json:"dependsOn,omitempty"`
	DeployMode           string            `json:"deployMode"` // "template", "release", "container", "none"
	TemplateRef          string            `json:"templateRef"`
	TemplateDoc          json.RawMessage   `json:"-"`
	ArtifactRefs         []string          `json:"artifactRefs,omitempty"`
	DefaultReplicas      int               `json:"defaultReplicas"`
	DefaultSpec          map[string]string `json:"defaultSpec,omitempty"`
	DeployTimeoutSeconds int               `json:"deployTimeoutSeconds"`
	FailurePolicy        FailurePolicySpec `json:"failurePolicy,omitempty"`
	Checks               []CheckSpec       `json:"checks,omitempty"`
	Connection           string            `json:"connection,omitempty"`
	SQLFile              string            `json:"sqlFile,omitempty"`
	SQLRollbackFile      string            `json:"sqlRollbackFile,omitempty"`
	SQLVersion           string            `json:"sqlVersion,omitempty"`
	ContainerManifest    string            `json:"containerManifest,omitempty"`
}

type fileRef struct{ kind, path string }

// 引入文件和核对入库声明共用清单中的三个位置。
func (s *ServiceSpec) files() [3]fileRef {
	return [3]fileRef{{"sql", s.SQLFile}, {"sql_rollback", s.SQLRollbackFile}, {"container_manifest", s.ContainerManifest}}
}

// ManifestV2 is the version-2 delivery manifest format (方案 5.8, P5-16).
type ManifestV2 struct {
	FormatVersion int               `json:"formatVersion"`
	Product       string            `json:"product"`
	Name          string            `json:"name"`
	Version       string            `json:"version"`
	Description   string            `json:"description,omitempty"`
	UpgradeFrom   []string          `json:"upgradeFrom,omitempty"`
	Connections   []ConnectionSpec  `json:"connections,omitempty"`
	Artifactory   []ArtifactEntry   `json:"artifactory"`
	Services      []ServiceSpec     `json:"services"`
	Parameters    []ParamDefinition `json:"parameters,omitempty"`
	Scripts       []ScriptEntry     `json:"scripts,omitempty"`
	Signature     string            `json:"signature,omitempty"`
	SignatureAlg  string            `json:"signatureAlgorithm,omitempty"`
}

// VersionFile stores an immutable SQL script, rollback SQL script, or container manifest
// verified and persisted inside the version library database (B16).
type VersionFile struct {
	ID          string `json:"id"`
	VersionID   string `json:"versionId,omitempty"`
	ServiceName string `json:"serviceName"`
	Kind        string `json:"kind"` // "sql", "sql_rollback", "container_manifest"
	RelPath     string `json:"relPath"`
	SHA256      string `json:"sha256"`
	SizeBytes   int    `json:"sizeBytes"`
	Content     string `json:"-"`
}

// ProductVersionListItem contains only the metadata selected by the two list
// routes. Service details and the import source belong to ProductVersion.
type ProductVersionListItem struct {
	ID             string     `json:"id" label:"版本编号" required:"true"`
	Product        string     `json:"product" label:"产品编码" required:"true"`
	Name           string     `json:"name" label:"产品名称" required:"true"`
	Version        string     `json:"version" label:"版本号" required:"true"`
	Description    string     `json:"description,omitempty" label:"版本说明"`
	ManifestSHA256 string     `json:"manifestSha256" label:"清单摘要" required:"true"`
	UpgradeFrom    []string   `json:"upgradeFrom,omitempty" label:"可升级来源"`
	SignedVerified bool       `json:"signedVerified" label:"签名已验证" required:"true"`
	SignatureAlg   string     `json:"signatureAlgorithm,omitempty" label:"签名算法"`
	CreatedBy      string     `json:"createdBy" label:"创建人" required:"true"`
	CreatedAt      time.Time  `json:"createdAt" label:"创建时间" required:"true"`
	ServiceCount   int64      `json:"serviceCount" label:"版本服务数" required:"true" minimum:"0"`
	DisabledAt     *time.Time `json:"disabledAt,omitempty" label:"停用时间" desc:"停用的版本不出现在新建交付工程里，已有工程不受影响"`

	UpgradeAllowed *bool              `json:"upgradeAllowed,omitempty" label:"可从本环境升级" desc:"未授权查看环境现网时不返回"`
	Deployment     *VersionDeployment `json:"deployment,omitempty" label:"本环境部署情况" desc:"仅环境列表按可见证据提供，缺失表示未知"`
}

// VersionDeployment contains only positive evidence for this environment.
// A missing ledger entry or run is not an assertion of non-deployment.
type VersionDeployment struct {
	DeployedServiceCount int64 `json:"deployedServiceCount,omitempty" label:"现网已部署服务数" minimum:"1" desc:"按本版本现网服务去重，证据缺失时省略"`
	Deploying            bool  `json:"deploying,omitempty" label:"部署中" desc:"仅有权且有在途交付执行时返回 true"`
}

type ProductVersionList struct {
	NextCursor string                   `json:"nextCursor,omitempty" label:"下一页游标"`
	Items      []ProductVersionListItem `json:"items" label:"产品版本" required:"true"`
	Total      int                      `json:"total" label:"本次返回条数" required:"true" minimum:"0"`
}

// ProductVersion represents one immutable imported product version record.
type ProductVersion struct {
	ID             string   `json:"id"`
	Product        string   `json:"product"`
	Name           string   `json:"name"`
	Version        string   `json:"version"`
	Description    string   `json:"description,omitempty"`
	ManifestSHA256 string   `json:"manifestSha256"`
	UpgradeFrom    []string `json:"upgradeFrom,omitempty"`
	SignedVerified bool     `json:"signedVerified"`
	SignatureAlg   string   `json:"signatureAlgorithm,omitempty"`

	CreatedBy   string            `json:"createdBy"`
	CreatedAt   time.Time         `json:"createdAt"`
	DisabledAt  *time.Time        `json:"disabledAt,omitempty"`
	DisabledBy  string            `json:"disabledBy,omitempty"`
	Connections []ConnectionSpec  `json:"connections,omitempty"`
	Services    []ServiceSpec     `json:"services,omitempty"`
	Parameters  []ParamDefinition `json:"parameters,omitempty"`
	Scripts     []ScriptEntry     `json:"scripts,omitempty"`
	Artifacts   []ArtifactEntry   `json:"artifacts,omitempty"`
	Files       []VersionFile     `json:"files,omitempty"`
	Notice      string            `json:"notice,omitempty"`
}

// ImportScriptRegistration binds first registration to one authorized environment.
// The identity is supplied by the operator, never by the shared manifest.
type ImportScriptRegistration struct {
	EnvironmentID string `json:"environmentId" label:"登记环境" required:"true"`
	ExecuteUser   string `json:"executeUser" label:"执行账号" required:"true" maxLength:"32"`
}

// ImportRequest submits a Manifest v2 directory (relative to KitRoot) or explicit manifest path for import.
type ImportRequest struct {
	ScriptRegistration *ImportScriptRegistration `json:"scriptRegistration,omitempty" label:"指定单环境首次登记"`
	ManifestRelPath    string                    `json:"manifestRelPath,omitempty" label:"清单相对路径" required:"true" maxLength:"512"` // Relative to KitRoot, e.g. "1.0.0/sample-erp/manifest-v2.json"
	PublicKeyBase64    string                    `json:"publicKeyBase64,omitempty" label:"签名公钥" maxLength:"256"`                   // Optional Ed25519 public key (Decision D3)
	RequireSignature   bool                      `json:"requireSignature,omitempty" label:"强制校验签名"`
}

// VersionScriptStatus describes environment script registration state for one script in a version.
type VersionScriptStatus struct {
	OpsScriptName     string `json:"opsScriptName,omitempty"`
	ExecuteUser       string `json:"executeUser"`
	ExecuteUserSource string `json:"executeUserSource,omitempty"` // "registered" requires a match, "agent_process" inherits the Agent identity in delivery.
	ScriptName        string `json:"scriptName"`
	Service           string `json:"service"`
	Type              string `json:"type"`
	SHA256            string `json:"sha256"`
	Status            string `json:"status" label:"脚本登记状态" desc:"approved 已登记，unregistered 未登记"`
	ReusedExisting    bool   `json:"reusedExisting"`
	ChangedFromPrev   bool   `json:"changedFromPrev"`
	PreviousSHA256    string `json:"previousSha256,omitempty"`
	OpsScriptID       string `json:"opsScriptId,omitempty"`
	ApprovalSource    string `json:"approvalSource,omitempty"`
	ContentPreview    string `json:"contentPreview,omitempty"`
	PrevContentSample string `json:"prevContentSample,omitempty"`
}

// VersionScriptsView describes current script registrations for one environment.
type VersionScriptsView struct {
	VersionID     string                `json:"versionId"`
	Product       string                `json:"product"`
	Version       string                `json:"version"`
	AllApproved   bool                  `json:"allApproved" label:"脚本已全部登记"`
	ApprovedCount int                   `json:"approvedCount" label:"已登记数"`
	ReusedCount   int                   `json:"reusedCount"`
	PendingCount  int                   `json:"pendingCount" label:"未登记数"`
	Items         []VersionScriptStatus `json:"items" required:"true"`
}

// RegisterVersionScriptsRequest registers version scripts (Z5). SyncOnly
// retries bundled templates and manifests without changing registration.
type RegisterVersionScriptsRequest struct {
	SyncOnly    bool   `json:"syncOnly,omitempty" label:"仅重试模板和清单同步"`
	Comment     string `json:"comment,omitempty" label:"登记备注" maxLength:"256"`
	ExecuteUser string `json:"executeUser,omitempty" label:"执行账号" maxLength:"32"`
}

// RegisterArtifactsRequest registers a product version's transferred artifacts into an environment's software repository.
type RegisterArtifactsRequest struct {
	Comment string `json:"comment,omitempty" label:"登记备注" maxLength:"256"`
}

// RegisteredArtifact maps a product version entry to the environment package.
type RegisteredArtifact struct {
	ArtifactID string `json:"artifactId" label:"制品编号"`
	SourceID   string `json:"sourceId" label:"版本清单中的制品编号"`
	Name       string `json:"name" label:"软件名称"`
	Version    string `json:"version" label:"版本号"`
	SHA256     string `json:"sha256" label:"SHA-256 摘要"`
	SizeBytes  int64  `json:"sizeBytes" label:"文件大小"`
	Reused     bool   `json:"reused" label:"复用已有制品"`
}

type RegisteredArtifacts struct {
	Items []RegisteredArtifact `json:"items" required:"true" label:"登记结果"`
	Total int                  `json:"total" label:"制品数量"`
}

// VersionDiff compares two ProductVersions across services, artifacts, templates, scripts, and parameters.
type VersionDiff struct {
	FromVersionID string            `json:"fromVersionId"`
	FromVersion   string            `json:"fromVersion"`
	ToVersionID   string            `json:"toVersionId"`
	ToVersion     string            `json:"toVersion"`
	Services      []ServiceDiffItem `json:"services"`
	Artifacts     []NamedDiffItem   `json:"artifacts"`
	Scripts       []NamedDiffItem   `json:"scripts"`
	Parameters    []NamedDiffItem   `json:"parameters"`
}

// ServiceFieldDiff describes one changed category of a service between two versions (B14).
type ServiceFieldDiff struct {
	Category   string `json:"category"` // e.g. "SQL 内容", "SQL 回退脚本", "容器清单", "制品", "脚本", "检查项", "默认规格", "部署方式", "模板"
	FromDigest string `json:"fromDigest,omitempty"`
	ToDigest   string `json:"toDigest,omitempty"`
	Detail     string `json:"detail,omitempty"`
}

// ServiceComponentDigests holds per-component SHA-256 digests of one service within a product version (B14).
type ServiceComponentDigests struct {
	DeployMode              string
	TemplateDigest          string
	SQLVersion              string
	SQLDigest               string
	SQLRollbackDigest       string
	ContainerManifestDigest string
	ArtifactsDigest         string
	ScriptsDigest           string
	ChecksDigest            string
	DefaultSpecDigest       string
	Combined                string
}

// ServiceDiffItem describes how one service differs between two versions.
type ServiceDiffItem struct {
	ServiceName     string             `json:"serviceName"`
	Action          string             `json:"action"` // "added", "removed", "changed", "unchanged"
	Categories      []string           `json:"categories,omitempty"`
	Changes         []ServiceFieldDiff `json:"changes,omitempty"`
	Reasons         []string           `json:"reasons,omitempty"`
	FromTemplateRef string             `json:"fromTemplateRef,omitempty"`
	ToTemplateRef   string             `json:"toTemplateRef,omitempty"`
}

// NamedDiffItem describes an added/removed/changed/unchanged artifact, script, or param.
type NamedDiffItem struct {
	Key        string `json:"key"`
	Service    string `json:"service,omitempty"`
	Action     string `json:"action"` // "added", "removed", "changed", "unchanged"
	FromDigest string `json:"fromDigest,omitempty"`
	ToDigest   string `json:"toDigest,omitempty"`
	Detail     string `json:"detail,omitempty"`
}

// VersionDisableRequest switches a version's availability for new projects.
type VersionDisableRequest struct {
	Disabled *bool `json:"disabled" label:"是否停用" required:"true"`
}
