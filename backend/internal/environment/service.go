package environment

import (
	"context"
	"database/sql"
	"net/http"

	"hiops/internal/httpx"
	"hiops/internal/iam"
)

type Service struct {
	DB            *sql.DB
	IAM           *iam.Service
	Routes        *httpx.RouteRegistry
	CredentialKey string
	// OpenEnvDB returns the pool on the tables of one environment.
	OpenEnvDB func(ctx context.Context, env string) (*sql.DB, error)
	// OnCreated runs in the transaction that creates an environment, after its
	// tables.
	OnCreated func(ctx context.Context, tx *sql.Tx, envID string) error
}

func (s *Service) registerDeclared(m *http.ServeMux, spec httpx.RouteSpec, h http.HandlerFunc) {
	httpx.RegisterAPI(m, s.Routes, spec, h)
}
