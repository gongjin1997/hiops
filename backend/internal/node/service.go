package node

import (
	"database/sql"
	"net/http"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/release"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/node/enroll"
	"hiops/internal/node/peerprobe"
)

type Service struct {
	DB      *sql.DB
	IAM     *iam.Service
	Routes  *httpx.RouteRegistry
	Release *release.Service

	EnrollmentAgentBinary string
}

// 登记与维护共用同一组服务。资产上报直接交给节点模块。
func (s *Service) RegisterRoutes(m *http.ServeMux) {
	registration := enroll.Service{DB: s.DB, IAM: s.IAM, Routes: s.Routes, Release: s.Release, EnrollmentAgentBinary: s.EnrollmentAgentBinary}
	registration.RegisterEnrollment(m)
	httpx.HandleAgentRoute(m, "POST", agentproto.InventoryPath, s.recordInventory)
	s.registerNodeLifecycle(m)
	probes := peerprobe.Service{DB: s.DB, IAM: s.IAM, Routes: s.Routes, Release: s.Release}
	probes.RegisterAPI(m)
	registration.RegisterProvision(m)
}
