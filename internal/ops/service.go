package ops

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/approval"
	auditpkg "hiops/internal/audit"
	"hiops/internal/deploy"
	execpkg "hiops/internal/exec"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/node"
	"hiops/internal/node/salt"
	"hiops/internal/node/saltjob"
	"hiops/internal/objectstore"
	"hiops/internal/release"
	"hiops/internal/store"
)

const (
	FoundationSendFileRoute          = foundationSendFileRoute
	FoundationSaltJobSchemaVersion   = foundationSaltJobSchemaVersion
	FoundationSaltJobSchema          = foundationSaltJobSchema
	FoundationSaltOpsSchemaVersion   = foundationSaltOpsSchemaVersion
	FoundationSaltOpsSchema          = foundationSaltOpsSchema
	ModelFileFingerprintPrefix       = "model-send-file-v1/"
	StackConfigFileFingerprintPrefix = "stack-config-file-v1/"
	ServiceCheckFingerprintPrefix    = "service-check-v1/"

	modelFileFingerprintPrefix       = ModelFileFingerprintPrefix
	stackConfigFileFingerprintPrefix = StackConfigFileFingerprintPrefix
	serviceCheckFingerprintPrefix    = ServiceCheckFingerprintPrefix
	originalSaltAPI                  = saltjob.OriginalSaltAPI
	riskSendFile                     = approval.RiskSendFile
	riskPushFile                     = approval.RiskPushFile
	riskRunScript                    = approval.RiskRunScript
)

func BasicNodeOperationsSchema() string { return basicNodeOperationsSchema }

var (
	ranks                      = store.RoleRanks
	ErrFoundationSaltClaimLost = errFoundationSaltClaimLost
)

type (
	Actor                = httpx.Actor
	releaseError         = httpx.ReleaseError
	portalInput          = httpx.PortalInput
	BasicNodeIdentity    = basicNodeIdentity
	BasicClaim           = basicClaim
	BasicJobInput        = basicJobInput
	BasicServer          = basicServer
	BasicParameters      = basicParameters
	BasicScriptParameter = basicScriptParameter
	BasicTargetPlan      = basicTargetPlan
	BasicSaltTargetPlan  = basicSaltTargetPlan
	FoundationSaltWork   = foundationSaltWork
	FoundationSaltOpWork = foundationSaltOpWork
	ScriptRules          = execpkg.ScriptRules
)

func ReadScriptRules(ctx context.Context, tx *sql.Tx) (ScriptRules, error) {
	return execpkg.ReadScriptRules(ctx, tx)
}

func IsModelFileTransport(job, fp string) bool {
	return strings.HasPrefix(job, deploy.ModelFileTransportPrefix) || isModelFileFingerprint(fp)
}

func isModelFileTransport(job, fp string) bool {
	return IsModelFileTransport(job, fp)
}

func isModelFileFingerprint(fp string) bool {
	return strings.HasPrefix(fp, modelFileFingerprintPrefix) || strings.HasPrefix(fp, stackConfigFileFingerprintPrefix)
}

func (a BasicNodeIdentity) ID() string      { return a.id }
func (a BasicNodeIdentity) Project() string { return a.project }
func (a BasicNodeIdentity) App() string     { return a.app }
func (a BasicNodeIdentity) Env() string     { return a.env }
func (a BasicNodeIdentity) Name() string    { return a.name }
func (a BasicNodeIdentity) Address() string { return a.address }
func (a BasicNodeIdentity) Hash() string    { return a.hash }

func (c BasicClaim) ID() string          { return c.id }
func (c BasicClaim) Job() string         { return c.job }
func (c BasicClaim) Task() string        { return c.task }
func (c BasicClaim) Kind() string        { return c.kind }
func (c BasicClaim) Status() string      { return c.status }
func (c BasicClaim) Fingerprint() string { return c.fingerprint }
func (c BasicClaim) Digest() string      { return c.digest }
func (c BasicClaim) Size() int64         { return c.size }
func (c BasicClaim) Deadline() time.Time { return c.deadline }

func (w FoundationSaltWork) ID() string    { return w.id }
func (w FoundationSaltWork) Job() string   { return w.job }
func (w FoundationSaltWork) Phase() string { return w.phase }
func (w FoundationSaltWork) Child() string { return w.child }
func (w FoundationSaltWork) Grant() string { return w.grant }
func (w FoundationSaltWork) Claim() string { return w.claim }

func NewBasicNodeIdentity(id, project, app, env, name, address, hash string) BasicNodeIdentity {
	return basicNodeIdentity{id: id, project: project, app: app, env: env, name: name, address: address, hash: hash}
}

func LoadBasicClaim(r *http.Request, tx *sql.Tx, a BasicNodeIdentity) (BasicClaim, error) {
	return loadBasicClaim(r, tx, a)
}

