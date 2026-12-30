package enroll

import (
	"database/sql"

	"hiops/internal/deploy/release"
	"hiops/internal/httpx"
	"hiops/internal/iam"
)

type Service struct {
	DB      *sql.DB
	IAM     *iam.Service
	Routes  *httpx.RouteRegistry
	Release *release.Service

	EnrollmentAgentBinary string
}
