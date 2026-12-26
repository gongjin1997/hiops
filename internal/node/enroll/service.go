package enroll

import (
	"context"
	"database/sql"
	"net/http"

	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/release"
)

const (
	NodeEnrollmentSchema = nodeEnrollmentSchema
	EnrollmentPath       = enrollmentPath
	NodeProvisionPath    = nodeProvisionPath

	ProvisionInFlightClause = provisionInFlight
)

type NodeEnrollmentInput = NodeEnrollmentRequest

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
}

func (s *Service) controlDB() *sql.DB {
	if s.RootDB != nil {
		return s.RootDB
	}
	return s.DB
}

func (s *Service) registerDeclared(m *http.ServeMux, spec httpx.RouteSpec, h http.HandlerFunc) {
	httpx.RegisterAPI(m, s.Routes, spec, h)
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
