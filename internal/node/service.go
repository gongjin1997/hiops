package node

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/node/salt"
	"net/http"
	"sync"

	"hiops/internal/agentproto"
	"hiops/internal/approval"
	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/release"
	"hiops/internal/store"
)

const (
	NodeEnrollmentSchema = nodeEnrollmentSchema
	NodeLifecycleSchema  = nodeLifecycleSchema
	EnrollmentPath       = enrollmentPath
	NodeProvisionPath    = nodeProvisionPath
	PeerProbePermitPath  = peerProbePermitPath
	PeerProbeStatusPath  = peerProbeStatusPath
	OriginalSaltAPI      = originalSaltAPI
	OriginalFileCommand  = originalFileCommand
	OriginalConnection   = originalConnection
	SaltFileSchema       = saltFileSchema

	activeLocalAccount = iam.ActiveLocalAccount
	sessionCookieName  = iam.SessionCookieName
)

var (
	applicationSlug           = release.ApplicationSlug
	ErrIACInstallClaimBusy    = errors.New("IaC 节点安装等待应用目录或模型工单")
	ErrIACInstallClaimExpired = errors.New("IaC 节点安装工单已过截止时间")
)

type (
	Actor                = httpx.Actor
	releaseError         = httpx.ReleaseError
	portalInput          = httpx.PortalInput
	catalogScanner       = release.CatalogScanner
	releaseAgentIdentity = release.ReleaseAgentIdentity
	NodeEnrollmentInput  = nodeEnrollmentInput
	OriginalAgentAPI     = originalAgentAPI
	AgentTarget          = agentTarget
	SaltFileWork         = saltFileWork
	SaltOpWork           = saltOpWork
)

type catalogItems[T any] = release.CatalogItems[T]

type SaltState struct {
	Once    sync.Once
	Backend *salt.SaltBackend
}

type Service struct {
	DB                       *sql.DB
	RootDB                   *sql.DB
	Root                     *Service
	IAM                      *iam.Service
	Routes                   *httpx.RouteRegistry
	Release                  *release.Service
	SaltState                *SaltState
	LegacyAPIV1Prefix        string
	LegacyAgentPrefix        string
	EnrollmentAgentBinary    string
	CredentialKey            string
	FoundationSendFileRoute  string
	LegacyProject            func() string
	LegacyAppID              func() string
	OpenScopedDB             func(ctx context.Context, env string) (*sql.DB, error)
	RoleEnvironmentSQL       func(ctx context.Context, tx *sql.Tx, project string, fn func() error) error
	LegacyAccess             func(http.Handler) http.Handler
	RecordLegacyAudit        func(r *http.Request, action, target string)
	AuthorizeIACRoute        func(ctx context.Context, tx *sql.Tx, actor, route string) (bool, error)
	IsIACInstallProvision    func(id string) bool
	AuthorizeIACInstallClaim func(ctx context.Context, tx *sql.Tx, agent releaseAgentIdentity, workID string) (bool, bool, error)
	CheckBasicScriptRules    func(ctx context.Context, tx *sql.Tx, script string) error
}

func (s *Service) controlDB() *sql.DB {
	if s.RootDB != nil {
		return s.RootDB
	}
	return s.DB
}

func (s *Service) rootService() *Service {
	if s.Root != nil {
		return s.Root
	}
	if s.RootDB == nil || s.RootDB == s.DB {
		return s
	}
	cp := *s
	cp.DB = s.RootDB
	return &cp
}

func (s *Service) handleAPI(m *http.ServeMux, method, path string, h http.HandlerFunc) {
	httpx.HandleAPI(m, s.LegacyAPIV1Prefix, method, path, h)
}

func (s *Service) registerDeclared(m *http.ServeMux, spec httpx.RouteSpec, h http.HandlerFunc) {
	httpx.RegisterAPI(m, s.Routes, s.LegacyAPIV1Prefix, spec, h)
}

func (s *Service) handleAgentRoute(m *http.ServeMux, method, path string, h http.HandlerFunc) {
	httpx.HandleAgentRoute(m, s.LegacyAgentPrefix, method, path, h)
}

func (s *Service) registerEnvironmentAlias(m *http.ServeMux, method, suffix, perm string, h http.HandlerFunc) {
	httpx.RegisterEnvAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:     method,
		Pattern:    suffix,
		Permission: perm,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
	}, h)
}

