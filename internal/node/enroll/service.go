package enroll

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"hiops/internal/approval"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/release"
)

const (
	NodeEnrollmentSchema    = nodeEnrollmentSchema
	EnrollmentPath          = enrollmentPath
	NodeProvisionPath       = nodeProvisionPath
	ValidProvisionTarget    = validProvisionTarget
	ProvisionInFlightClause = provisionInFlight
)

var (
	ErrIACInstallClaimBusy    = errors.New("IaC 节点安装等待应用目录或模型工单")
	ErrIACInstallClaimExpired = errors.New("IaC 节点安装工单已过截止时间")
)

type NodeEnrollmentInput = nodeEnrollmentInput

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

func (s *Service) isIACInstallProvision(id string) bool {
	return s.IsIACInstallProvision != nil && s.IsIACInstallProvision(id)
}

func riskProjectSession(r *http.Request, tx *sql.Tx, actor, project, minRole string) (string, error) {
	return approval.RiskProjectSession(r, tx, iam.LockLocalSession, actor, project, minRole)
}