func InsertBasicTargets(ctx context.Context, tx *sql.Tx, project, job string, in BasicJobInput) error {
	return insertBasicTargets(ctx, tx, project, job, in)
}

func ResolveBasicNativeTargets(ctx context.Context, tx *sql.Tx, project string, servers []BasicServer, allowSalt bool) ([]BasicTargetPlan, error) {
	return resolveBasicNativeTargets(ctx, tx, project, servers, allowSalt)
}

func InsertResolvedBasicTargets(ctx context.Context, tx *sql.Tx, job, kind string, in BasicJobInput, targets []BasicTargetPlan) error {
	return insertResolvedBasicTargets(ctx, tx, job, kind, in, targets)
}

func RefreshBasicJob(ctx context.Context, tx *sql.Tx, job string) error {
	return refreshBasicJob(ctx, tx, job)
}

type Service struct {
	DB                     *sql.DB
	RootDB                 *sql.DB
	Node                   *node.Service
	Storage                objectstore.ObjectStore
	CredentialKey          string
	LegacyAgentPrefix      string
	LegacyProject          func() string
	LegacyAppID            func() string
	LegacyAccess           func(http.Handler) http.Handler
	OpenScopedEnv          func(ctx context.Context, env string) (*sql.DB, string, error)
	AuthorizeIACRoute      func(ctx context.Context, tx *sql.Tx, actor, route string) (bool, error)
	AuthorizeIACComponent  func(ctx context.Context, tx *sql.Tx, actor string) (bool, error)
	AllowModelFileHandoff  func(ctx context.Context, tx *sql.Tx, a BasicNodeIdentity, job, fingerprint, kind, target string, report bool) (deploy.ModelFileOrder, bool, bool, error)
	AllowStackStatus       func(ctx context.Context, tx *sql.Tx, a BasicNodeIdentity, job, fingerprint string, meta *agentproto.StackStatusWork) (bool, error)
	SendModelFile          func(w http.ResponseWriter, r *http.Request, tx *sql.Tx, a BasicNodeIdentity, c BasicClaim)
	ModelFileCredentialKey func(project string) string
}

func (s *Service) controlDB() *sql.DB {
	if s.RootDB != nil {
		return s.RootDB
	}
	return s.DB
}

func (s *Service) handleAgentRoute(m *http.ServeMux, method, path string, h http.HandlerFunc) {
	httpx.HandleAgentRoute(m, s.LegacyAgentPrefix, method, path, h)
}

func (s *Service) legacyProject() string { return s.LegacyProject() }
func (s *Service) legacyAppID() string   { return s.LegacyAppID() }
func (s *Service) legacyAccess(h http.Handler) http.Handler {
	return s.LegacyAccess(h)
}
func (s *Service) authorizeIACRoute(ctx context.Context, tx *sql.Tx, actor, route string) (bool, error) {
	return s.AuthorizeIACRoute(ctx, tx, actor, route)
}
func (s *Service) authorizeIACComponent(ctx context.Context, tx *sql.Tx, actor string) (bool, error) {
	return s.AuthorizeIACComponent(ctx, tx, actor)
}
func (s *Service) registeredSalt() *salt.SaltBackend { return s.Node.RegisteredSalt() }
func (s *Service) withSaltFileTables(ctx context.Context, tx *sql.Tx, action func(control string) error) error {
	return s.Node.WithSaltFileTables(ctx, tx, action)
}
func (s *Service) registeredSaltFile(ctx context.Context, tx *sql.Tx, control, selector, source, destination string) (node.RegisteredSaltFile, error) {
	return s.Node.RegisteredSaltFile(ctx, tx, control, selector, source, destination)
}
func (s *Service) runRegisteredBackup(ctx context.Context, backend *salt.SaltBackend, file node.RegisteredSaltFile, original, version string, verifyOnly bool, reserve func(context.Context, string) (node.SaltBackupReceipt, error)) (salt.SaltFileResult, error) {
	return s.Node.RunRegisteredBackup(ctx, backend, file, original, version, verifyOnly, reserve)
}
func (s *Service) checkBasicScriptRules(ctx context.Context, tx *sql.Tx, script string) error {
	return checkBasicScriptRules(ctx, tx, script)
}