func (s *Service) project(w http.ResponseWriter, r *http.Request, minRole string) (Actor, bool) {
	return s.IAM.Project(w, r, minRole)
}
func (s *Service) legacyProject() string { return s.LegacyProject() }
func (s *Service) legacyAppID() string   { return s.LegacyAppID() }
func (s *Service) releaseAgentTransaction(ctx context.Context, r *http.Request) (*sql.Tx, releaseAgentIdentity, error) {
	return s.Release.ReleaseAgentTransaction(ctx, r)
}
func (s *Service) roleEnvironmentSQL(ctx context.Context, tx *sql.Tx, project string, fn func() error) error {
	return s.RoleEnvironmentSQL(ctx, tx, project, fn)
}
func (s *Service) legacyAccess(h http.Handler) http.Handler {
	return s.LegacyAccess(h)
}
func (s *Service) recordLegacyAudit(r *http.Request, action, target string) {
	s.RecordLegacyAudit(r, action, target)
}
func (s *Service) authorizeIACRoute(ctx context.Context, tx *sql.Tx, actor, route string) (bool, error) {
	return s.AuthorizeIACRoute(ctx, tx, actor, route)
}
func (s *Service) isIACInstallProvision(id string) bool {
	return s.IsIACInstallProvision != nil && s.IsIACInstallProvision(id)
}
func (s *Service) checkBasicScriptRules(ctx context.Context, tx *sql.Tx, script string) error {
	if s.CheckBasicScriptRules == nil {
		return nil
	}
	return s.CheckBasicScriptRules(ctx, tx, script)
}

// Exported route registration and service methods.
func (s *Service) RegisterNodeEnrollment(m *http.ServeMux) { s.registerNodeEnrollment(m) }
func (s *Service) RegisterNodeProvision(m *http.ServeMux)  { s.registerNodeProvision(m) }
func (s *Service) RegisterNodeLifecycle(m *http.ServeMux)  { s.registerNodeLifecycle(m) }
func (s *Service) RegisterPeerProbeAPI(m *http.ServeMux)   { s.registerPeerProbeAPI(m) }
func (s *Service) RegisterOriginalAgentAPI(m *http.ServeMux) {
	s.registerOriginalAgentAPI(m)
}
func (s *Service) RecordReleaseAgentInventory(w http.ResponseWriter, r *http.Request) {
	s.recordReleaseAgentInventory(w, r)
}
func (s *Service) IssueLegacyNodeEnrollment(r *http.Request, name, address, environment string) (agentproto.EnrollRecord, error) {
	return s.issueLegacyNodeEnrollment(r, name, address, environment)
}
func (s *Service) QueueNodeProvisionTx(ctx context.Context, tx *sql.Tx, project, actor, key, nodeID, version, correlation string) (string, error) {
	return s.queueNodeProvisionTx(ctx, tx, project, actor, key, nodeID, version, correlation)
}
func (s *Service) QueueNodeAction(r *http.Request, action, hostname, address, nodeID string) (string, bool, error) {
	return s.queueNodeAction(r, action, hostname, address, nodeID)
}
func (s *Service) QueueCorrelatedNodeAction(r *http.Request, action, hostname, address, nodeID, correlationID string) (string, bool, error) {
	return s.queueCorrelatedNodeAction(r, action, hostname, address, nodeID, correlationID)
}
func (s *Service) QueueLegacyNodeAction(r *http.Request, action, hostname, address string) (string, bool, error) {
	return s.queueLegacyNodeAction(r, action, hostname, address)
}
func (s *Service) RegisteredSalt() *salt.SaltBackend { return s.registeredSalt() }
func (s *Service) WithSaltFileTables(ctx context.Context, tx *sql.Tx, action func(control string) error) error {
	return s.withSaltFileTables(ctx, tx, action)
}
func (s *Service) ProcessSaltFiles(ctx context.Context) (bool, error) {
	return s.processSaltFileJob(ctx)
}
func (s *Service) ProcessOriginalSaltOps(ctx context.Context) (bool, error) {
	return s.processOriginalSaltOp(ctx)
}
func (s *Service) NewOriginalAgentAPI() OriginalAgentAPI {
	return originalAgentAPI{server: s, salt: s.registeredSalt()}
}

func NodeLifecycleInFlight(ctx context.Context, tx *sql.Tx, nodeID string) (bool, error) {
	return nodeLifecycleInFlight(ctx, tx, nodeID)
}
func NodeProvisionInFlight(ctx context.Context, tx *sql.Tx, nodeID string) (bool, error) {
	return nodeProvisionInFlight(ctx, tx, nodeID)
}
func LookupOriginalAgent(r *http.Request, tx *sql.Tx, project, target string) (AgentTarget, error) {
	return lookupOriginalAgent(r, tx, project, target)
}
func ResolveOriginalAgent(r *http.Request, tx *sql.Tx, project, target string) (AgentTarget, error) {
	return resolveOriginalAgent(r, tx, project, target)
}
func OriginalSaltFileSchema() string { return saltFileSchema }

