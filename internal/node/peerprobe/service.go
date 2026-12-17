package peerprobe

import (
	"database/sql"
	"net/http"

	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/release"
)

const (
	PermitPath = peerProbePermitPath
	StatusPath = peerProbeStatusPath
)

type Service struct {
	DB                *sql.DB
	RootDB            *sql.DB
	IAM               *iam.Service
	Routes            *httpx.RouteRegistry
	Release           *release.Service
	LegacyAPIV1Prefix string
	LegacyAgentPrefix string
}

func (s *Service) controlDB() *sql.DB {
	if s.RootDB != nil {
		return s.RootDB
	}
	return s.DB
}

func (s *Service) registerEnvironmentAlias(m *http.ServeMux, method, suffix, perm, summary string, h http.HandlerFunc) {
	httpx.RegisterEnvAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:     method,
		Pattern:    suffix,
		Permission: perm,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
		Tag:        "node",
		Summary:    summary,
	}, h)
}

func (s *Service) handleAgentRoute(m *http.ServeMux, method, path string, h http.HandlerFunc) {
	httpx.HandleAgentRoute(m, s.LegacyAgentPrefix, method, path, h)
}