// Exported methods for app wiring & tests.
func (s *Service) RegisterBasicAgent(m *http.ServeMux) { s.registerBasicAgent(m) }
func (s *Service) RegisterBasicJobs(m *http.ServeMux)  { s.registerBasicJobs(m) }
func (s *Service) BasicAgentTx(r *http.Request) (*sql.Tx, BasicNodeIdentity, error) {
	return s.basicAgentTx(r)
}
func (s *Service) ResolveBasicSaltTargets(ctx context.Context, tx *sql.Tx, actor, job string, work agentproto.OperationWork, targets []BasicTargetPlan) error {
	return s.resolveBasicSaltTargets(ctx, tx, actor, job, work, targets)
}
func (s *Service) ResolveBasicSaltOps(ctx context.Context, tx *sql.Tx, actor, kind string, work agentproto.OperationWork, targets []BasicTargetPlan) error {
	return s.resolveBasicSaltOps(ctx, tx, actor, kind, work, targets)
}
func (s *Service) ProcessFoundationSalt(ctx context.Context) (bool, error) {
	return s.processFoundationSaltJob(ctx)
}
func (s *Service) ProcessFoundationSaltOp(ctx context.Context) (bool, error) {
	return s.processFoundationSaltOp(ctx)
}
func (s *Service) ClaimFoundationSalt(ctx context.Context) (FoundationSaltWork, error) {
	return s.claimFoundationSalt(ctx)
}
func (s *Service) FoundationSaltDelivery(ctx context.Context, w FoundationSaltWork) error {
	return s.foundationSaltDelivery(ctx, w)
}
func (s *Service) ExpireBasicJob(ctx context.Context) (bool, error) {
	return s.expireBasicJob(ctx)
}

func CheckBasicScriptRules(ctx context.Context, tx *sql.Tx, script string) error {
	return checkBasicScriptRules(ctx, tx, script)
}
func BasicInvalid(msg string) error { return basicInvalid(msg) }

// Package-local shims to shared foundation packages.
func writeJSON(w http.ResponseWriter, code int, v any)          { httpx.WriteJSON(w, code, v) }
func fail(w http.ResponseWriter, code int, msg string)          { httpx.Fail(w, code, msg) }
func internalError(w http.ResponseWriter, err error)            { httpx.InternalError(w, err) }
func decode(w http.ResponseWriter, r *http.Request, v any) bool { return httpx.Decode(w, r, v) }
func decodeLimit(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	return httpx.DecodeLimit(w, r, v, limit)
}
func respondReleaseError(w http.ResponseWriter, err error) { httpx.RespondReleaseError(w, err) }
func changeHTTP(w http.ResponseWriter, err error)          { httpx.ChangeHTTP(w, err) }
func releaseConflict(msg string) error                     { return httpx.ReleaseConflict(msg) }
func validReleaseText(v string, limit int) bool            { return release.ValidReleaseText(v, limit) }
func catalogString(v string, limit int) bool               { return release.CatalogString(v, limit) }
func releaseHash(b []byte) string                          { return release.ReleaseHash(b) }
func randomReleaseLease() (string, error)                  { return release.RandomReleaseLease() }
func agentHeader(r *http.Request) (string, string)         { return release.AgentHeader(r) }
func uid() string                                          { return store.UID() }
func tokenDigest(raw string) string                        { return store.TokenDigest(raw) }
func lockReleaseProject(ctx context.Context, tx *sql.Tx, project string) error {
	return store.LockReleaseProject(ctx, tx, project)
}
func audit(ctx context.Context, tx *sql.Tx, project, actor, action, target string) error {
	return auditpkg.Record(ctx, tx, project, actor, action, target)
}
func lockLocalSession(r *http.Request, tx *sql.Tx, actorID string, write bool) (string, bool, error) {
	return iam.LockLocalSession(r, tx, actorID, write)
}
func checkOperationRisk(r *http.Request, tx *sql.Tx, actor, project, operation, resource string) error {
	return approval.CheckOperationRisk(r, tx, actor, project, operation, resource)
}
func consumeOperationRisk(r *http.Request, tx *sql.Tx, actor, project, operation, resource string) (string, error) {
	return approval.ConsumeOperationRisk(r, tx, actor, project, operation, resource)
}
func readIACScriptReceipt(w http.ResponseWriter, r *http.Request, out *agentproto.OperationResult) bool {
	return execpkg.ReadIACScriptReceipt(w, r, out)
}
func portalText(in portalInput, key string) string { return httpx.PortalText(in, key) }
func readPortalInput(w http.ResponseWriter, r *http.Request) (portalInput, bool) {
	return httpx.ReadPortalInput(w, r)
}
func portalBusinessResponse(w http.ResponseWriter, payload any, err error) {
	httpx.PortalBusinessResponse(w, payload, err)
}
func validSaltSelector(value string) bool { return node.ValidSaltSelector(value) }
func reserveSaltBackupRow(ctx context.Context, tx *sql.Tx, app, actor string, file node.RegisteredSaltFile, original, version, digest, foundationTarget string) (node.SaltBackupReceipt, error) {
	return node.ReserveSaltBackupRow(ctx, tx, app, actor, file, original, version, digest, foundationTarget)
}
func enqueueSaltFile(ctx context.Context, tx *sql.Tx, app, actor string, in node.SaltFileDispatch, targets []node.RegisteredSaltFile) (node.SaltFileAdmission, error) {
	return node.EnqueueSaltFile(ctx, tx, app, actor, in, targets)
}