// Package-local shims to shared foundation packages.
func writeJSON(w http.ResponseWriter, code int, v any)          { httpx.WriteJSON(w, code, v) }
func fail(w http.ResponseWriter, code int, msg string)          { httpx.Fail(w, code, msg) }
func internalError(w http.ResponseWriter, err error)            { httpx.InternalError(w, err) }
func decode(w http.ResponseWriter, r *http.Request, v any) bool { return httpx.Decode(w, r, v) }
func decodeLimit(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	return httpx.DecodeLimit(w, r, v, limit)
}
func readLimit(w http.ResponseWriter, r *http.Request, def, max int) (int, bool) {
	return httpx.ReadLimit(w, r, def, max)
}
func respondReleaseError(w http.ResponseWriter, err error) { httpx.RespondReleaseError(w, err) }
func changeHTTP(w http.ResponseWriter, err error)          { httpx.ChangeHTTP(w, err) }
func changeBad(msg string) error                           { return httpx.ChangeBad(msg) }
func releaseConflict(msg string) error                     { return httpx.ReleaseConflict(msg) }
func validReleaseText(v string, limit int) bool            { return release.ValidReleaseText(v, limit) }
func validReleaseEnvironment(v string) bool                { return release.ValidReleaseEnvironment(v) }
func releaseHash(b []byte) string                          { return release.ReleaseHash(b) }
func releaseRequestKey(r *http.Request) (string, error)    { return release.ReleaseRequestKey(r) }
func releaseConflictIfMissing(err error, msg string) error {
	return release.ReleaseConflictIfMissing(err, msg)
}
func randomReleaseLease() (string, error)          { return release.RandomReleaseLease() }
func agentHeader(r *http.Request) (string, string) { return release.AgentHeader(r) }
func recoverReleaseTasks(ctx context.Context, tx *sql.Tx, project, node string) error {
	return release.RecoverReleaseTasks(ctx, tx, project, node)
}
func touchReleaseAgent(ctx context.Context, tx *sql.Tx, agent releaseAgentIdentity) error {
	return release.TouchReleaseAgent(ctx, tx, agent)
}
func catalogConflict(err error) bool { return release.CatalogConflict(err) }
func uid() string                    { return store.UID() }
func tokenDigest(raw string) string  { return store.TokenDigest(raw) }
func lockReleaseProject(ctx context.Context, tx *sql.Tx, project string) error {
	return store.LockReleaseProject(ctx, tx, project)
}
func withEnvironmentTables(ctx context.Context, tx *sql.Tx, namespace string, action func() error) error {
	return store.WithEnvironmentTables(ctx, tx, namespace, action)
}
func authorizeChange(ctx context.Context, tx *sql.Tx, project, id, requested string) error {
	return release.AuthorizeChange(ctx, tx, project, id, requested)
}
func audit(ctx context.Context, tx *sql.Tx, project, actor, action, target string) error {
	return auditpkg.Record(ctx, tx, project, actor, action, target)
}
func lockLocalSession(r *http.Request, tx *sql.Tx, actorID string, write bool) (string, bool, error) {
	return iam.LockLocalSession(r, tx, actorID, write)
}
func riskProjectSession(r *http.Request, tx *sql.Tx, actor, project, minRole string) (string, error) {
	return approval.RiskProjectSession(r, tx, iam.LockLocalSession, actor, project, minRole)
}
func checkOperationRisk(r *http.Request, tx *sql.Tx, actor, project, operation, resource string) error {
	return approval.CheckOperationRisk(r, tx, actor, project, operation, resource)
}
func consumeOperationRisk(r *http.Request, tx *sql.Tx, actor, project, operation, resource string) (string, error) {
	return approval.ConsumeOperationRisk(r, tx, actor, project, operation, resource)
}
func portalText(in portalInput, key string) string { return httpx.PortalText(in, key) }
func readPortalInput(w http.ResponseWriter, r *http.Request) (portalInput, bool) {
	return httpx.ReadPortalInput(w, r)
}
func portalBusinessResponse(w http.ResponseWriter, payload any, err error) {
	httpx.PortalBusinessResponse(w, payload, err)
}
