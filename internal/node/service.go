package node

import (
	"context"
	"database/sql"
	"net/http"

	"hiops/internal/agentproto"
	"hiops/internal/approval"
	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/node/enroll"
	"hiops/internal/node/peerprobe"
	"hiops/internal/node/salt"
	"hiops/internal/node/saltjob"
	"hiops/internal/release"
	"hiops/internal/scheduler"
	"hiops/internal/store"
)

const (
	NodeEnrollmentSchema   = enroll.NodeEnrollmentSchema
	NodeAgentInstallSchema = enroll.NodeAgentInstallSchema
	NodePeerProbeSchema    = peerprobe.NodePeerProbeSchema
	NodeLifecycleSchema    = nodeLifecycleSchema
	EnrollmentPath         = enroll.EnrollmentPath
	NodeProvisionPath      = enroll.NodeProvisionPath
	PeerProbePermitPath    = peerprobe.PermitPath
	PeerProbeStatusPath    = peerprobe.StatusPath
	OriginalSaltAPI        = saltjob.OriginalSaltAPI
	OriginalFileCommand    = originalFileCommand
	OriginalConnection     = originalConnection
	SaltFileSchema         = saltjob.SaltFileSchema
	activeLocalAccount     = iam.ActiveLocalAccount
	provisionInFlight      = enroll.ProvisionInFlightClause
)

var (
	applicationSlug           = release.ApplicationSlug
	ErrIACInstallClaimBusy    = enroll.ErrIACInstallClaimBusy
	ErrIACInstallClaimExpired = enroll.ErrIACInstallClaimExpired
)

type (
	Actor                = httpx.Actor
	releaseError         = httpx.ReleaseError
	portalInput          = httpx.PortalInput
	catalogScanner       = release.CatalogScanner
	releaseAgentIdentity = release.ReleaseAgentIdentity
	NodeEnrollmentInput  = enroll.NodeEnrollmentInput
	OriginalAgentAPI     = originalAgentAPI
	AgentTarget          = saltjob.AgentTarget
	SaltFileWork         = saltjob.SaltFileWork
	SaltOpWork           = saltjob.SaltOpWork
	SaltState            = saltjob.SaltState
)

type catalogItems[T any] = release.CatalogItems[T]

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

func (s *Service) peerProbeService() *peerprobe.Service {
	return &peerprobe.Service{
		DB:                s.DB,
		RootDB:            s.controlDB(),
		IAM:               s.IAM,
		Routes:            s.Routes,
		Release:           s.Release,
		LegacyAPIV1Prefix: s.LegacyAPIV1Prefix,
		LegacyAgentPrefix: s.LegacyAgentPrefix,
	}
}

func (s *Service) enrollService() *enroll.Service {
	var rootEnroll *enroll.Service
	if s.Root != nil {
		rootEnroll = s.Root.enrollService()
	}
	return &enroll.Service{
		DB:                       s.DB,
		RootDB:                   s.controlDB(),
		Root:                     rootEnroll,
		IAM:                      s.IAM,
		Routes:                   s.Routes,
		Release:                  s.Release,
		LegacyAPIV1Prefix:        s.LegacyAPIV1Prefix,
		LegacyAgentPrefix:        s.LegacyAgentPrefix,
		EnrollmentAgentBinary:    s.EnrollmentAgentBinary,
		LegacyProject:            s.LegacyProject,
		LegacyAppID:              s.LegacyAppID,
		OpenScopedDB:             s.OpenScopedDB,
		IsIACInstallProvision:    s.IsIACInstallProvision,
		AuthorizeIACInstallClaim: s.AuthorizeIACInstallClaim,
	}
}

