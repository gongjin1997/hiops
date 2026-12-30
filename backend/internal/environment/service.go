package environment

import (
	"context"
	"database/sql"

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
}
