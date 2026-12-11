package transport

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/approval"
	"hiops/internal/delivery/engineering"
	deploy "hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/node"
	"hiops/internal/node/saltjob"
	"hiops/internal/ops"
	"hiops/internal/release"
	"hiops/internal/store"
)

const (
	engineeringAPI                   = engineering.EngineeringAPI
	engineeringServiceAPI            = engineering.EngineeringServiceAPI
	activeLocalAccount               = iam.ActiveLocalAccount
	originalSaltAPI                  = saltjob.OriginalSaltAPI
	validProvisionTarget             = node.ValidProvisionTarget
	riskSendFile                     = approval.RiskSendFile
	riskRunScript                    = approval.RiskRunScript
	modelFileFingerprintPrefix       = ops.ModelFileFingerprintPrefix
	stackConfigFileFingerprintPrefix = ops.StackConfigFileFingerprintPrefix
)

type (
	Actor                = httpx.Actor
	releaseError         = httpx.ReleaseError
	businessRoute        = iam.BusinessRoute
	basicClaim           = ops.BasicClaim
	basicJobInput        = ops.BasicJobInput
	basicNodeIdentity    = ops.BasicNodeIdentity
	basicServer          = ops.BasicServer
	releaseAgentIdentity = release.ReleaseAgentIdentity
)

// Service implements Go Agent and Salt execution transports for AppModel files, scripts, and Minion installation.
type Service struct {
	DB            *sql.DB
	CredentialKey string
	ScriptRules   []deploy.IACScriptRule
	AdmitsFile    func(order deploy.ModelFileOrder) bool

	LegacyProject     func() string
	LegacyAppID       func() string
	RootLegacyProject func() string
	RootLegacyAppID   func() string

	OpsService           func() *ops.Service
	BasicAgentTx         func(r *http.Request) (*sql.Tx, basicNodeIdentity, error)
	QueueNodeProvisionTx func(ctx context.Context, tx *sql.Tx, project, actor, nodeID, action, targetVersion, explicitID string) (string, error)
	ScopeForEnvironment  func(env string) *Service

	AuthorizeDeploymentAction           func(ctx context.Context, tx *sql.Tx, actor, action string, stable bool) (bool, error)
	AuthorizeParameterDefaults          func(ctx context.Context, tx *sql.Tx, actor string) (bool, error)
	AuthorizeDeploymentDictionary       func(ctx context.Context, tx *sql.Tx, actor string) (bool, error)
	AuthorizeProtectedParameterDefaults func(ctx context.Context, tx *sql.Tx, actor string) (bool, error)

	StackConfigClaimAllowed  func(ctx context.Context, tx *sql.Tx, order deploy.ModelFileOrder, host, target, credentialKey string) (bool, bool, error)
	ModelFileClaimAllowed    func(ctx context.Context, tx *sql.Tx, env string, order deploy.ModelFileOrder, host, target, credentialKey string, observation bool) (bool, bool, error)
	ModelInstallClaimAllowed func(ctx context.Context, tx *sql.Tx, project, app, actor, action, modelJob, modelTask, targetID string) (bool, bool, error)
}

