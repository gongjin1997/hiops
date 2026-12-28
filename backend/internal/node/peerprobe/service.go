package peerprobe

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
}

func (s *Service) handleAgentRoute(m *http.ServeMux, method, path string, h http.HandlerFunc) {
	httpx.HandleAgentRoute(m, method, path, h)
}
