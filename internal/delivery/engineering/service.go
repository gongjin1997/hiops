package engineering

import (
	"context"
	"database/sql"
	"net/http"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/approval"
	auditpkg "hiops/internal/audit"
	"hiops/internal/delivery/wire"
	"hiops/internal/deploy"
	execpkg "hiops/internal/exec"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/objectstore"
	"hiops/internal/observe"
	"hiops/internal/ops"
	"hiops/internal/release"
	"hiops/internal/store"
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

	riskSendFile = approval.RiskSendFile
)

func RunSchema() string                  { return engineeringRunSchema }
func TemplateQueueIndexesSchema() string { return engineeringTemplateQueueIndexesSchema }

type (
	Actor              = httpx.Actor
	portalInput        = httpx.PortalInput
	releaseError       = httpx.ReleaseError
	releaseInput       = release.ReleaseInput
	businessRoute      = iam.BusinessRoute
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
	AppDeploy         *deploy.Provider
	IACScriptRules    deploy.IACScriptRegistry

	LegacyProject func() string
	LegacyAppID   func() string
	LegacyAccess  func(http.Handler) http.Handler
	ProjectAuth   func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool)
	OpenEnvDB     func(ctx context.Context, project string) (*sql.DB, func(), error)

	ObserveService          func() *observe.Service
	OpsService              func() *ops.Service
	IACAgentBackend         func() deploy.IACAgentOperations
	IACInstallMinionBackend func() deploy.IACInstallMinionBackend

	ApproveModelFile        func(r *http.Request, tx *sql.Tx, env, app, actor string) (string, error)
	ModelFileRiskAllowed    func(ctx context.Context, tx *sql.Tx, order deploy.ModelFileOrder) (bool, error)
	QueueIACBasicJob        func(ctx context.Context, tx *sql.Tx, plan deploy.IACAgentBatch, work agentproto.OperationWork, kind, name, message, fingerprint string, absoluteDeadline ...time.Time) (map[string]string, error)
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

func (s *Service) legacyProject() string                    { return s.LegacyProject() }
func (s *Service) legacyAppID() string                      { return s.LegacyAppID() }
func (s *Service) legacyAccess(h http.Handler) http.Handler { return s.LegacyAccess(h) }
func (s *Service) project(w http.ResponseWriter, r *http.Request, minRole string) (Actor, bool) {
	return s.ProjectAuth(w, r, minRole)
}
func (s *Service) registerDeclared(m *http.ServeMux, spec httpx.RouteSpec, h http.HandlerFunc) {
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, spec, h)
}
func (s *Service) observeService() *observe.Service { return s.ObserveService() }
func (s *Service) opsService() *ops.Service         { return s.OpsService() }
func (s *Service) iacAgentBackend() deploy.IACAgentOperations {
	return s.IACAgentBackend()
}
func (s *Service) iacInstallMinionBackend() deploy.IACInstallMinionBackend {
	return s.IACInstallMinionBackend()
}
func (s *Service) approveModelFile(r *http.Request, tx *sql.Tx, env, app, actor string) (string, error) {
	return s.ApproveModelFile(r, tx, env, app, actor)
}
func (s *Service) reserveRelease(ctx context.Context, tx *sql.Tx, project, actor, intent, fp string, in release.ReleaseInput) (string, bool, error) {
	return s.ReserveRelease(ctx, tx, project, actor, intent, fp, in)
}
func (s *Service) authorizeDeploymentAction(ctx context.Context, tx *sql.Tx, actor, action string, stable bool) (bool, error) {
	return s.AuthorizeDeploymentAction(ctx, tx, actor, action, stable)
}
func (s *Service) authorizeRuntimeGlobalWrite(ctx context.Context, tx *sql.Tx, actor, path string) (bool, error) {
	return s.AuthorizeRuntimeGlobalWrite(ctx, tx, actor, path)
}
func (s *Service) authorizeParameterDefaults(ctx context.Context, tx *sql.Tx, actor string) (bool, error) {
	return s.AuthorizeParameterDefaults(ctx, tx, actor)
}
func (s *Service) authorizeDeploymentDictionary(ctx context.Context, tx *sql.Tx, actor string) (bool, error) {
	return s.AuthorizeDeploymentDictionary(ctx, tx, actor)
}
func (s *Service) authorizeProtectedParameterDefaults(ctx context.Context, tx *sql.Tx, actor string) (bool, error) {
	return s.AuthorizeProtectedParameterDefaults(ctx, tx, actor)
}