func (s *Service) saltJobService() *saltjob.Service {
	return &saltjob.Service{
		DB:                      s.DB,
		RootDB:                  s.controlDB(),
		SaltState:               s.SaltState,
		CredentialKey:           s.CredentialKey,
		FoundationSendFileRoute: s.FoundationSendFileRoute,
		LegacyProject:           s.LegacyProject,
		LegacyAppID:             s.LegacyAppID,
		RoleEnvironmentSQL:      s.RoleEnvironmentSQL,
		RecordLegacyAudit:       s.RecordLegacyAudit,
		AuthorizeIACRoute:       s.AuthorizeIACRoute,
		CheckBasicScriptRules:   s.CheckBasicScriptRules,
	}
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
func (s *Service) legacyAccess(h http.Handler) http.Handler {
	return s.LegacyAccess(h)
}
func (s *Service) recordLegacyAudit(r *http.Request, action, target string) {
	s.RecordLegacyAudit(r, action, target)
}

// Exported route registration and service methods.
func (s *Service) RegisterNodeEnrollment(m *http.ServeMux) { s.enrollService().RegisterEnrollment(m) }
func (s *Service) RegisterNodeProvision(m *http.ServeMux)  { s.enrollService().RegisterProvision(m) }
func (s *Service) RegisterNodeLifecycle(m *http.ServeMux)  { s.registerNodeLifecycle(m) }
func (s *Service) RegisterPeerProbeAPI(m *http.ServeMux)   { s.peerProbeService().RegisterAPI(m) }
func (s *Service) RegisterOriginalAgentAPI(m *http.ServeMux) {
	s.registerOriginalAgentAPI(m)
}
func (s *Service) RecordReleaseAgentInventory(w http.ResponseWriter, r *http.Request) {
	s.recordReleaseAgentInventory(w, r)
}
func (s *Service) IssueLegacyNodeEnrollment(r *http.Request, name, address, environment string) (agentproto.EnrollRecord, error) {
	return s.enrollService().IssueLegacyEnrollment(r, name, address, environment)
}
func (s *Service) QueueNodeProvisionTx(ctx context.Context, tx *sql.Tx, project, actor, key, nodeID, version, correlation string) (string, error) {
	return s.enrollService().QueueProvisionTx(ctx, tx, project, actor, key, nodeID, version, correlation)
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
func (s *Service) RegisteredSalt() *salt.SaltBackend { return s.saltJobService().RegisteredSalt() }
func (s *Service) WithSaltFileTables(ctx context.Context, tx *sql.Tx, action func(control string) error) error {
	return s.saltJobService().WithSaltFileTables(ctx, tx, action)
}
func (s *Service) ProcessSaltFiles(ctx context.Context) (bool, error) {
	return s.saltJobService().ProcessSaltFiles(ctx)
}
func (s *Service) ProcessOriginalSaltOps(ctx context.Context) (bool, error) {
	return s.saltJobService().ProcessOriginalSaltOps(ctx)
}
func (s *Service) RunSaltRemoteCopyTask(ctx context.Context, task *scheduler.Task) error {
	return s.saltJobService().RunSaltRemoteCopyTask(ctx, task)
}
func (s *Service) NewOriginalAgentAPI() OriginalAgentAPI {
	return originalAgentAPI{server: s, API: s.saltJobService().NewAPI()}
}

func NodeLifecycleInFlight(ctx context.Context, tx *sql.Tx, nodeID string) (bool, error) {
	return nodeLifecycleInFlight(ctx, tx, nodeID)
}
func NodeProvisionInFlight(ctx context.Context, tx *sql.Tx, nodeID string) (bool, error) {
	return enroll.ProvisionInFlight(ctx, tx, nodeID)
}
func LookupOriginalAgent(r *http.Request, tx *sql.Tx, project, target string) (AgentTarget, error) {
	return saltjob.LookupOriginalAgent(r, tx, project, target)
}
func ResolveOriginalAgent(r *http.Request, tx *sql.Tx, project, target string) (AgentTarget, error) {
	return saltjob.ResolveOriginalAgent(r, tx, project, target)
}
func OriginalSaltFileSchema() string { return saltjob.SaltFileSchema }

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
func releaseHash(b []byte) string                          { return release.ReleaseHash(b) }
func releaseRequestKey(r *http.Request) (string, error)    { return release.ReleaseRequestKey(r) }
func releaseConflictIfMissing(err error, msg string) error {
	return release.ReleaseConflictIfMissing(err, msg)
}
func randomReleaseLease() (string, error) { return release.RandomReleaseLease() }
func recoverReleaseTasks(ctx context.Context, tx *sql.Tx, project, node string) error {
	return release.RecoverReleaseTasks(ctx, tx, project, node)
}
func touchReleaseAgent(ctx context.Context, tx *sql.Tx, agent releaseAgentIdentity) error {
	return release.TouchReleaseAgent(ctx, tx, agent)
}
func uid() string { return store.UID() }
func lockReleaseProject(ctx context.Context, tx *sql.Tx, project string) error {
	return store.LockReleaseProject(ctx, tx, project)
}
func audit(ctx context.Context, tx *sql.Tx, project, actor, action, target string) error {
	return auditpkg.Record(ctx, tx, project, actor, action, target)
}
func riskProjectSession(r *http.Request, tx *sql.Tx, actor, project, minRole string) (string, error) {
	return approval.RiskProjectSession(r, tx, iam.LockLocalSession, actor, project, minRole)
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
func portalText(in portalInput, key string) string { return httpx.PortalText(in, key) }
func readPortalInput(w http.ResponseWriter, r *http.Request) (portalInput, bool) {
	return httpx.ReadPortalInput(w, r)
}
func portalBusinessResponse(w http.ResponseWriter, payload any, err error) {
	httpx.PortalBusinessResponse(w, payload, err)
}
