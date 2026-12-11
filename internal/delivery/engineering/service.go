package engineering

import (
	"context"
	"database/sql"
	"net/http"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/delivery/wire"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/kitting"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
	"hiops/internal/observe"
	"hiops/internal/ops"
	"hiops/internal/release"
)

const (
	EngineeringAPI                 = engineeringAPI
	EngineeringServiceAPI          = engineeringServiceAPI
	EngineeringTemplatePrefix      = engineeringTemplatePrefix
	UnsupportedCheckChannelMessage = unsupportedCheckChannelMessage
	ValidationInstallationKey      = validationInstallationKey
	EngineeringTemplateQueueSchema = engineeringTemplateQueueSchema
	EngineeringTemplateClaimSQL    = engineeringTemplateClaimSQL
	ValidationSnapshotSchema       = engineeringValidationSnapshotSchema
	FileApprovalField              = engineeringFileApprovalField
)

func RunSchema() string                  { return engineeringRunSchema }
func TemplateQueueIndexesSchema() string { return engineeringTemplateQueueIndexesSchema }

type (
	ProjectTemplate    = engineeringProjectTemplate
	TemplateWork       = engineeringTemplateWork
	DispatchedCheckJob = dispatchedNodeCheckJob
)

// DeliveryConfig carries the delivery storage and credential settings needed by engineering workflows.
type DeliveryConfig struct {
	CredentialKey          string
	TemplateTargetDir      string
	TemplateTargetBucket   string
	VersionSourceDir       string
	VersionSourceBucket    string
	Storage                objectstore.ObjectStore
	ResolveDeliveryStorage func(context.Context) (wire.DeliveryStorageSettings, bool)
}

// Service owns delivery engineering runs, template validation/import queues, and engineering service checks.
type Service struct {
	DB                *sql.DB
	RootDB            *sql.DB
	Routes            *httpx.RouteRegistry
	LegacyAPIV1Prefix string
	Delivery          DeliveryConfig
	AppDeploy         *contract.Provider
	IACScriptRules    contract.IACScriptRegistry

	LegacyProject func() string
	LegacyAppID   func() string
	LegacyAccess  func(http.Handler) http.Handler
	ProjectAuth   func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool)
	OpenEnvDB     func(ctx context.Context, project string) (*sql.DB, func(), error)

	ObserveService          func() *observe.Service
	OpsService              func() *ops.Service
	IACAgentBackend         func() contract.IACAgentOperations
	IACInstallMinionBackend func() contract.IACInstallMinionBackend

	ApproveModelFile        func(r *http.Request, tx *sql.Tx, env, app, actor string) (string, error)
	ModelFileRiskAllowed    func(ctx context.Context, tx *sql.Tx, order contract.ModelFileOrder) (bool, error)
	QueueIACBasicJob        func(ctx context.Context, tx *sql.Tx, plan contract.IACAgentBatch, work agentproto.OperationWork, kind, name, message, fingerprint string, absoluteDeadline ...time.Time) (map[string]string, error)
	TryStackStatusWriteLock func(ctx context.Context, tx *sql.Tx) (bool, error)
	ReserveRelease          func(ctx context.Context, tx *sql.Tx, project, actor, intent, fp string, in release.ReleaseInput) (string, bool, error)

	AuthorizeDeploymentAction           func(ctx context.Context, tx *sql.Tx, actor, action string, stable bool) (bool, error)
	AuthorizeRuntimeGlobalWrite         func(ctx context.Context, tx *sql.Tx, actor, path string) (bool, error)
	AuthorizeParameterDefaults          func(ctx context.Context, tx *sql.Tx, actor string) (bool, error)
	AuthorizeDeploymentDictionary       func(ctx context.Context, tx *sql.Tx, actor string) (bool, error)
	AuthorizeProtectedParameterDefaults func(ctx context.Context, tx *sql.Tx, actor string) (bool, error)

	ReadTemplateValues               func(ctx context.Context, tx *sql.Tx, app, mapping, credential string) (wire.TemplateValues, error)
	ReadTemplateApplicationValues    func(ctx context.Context, tx *sql.Tx, app, credential string) ([]wire.NamedTemplateValue, error)
	ResolveTemplateServiceParameters func(snapshot wire.TemplateServiceSnapshot, credential string) ([]wire.NamedTemplateValue, error)
	CaptureTemplateServiceParameters func(ctx context.Context, tx *sql.Tx, app string, mappings []string) (map[string]wire.TemplateServiceSnapshot, error)
}

func (s *Service) controlDB() *sql.DB {
	if s.RootDB != nil {
		return s.RootDB
	}
	return s.DB
}

func (s *Service) registerDeclared(m *http.ServeMux, spec httpx.RouteSpec, h http.HandlerFunc) {
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, spec, h)
}

func NewProjectTemplate(id, version, description string) ProjectTemplate {
	return engineeringProjectTemplate{id: id, version: version, description: description}
}

func (s *Service) OpenEngineeringFileApproval(ctx context.Context, tx *sql.Tx, run, service, actor string, config httpx.PortalInput) (string, error) {
	return s.openEngineeringFileApproval(ctx, tx, engineeringItem{run: run, service: service, actor: actor, config: config})
}

func (s *Service) ListTemplatesFromSource(ctx context.Context, app, version, mode string) ([]kitting.DeliveryKitItem, error) {
	return s.engineeringTemplateSource().apps.List(ctx, app, version, mode)
}

func NewTemplateWork(project, operation, key, signature, lease, actor string, row httpx.PortalInput, snapshot []byte) TemplateWork {
	return engineeringTemplateWork{project: project, operation: operation, key: key, signature: signature, lease: lease, actor: actor, row: row, snapshot: snapshot}
}

func (w TemplateWork) Project() string   { return w.project }
func (w TemplateWork) Operation() string { return w.operation }
func (w TemplateWork) Key() string       { return w.key }
func (w TemplateWork) Actor() string     { return w.actor }
func (w TemplateWork) Lease() string     { return w.lease }
func (w TemplateWork) Signature() string { return w.signature }
func (w TemplateWork) Snapshot() []byte  { return w.snapshot }
func (w TemplateWork) Stale() bool       { return w.stale }

func (w TemplateWork) WithKey(key string) TemplateWork {
	w.key = key
	return w
}
func (w TemplateWork) WithOperationAndLease(op, lease string) TemplateWork {
	w.operation, w.lease = op, lease
	return w
}

func ClaimTemplateWork(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, lease string) (TemplateWork, error) {
	job := engineeringTemplateWork{lease: lease}
	var requested []byte
	err := db.QueryRowContext(ctx, engineeringTemplateClaimSQL, lease).
		Scan(&job.project, &job.operation, &job.key, &job.actor, &requested, &job.signature, &job.snapshot, &job.stale)
	return job, err
}