// Exported entrypoints for app wiring and black-box tests.
func (s *Service) RegisterEngineeringRuns(m *http.ServeMux) { s.registerEngineeringRuns(m) }
func (s *Service) RegisterEngineeringTemplates(m *http.ServeMux) {
	s.registerEngineeringTemplates(m)
}
func (s *Service) RegisterDeliveryServiceDeployModeRoute(m *http.ServeMux) {
	s.registerDeliveryServiceDeployModeRoute(m)
}
func (s *Service) ProcessEngineering(ctx context.Context) (bool, error) {
	return s.processEngineering(ctx)
}
func (s *Service) ProcessEngineeringTemplates(ctx context.Context) (bool, error) {
	return s.processEngineeringTemplates(ctx)
}
func (s *Service) RunNodeServiceCheck(ctx context.Context, project, actor string, def observe.CheckDefinition, targetHosts []string, triggerType, triggerRef string) (observe.CheckRun, error) {
	return s.runNodeServiceCheck(ctx, project, actor, def, targetHosts, triggerType, triggerRef)
}
func (s *Service) BuildServiceCheckWork(ctx context.Context, tx *sql.Tx, app string, def observe.CheckDefinition) (*agentproto.ServiceCheckWork, string, error) {
	return s.buildServiceCheckWork(ctx, tx, app, def)
}
func (s *Service) TemplateProject(ctx context.Context, id string) (ProjectTemplate, error) {
	return s.templateProject(ctx, id)
}
func (s *Service) ValidateEngineeringTemplate(ctx context.Context, proj ProjectTemplate, row httpx.PortalInput, captured wire.TemplateServiceSnapshot) (httpx.PortalInput, error) {
	return s.validateEngineeringTemplate(ctx, proj, row, captured)
}
func (s *Service) CapturedValidationInputs(ctx context.Context, job TemplateWork) (wire.TemplateServiceSnapshot, error) {
	return s.capturedValidationInputs(ctx, job)
}
func (s *Service) QueueEngineeringTemplateValidations(ctx context.Context, proj ProjectTemplate, actor string, ids []string) (int, error) {
	return s.queueEngineeringTemplateValidations(ctx, proj, actor, ids)
}
func (s *Service) FinishEngineeringTemplate(ctx context.Context, job TemplateWork, state string, out httpx.PortalInput) (bool, error) {
	return s.finishEngineeringTemplate(ctx, job, state, out)
}
func (s *Service) ClearEngineeringTemplateValidation(ctx context.Context, proj ProjectTemplate, actor string) error {
	return s.clearEngineeringTemplateValidation(ctx, proj, actor)
}

func NewProjectTemplate(id, version, description string) ProjectTemplate {
	return engineeringProjectTemplate{id: id, version: version, description: description}
}
func Key(kind, project, id string) string { return engineeringKey(kind, project, id) }
func Int(v any) int64                     { return engineeringInt(v) }
func Marshal(v any) string                { return marshalEngineering(v) }

func (s *Service) OpenEngineeringFileApproval(ctx context.Context, tx *sql.Tx, run, service, actor string, config httpx.PortalInput) (string, error) {
	return s.openEngineeringFileApproval(ctx, tx, engineeringItem{run: run, service: service, actor: actor, config: config})
}
func (s *Service) ResolveNodeCheckTargets(ctx context.Context, tx *sql.Tx, project string, targetHosts []string, engineeringConfig httpx.PortalInput) ([]execpkg.Target, error) {
	return s.resolveNodeCheckTargets(ctx, tx, project, targetHosts, engineeringConfig)
}
func (s *Service) DispatchNodeServiceCheckTx(ctx context.Context, tx *sql.Tx, project, app, actor, runID string, def observe.CheckDefinition, spec *agentproto.ServiceCheckWork, scriptContent string, targets []execpkg.Target, attempt int) ([]DispatchedCheckJob, []observe.CheckResult, error) {
	return s.dispatchNodeServiceCheckTx(ctx, tx, project, app, actor, runID, def, spec, scriptContent, targets, attempt)
}
func (s *Service) ListTemplatesFromSource(ctx context.Context, app, version, mode string) ([]deploy.DeliveryKitItem, error) {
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

// Package-local shims to shared foundation packages.
func writeJSON(w http.ResponseWriter, code int, v any) { httpx.WriteJSON(w, code, v) }
func fail(w http.ResponseWriter, code int, msg string) { httpx.Fail(w, code, msg) }
func portalText(in portalInput, key string) string     { return httpx.PortalText(in, key) }
func policyError(msg string) error                     { return iam.PolicyError(msg) }
func basicInvalid(msg string) error                    { return ops.BasicInvalid(msg) }
func uid() string                                      { return store.UID() }
func tokenDigest(v string) string                      { return store.TokenDigest(v) }
func releaseHash(b []byte) string                      { return release.ReleaseHash(b) }
func validReleaseText(v string, limit int) bool        { return release.ValidReleaseText(v, limit) }
func lockReleaseProject(ctx context.Context, tx *sql.Tx, project string) error {
	return store.LockReleaseProject(ctx, tx, project)
}
func authorizeChange(ctx context.Context, tx *sql.Tx, project, actor, minRole string) error {
	return release.AuthorizeChange(ctx, tx, project, actor, minRole)
}
func allowDeploy(ctx context.Context, tx *sql.Tx, project, app, actor string) error {
	return iam.AllowDeploy(ctx, tx, project, app, actor)
}
func evaluateBusinessPolicy(ctx context.Context, db *sql.DB, project, role, actor string, routes []businessRoute, write bool) (bool, error) {
	return iam.EvaluateBusinessPolicy(ctx, db, project, role, actor, routes, write)
}
func audit(ctx context.Context, tx *sql.Tx, project, actor, action, target string) error {
	return auditpkg.Record(ctx, tx, project, actor, action, target)
}
func readRiskPolicy(ctx context.Context, tx *sql.Tx, project, operation string) (bool, error) {
	return approval.ReadRiskPolicy(ctx, tx, project, operation)
}
func addReleaseEvent(ctx context.Context, tx *sql.Tx, rel, task, node, kind, status string, progress int, message string) error {
	return release.AddReleaseEvent(ctx, tx, rel, task, node, kind, status, progress, message)
}
func refreshRelease(ctx context.Context, tx *sql.Tx, releaseID string) error {
	return release.RefreshRelease(ctx, tx, releaseID)
}
