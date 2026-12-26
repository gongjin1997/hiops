package node

import (
	"context"
	"database/sql"
	"net/http"

	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/node/enroll"
	"hiops/internal/node/peerprobe"
	"hiops/internal/release"
)

const (
	NodeLifecycleSchema = nodeLifecycleSchema
	OriginalFileCommand = originalFileCommand
	OriginalConnection  = originalConnection
)

type Service struct {
	DB      *sql.DB
	RootDB  *sql.DB
	Root    *Service
	IAM     *iam.Service
	Routes  *httpx.RouteRegistry
	Release *release.Service

	EnrollmentAgentBinary string
	LegacyProject         func() string
	LegacyAppID           func() string
	OpenScopedDB          func(ctx context.Context, env string) (*sql.DB, error)

	RecordLegacyAudit        func(r *http.Request, action, target string)
	IsIACInstallProvision    func(id string) bool
	AuthorizeIACInstallClaim func(ctx context.Context, tx *sql.Tx, agent release.ReleaseAgentIdentity, workID string) (bool, bool, error)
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
		DB:      s.DB,
		RootDB:  s.controlDB(),
		IAM:     s.IAM,
		Routes:  s.Routes,
		Release: s.Release,
	}
}

func (s *Service) enrollService() *enroll.Service {
	var rootEnroll *enroll.Service
	if s.Root != nil {
		rootEnroll = s.Root.enrollService()
	}
	return &enroll.Service{
		DB:      s.DB,
		RootDB:  s.controlDB(),
		Root:    rootEnroll,
		IAM:     s.IAM,
		Routes:  s.Routes,
		Release: s.Release,

		EnrollmentAgentBinary:    s.EnrollmentAgentBinary,
		LegacyProject:            s.LegacyProject,
		LegacyAppID:              s.LegacyAppID,
		OpenScopedDB:             s.OpenScopedDB,
		IsIACInstallProvision:    s.IsIACInstallProvision,
		AuthorizeIACInstallClaim: s.AuthorizeIACInstallClaim,
	}
}

func (s *Service) handleAgentRoute(m *http.ServeMux, method, path string, h http.HandlerFunc) {
	httpx.HandleAgentRoute(m, method, path, h)
}

func (s *Service) registerEnvironmentAlias(m *http.ServeMux, method, suffix, perm, summary string, req any, h http.HandlerFunc) {
	httpx.RegisterEnvAPI(m, s.Routes, httpx.RouteSpec{
		Method:     method,
		Pattern:    suffix,
		Permission: perm,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Tag:        "node",
		Summary:    summary,
		Request:    req,
	}, h)
}

func (s *Service) RegisterNodeEnrollment(m *http.ServeMux) { s.enrollService().RegisterEnrollment(m) }
func (s *Service) RegisterNodeProvision(m *http.ServeMux)  { s.enrollService().RegisterProvision(m) }
func (s *Service) RegisterPeerProbeAPI(m *http.ServeMux)   { s.peerProbeService().RegisterAPI(m) }

func (s *Service) QueueNodeProvisionTx(ctx context.Context, tx *sql.Tx, project, actor, key, nodeID, version, correlation string) (string, error) {
	return s.enrollService().QueueProvisionTx(ctx, tx, project, actor, key, nodeID, version, correlation)
}
