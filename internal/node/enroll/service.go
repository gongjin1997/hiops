package enroll

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"hiops/internal/agentproto"
	"hiops/internal/approval"
	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/release"
	"hiops/internal/store"
)

const (
	NodeEnrollmentSchema    = nodeEnrollmentSchema
	EnrollmentPath          = enrollmentPath
	NodeProvisionPath       = nodeProvisionPath
	ValidProvisionTarget    = validProvisionTarget
	ProvisionInFlightClause = provisionInFlight

	activeLocalAccount = iam.ActiveLocalAccount
)

var (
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
)

type catalogItems[T any] = release.CatalogItems[T]

type Service struct {
	DB                       *sql.DB
	RootDB                   *sql.DB
	Root                     *Service
	IAM                      *iam.Service
	Routes                   *httpx.RouteRegistry
	Release                  *release.Service
	LegacyAPIV1Prefix        string
	LegacyAgentPrefix        string
	EnrollmentAgentBinary    string
	LegacyProject            func() string
	LegacyAppID              func() string
	OpenScopedDB             func(ctx context.Context, env string) (*sql.DB, error)
	IsIACInstallProvision    func(id string) bool
	AuthorizeIACInstallClaim func(ctx context.Context, tx *sql.Tx, agent releaseAgentIdentity, workID string) (bool, bool, error)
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
func (s *Service) isIACInstallProvision(id string) bool {
	return s.IsIACInstallProvision != nil && s.IsIACInstallProvision(id)
}

// Exported API
func (s *Service) RegisterEnrollment(m *http.ServeMux) { s.registerNodeEnrollment(m) }
func (s *Service) RegisterProvision(m *http.ServeMux)  { s.registerNodeProvision(m) }
func (s *Service) IssueLegacyEnrollment(r *http.Request, name, address, environment string) (agentproto.EnrollRecord, error) {
	return s.issueLegacyNodeEnrollment(r, name, address, environment)
}
func (s *Service) QueueProvisionTx(ctx context.Context, tx *sql.Tx, project, actor, key, nodeID, version, correlation string) (string, error) {
	return s.queueNodeProvisionTx(ctx, tx, project, actor, key, nodeID, version, correlation)
}
func (s *Service) QueueAgentProvisionByHost(r *http.Request, action, version, hostname, address string) (string, bool, error) {
	return s.queueAgentProvisionByHost(r, action, version, hostname, address)
}
func ProvisionInFlight(ctx context.Context, tx *sql.Tx, nodeID string) (bool, error) {
	return nodeProvisionInFlight(ctx, tx, nodeID)
}

// Package-local shims
func writeJSON(w http.ResponseWriter, code int, v any)          { httpx.WriteJSON(w, code, v) }
func fail(w http.ResponseWriter, code int, msg string)          { httpx.Fail(w, code, msg) }
func internalError(w http.ResponseWriter, err error)            { httpx.InternalError(w, err) }
func decode(w http.ResponseWriter, r *http.Request, v any) bool { return httpx.Decode(w, r, v) }
func decodeLimit(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	return httpx.DecodeLimit(w, r, v, limit)
}
func respondReleaseError(w http.ResponseWriter, err error) { httpx.RespondReleaseError(w, err) }
func changeHTTP(w http.ResponseWriter, err error)          { httpx.ChangeHTTP(w, err) }
func validReleaseText(v string, limit int) bool            { return release.ValidReleaseText(v, limit) }
func validReleaseEnvironment(v string) bool                { return release.ValidReleaseEnvironment(v) }
func releaseHash(b []byte) string                          { return release.ReleaseHash(b) }
func randomReleaseLease() (string, error)                  { return release.RandomReleaseLease() }
func agentHeader(r *http.Request) (string, string)         { return release.AgentHeader(r) }
func catalogConflict(err error) bool                       { return release.CatalogConflict(err) }
func authorizeChange(ctx context.Context, tx *sql.Tx, project, id, requested string) error {
	return release.AuthorizeChange(ctx, tx, project, id, requested)
}
func uid() string                   { return store.UID() }
func tokenDigest(raw string) string { return store.TokenDigest(raw) }
func lockReleaseProject(ctx context.Context, tx *sql.Tx, project string) error {
	return store.LockReleaseProject(ctx, tx, project)
}
func withEnvironmentTables(ctx context.Context, tx *sql.Tx, namespace string, action func() error) error {
	return store.WithEnvironmentTables(ctx, tx, namespace, action)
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
