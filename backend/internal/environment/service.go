package environment

import (
	"database/sql"

	"hiops/internal/httpx"
	"hiops/internal/iam"
)

type Service struct {
	DB            *sql.DB
	IAM           *iam.Service
	Routes        *httpx.RouteRegistry
	CredentialKey string
}
