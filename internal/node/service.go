package node

import (
	"context"
	"database/sql"
	"net/http"

	"hiops/internal/agentproto"
	"hiops/internal/approval"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/node/enroll"
	"hiops/internal/node/peerprobe"
	"hiops/internal/node/salt"
	"hiops/internal/node/saltjob"
	"hiops/internal/release"
	"hiops/internal/scheduler"
)

const (
	NodeLifecycleSchema = nodeLifecycleSchema
	OriginalFileCommand = originalFileCommand
	OriginalConnection  = originalConnection
)

type OriginalAgentAPI = originalAgentAPI

type Service struct {
	DB                       *sql.DB
	RootDB                   *sql.DB
	Root                     *Service
	IAM                      *iam.Service
	Routes                   *httpx.RouteRegistry
	Release                  *release.Service
	SaltState                *saltjob.SaltState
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
	AuthorizeIACInstallClaim func(ctx context.Context, tx *sql.Tx, agent release.ReleaseAgentIdentity, workID string) (bool, bool, error)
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

func (s *Service) RegisterNodeEnrollment(m *http.ServeMux) { s.enrollService().RegisterEnrollment(m) }
func (s *Service) RegisterNodeProvision(m *http.ServeMux)  { s.enrollService().RegisterProvision(m) }
func (s *Service) RegisterPeerProbeAPI(m *http.ServeMux)   { s.peerProbeService().RegisterAPI(m) }
func (s *Service) IssueLegacyNodeEnrollment(r *http.Request, name, address, environment string) (agentproto.EnrollRecord, error) {
	return s.enrollService().IssueLegacyEnrollment(r, name, address, environment)
}
func (s *Service) QueueNodeProvisionTx(ctx context.Context, tx *sql.Tx, project, actor, key, nodeID, version, correlation string) (string, error) {
	return s.enrollService().QueueProvisionTx(ctx, tx, project, actor, key, nodeID, version, correlation)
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

func riskProjectSession(r *http.Request, tx *sql.Tx, actor, project, minRole string) (string, error) {
	return approval.RiskProjectSession(r, tx, iam.LockLocalSession, actor, project, minRole)
}