func (s *Service) legacyProject() string { return s.LegacyProject() }
func (s *Service) legacyAppID() string   { return s.LegacyAppID() }
func (s *Service) opsService() *ops.Service {
	return s.OpsService()
}
func (s *Service) basicAgentTx(r *http.Request) (*sql.Tx, basicNodeIdentity, error) {
	return s.BasicAgentTx(r)
}
func (s *Service) queueNodeProvisionTx(ctx context.Context, tx *sql.Tx, project, actor, nodeID, action, targetVersion, explicitID string) (string, error) {
	return s.QueueNodeProvisionTx(ctx, tx, project, actor, nodeID, action, targetVersion, explicitID)
}
func (s *Service) authorizeDeploymentAction(ctx context.Context, tx *sql.Tx, actor, action string, stable bool) (bool, error) {
	return s.AuthorizeDeploymentAction(ctx, tx, actor, action, stable)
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

// Exported methods for app wiring and cross-package consumers.
func (s *Service) NativeIACNodes(ctx context.Context, tx *sql.Tx, env, app, actor string, names []string) (map[string]deploy.IACNode, error) {
	return s.nativeIACNodes(ctx, tx, env, app, actor, names)
}
func (s *Service) SaltIACNodes(ctx context.Context, tx *sql.Tx, env, app, actor string, names []string) (map[string]deploy.IACNode, error) {
	return s.saltIACNodes(ctx, tx, env, app, actor, names)
}
func (s *Service) AuthorizeIACComponent(ctx context.Context, tx *sql.Tx, actor string) (bool, error) {
	return s.authorizeIACComponent(ctx, tx, actor)
}
func (s *Service) AuthorizeIACRoute(ctx context.Context, tx *sql.Tx, actor, route string) (bool, error) {
	return s.authorizeIACRoute(ctx, tx, actor, route)
}
func (s *Service) ModelFileTransport() deploy.ModelFileTransport {
	return s.modelFileTransport()
}
func (s *Service) ModelScriptTransport() deploy.ModelScriptTransport {
	return s.modelScriptTransport()
}
func (s *Service) ApproveModelFile(r *http.Request, tx *sql.Tx, env, app, actor string) (string, error) {
	return s.approveModelFile(r, tx, env, app, actor)
}
func (s *Service) AllowModelFileHandoff(ctx context.Context, tx *sql.Tx, node basicNodeIdentity, job, fp, kind, target string, observation bool) (deploy.ModelFileOrder, bool, bool, error) {
	return s.allowModelFileHandoff(ctx, tx, node, job, fp, kind, target, observation)
}
func (s *Service) SendModelFile(w http.ResponseWriter, r *http.Request, tx *sql.Tx, node basicNodeIdentity, claim basicClaim) {
	s.sendModelFile(w, r, tx, node, claim)
}
func (s *Service) IACInstallMinionBackend() deploy.IACInstallMinionBackend {
	return s.iacInstallMinionBackend()
}
func (s *Service) AuthorizeIACInstallClaim(ctx context.Context, tx *sql.Tx, agent releaseAgentIdentity, id string) (bool, bool, error) {
	return s.authorizeIACInstallClaim(ctx, tx, agent, id)
}
func (s *Service) AdmitIACInstallMinion(r *http.Request, tx *sql.Tx, order deploy.IACInstallOrder, targets []deploy.IACInstallTarget) (deploy.IACInstallBinding, error) {
	return s.admitIACInstallMinion(r, tx, order, targets)
}
func (s *Service) ObserveIACInstallMinion(ctx context.Context, tx *sql.Tx, order deploy.IACInstallOrder, target deploy.IACInstallTarget) (string, error) {
	return s.observeIACInstallMinion(ctx, tx, order, target)
}

func QueueIACBasicJob(ctx context.Context, tx *sql.Tx, plan deploy.IACAgentBatch, work agentproto.OperationWork, kind, name, message, fingerprint string, absoluteDeadline ...time.Time) (map[string]string, error) {
	return queueIACBasicJob(ctx, tx, plan, work, kind, name, message, fingerprint, absoluteDeadline...)
}
func ModelFileRiskAllowed(ctx context.Context, tx *sql.Tx, order deploy.ModelFileOrder) (bool, error) {
	return modelFileRiskAllowed(ctx, tx, order)
}
func IsIACInstallProvision(id string) bool { return isIACInstallProvision(id) }
func ValidModelIACInstallAction(action string) bool {
	return validModelIACInstallAction(action)
}
func ReadRegisteredIACNodes(ctx context.Context, tx *sql.Tx, env, app, actor string, names []string, native bool) (map[string]deploy.IACNode, error) {
	return readRegisteredIACNodes(ctx, tx, env, app, actor, names, native)
}
func ValidModelFileOrder(order deploy.ModelFileOrder) bool { return validModelFileOrder(order) }
func StackConfigSnapshotOwner(order deploy.ModelFileOrder, fp string) string {
	return stackConfigSnapshotOwner(order, fp)
}
func ValidIACInstallOrigin(order deploy.IACInstallOrder, target string) bool {
	return validIACInstallOrigin(order, target)
}

// Package-local shims to shared foundation packages.
func fail(w http.ResponseWriter, code int, msg string)     { httpx.Fail(w, code, msg) }
func internalError(w http.ResponseWriter, err error)       { httpx.InternalError(w, err) }
func respondReleaseError(w http.ResponseWriter, err error) { httpx.RespondReleaseError(w, err) }
func releaseConflict(msg string) error                     { return httpx.ReleaseConflict(msg) }
func tokenDigest(v string) string                          { return store.TokenDigest(v) }
func lockReleaseProject(ctx context.Context, tx *sql.Tx, project string) error {
	return store.LockReleaseProject(ctx, tx, project)
}
func withEnvironmentTables(ctx context.Context, tx *sql.Tx, namespace string, action func() error) error {
	return store.WithEnvironmentScope(ctx, tx, namespace, action)
}
func allowDeploy(ctx context.Context, tx *sql.Tx, project, app, actor string) error {
	return iam.AllowDeploy(ctx, tx, project, app, actor)
}
func evaluateBusinessPolicy(ctx context.Context, tx *sql.Tx, project, role, actor string, routes []businessRoute, write bool) (bool, error) {
	return iam.EvaluateBusinessPolicy(ctx, tx, project, role, actor, routes, write)
}
func readRiskPolicy(ctx context.Context, tx *sql.Tx, project, operation string) (bool, error) {
	return approval.ReadRiskPolicy(ctx, tx, project, operation)
}
func consumeOperationRisk(r *http.Request, tx *sql.Tx, actor, project, operation, resource string) (string, error) {
	return approval.ConsumeOperationRisk(r, tx, actor, project, operation, resource)
}
func riskProjectSession(r *http.Request, tx *sql.Tx, actor, project, minRole string) (string, error) {
	return approval.RiskProjectSession(r, tx, iam.LockLocalSession, actor, project, minRole)
}
func validSaltSelector(v string) bool { return node.ValidSaltSelector(v) }
func checkBasicScriptRules(ctx context.Context, tx *sql.Tx, script string) error {
	return ops.CheckBasicScriptRules(ctx, tx, script)
}
func insertBasicTargets(ctx context.Context, tx *sql.Tx, project, job string, in basicJobInput) error {
	return ops.InsertBasicTargets(ctx, tx, project, job, in)
}
func refreshBasicJob(ctx context.Context, tx *sql.Tx, job string) error {
	return ops.RefreshBasicJob(ctx, tx, job)
}
func loadBasicClaim(r *http.Request, tx *sql.Tx, a basicNodeIdentity) (basicClaim, error) {
	return ops.LoadBasicClaim(r, tx, a)
}
func iacFileWork(plan deploy.IACFileHandoff) agentproto.OperationWork {
	return ops.IACFileWork(plan)
}
func modelFileClaimMatches(claim basicClaim, order deploy.ModelFileOrder) bool {
	return ops.ModelFileClaimMatches(claim, order)
}
func tryStackStatusWriteLock(ctx context.Context, tx *sql.Tx) (bool, error) {
	return ops.TryStackStatusWriteLock(ctx, tx)
}
func hasModelFileFingerprint(fp string) bool {
	return strings.HasPrefix(fp, modelFileFingerprintPrefix) || strings.HasPrefix(fp, stackConfigFileFingerprintPrefix)
}
