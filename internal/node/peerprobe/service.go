package peerprobe

import (
	"context"
	"database/sql"
	"net/http"

	"hiops/internal/approval"
	auditpkg "hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/release"
	"hiops/internal/store"
)

const (
	PermitPath = peerProbePermitPath
	StatusPath = peerProbeStatusPath
)

type (
	Actor        = httpx.Actor
	releaseError = httpx.ReleaseError
	portalInput  = httpx.PortalInput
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

func (s *Service) registerEnvironmentAlias(m *http.ServeMux, method, suffix, perm string, h http.HandlerFunc) {
	httpx.RegisterEnvAPI(m, s.Routes, s.LegacyAPIV1Prefix, httpx.RouteSpec{
		Method:     method,
		Pattern:    suffix,
		Permission: perm,
		Scope:      httpx.ScopeEnvironment,
		EnvParam:   "project",
	}, h)
}

func (s *Service) handleAgentRoute(m *http.ServeMux, method, path string, h http.HandlerFunc) {
	httpx.HandleAgentRoute(m, s.LegacyAgentPrefix, method, path, h)
}

func (s *Service) project(w http.ResponseWriter, r *http.Request, minRole string) (Actor, bool) {
	return s.IAM.Project(w, r, minRole)
}

func (s *Service) releaseAgentTransaction(ctx context.Context, r *http.Request) (*sql.Tx, release.ReleaseAgentIdentity, error) {
	return s.Release.ReleaseAgentTransaction(ctx, r)
}

func (s *Service) RegisterAPI(m *http.ServeMux) { s.registerPeerProbeAPI(m) }

func writeJSON(w http.ResponseWriter, code int, v any)          { httpx.WriteJSON(w, code, v) }
func fail(w http.ResponseWriter, code int, msg string)          { httpx.Fail(w, code, msg) }
func internalError(w http.ResponseWriter, err error)            { httpx.InternalError(w, err) }
func decode(w http.ResponseWriter, r *http.Request, v any) bool { return httpx.Decode(w, r, v) }
func respondReleaseError(w http.ResponseWriter, err error)      { httpx.RespondReleaseError(w, err) }
func changeHTTP(w http.ResponseWriter, err error)               { httpx.ChangeHTTP(w, err) }
func releaseHash(b []byte) string                               { return release.ReleaseHash(b) }
func randomReleaseLease() (string, error)                       { return release.RandomReleaseLease() }
func uid() string                                               { return store.UID() }
func lockReleaseProject(ctx context.Context, tx *sql.Tx, project string) error {
	return store.LockReleaseProject(ctx, tx, project)
}
func audit(ctx context.Context, tx *sql.Tx, project, actor, action, target string) error {
	return auditpkg.Record(ctx, tx, project, actor, action, target)
}
func riskProjectSession(r *http.Request, tx *sql.Tx, actor, project, minRole string) (string, error) {
	return approval.RiskProjectSession(r, tx, iam.LockLocalSession, actor, project, minRole)
}
