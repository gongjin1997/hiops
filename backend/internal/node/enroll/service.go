package enroll

import (
	"database/sql"
	"net/http"

	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/release"
)

type Service struct {
	DB      *sql.DB
	IAM     *iam.Service
	Routes  *httpx.RouteRegistry
	Release *release.Service

	EnrollmentAgentBinary string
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
		Tag:        "node",
		Summary:    summary,
		Request:    req,
	}, h)
}
