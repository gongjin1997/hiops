package enroll

import (
	"database/sql"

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
