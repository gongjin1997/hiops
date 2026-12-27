package environment

import (
	"net/http"

	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/notification"
)

func (s *Service) registerSystemIntegrations(m *http.ServeMux) {
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/system/integrations/status", Response: IntegrationStates{}, Permission: perm.PermSystemIntegrationRead, Scope: httpx.ScopePlatform, Summary: "查询集成配置各分区的状态"}, s.readSystemIntegrationsStatus)
	s.registerIntegrationCRUD(m)
	s.registerSystemSettings(m)
}

// IntegrationStates 是集成配置左栏的状态，键是分区。安全策略、运行与保留没有外部连接，不在里面。
type IntegrationStates struct {
	Integrations map[string]IntegrationState `json:"integrations"`
	// CredentialKeyReady 是启动时有没有给凭据加密密钥；没给就存不了密码和令牌。
	CredentialKeyReady bool `json:"credentialKeyReady"`
}

// IntegrationState 只有状态，不带地址、凭据和测试原文。
type IntegrationState struct {
	Status string `json:"status"`
}

// readSystemIntegrationsStatus 只看平台级的设置；各环境自己的连接在环境里看。
func (s *Service) readSystemIntegrationsStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Actor(w, r); !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	states := map[string]IntegrationState{}
	for section, kind := range map[string]string{
		"storage":   IntegrationKindObjectStore,
		"registry":  IntegrationKindOCIRegistry,
		"upstreams": IntegrationKindUpstreamDefaults,
	} {
		row, found, err := loadIntegrationRow(ctx, s.DB, IntegrationScopePlatform, kind)
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
		states[section] = IntegrationState{rowToIntegrationView(IntegrationScopePlatform, kind, "platform", row, found).Status}
	}
	var sso bool
	if err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM iam_sso_providers WHERE enabled)`).Scan(&sso); err != nil {
		httpx.InternalError(w, err)
		return
	}
	status, _ := computeIntegrationStatus(sso, sso, "untested")
	states["sso"] = IntegrationState{status}
	notify, tested, err := notification.IntegrationState(ctx, s.controlDB())
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	status, _ = computeIntegrationStatus(notify, notify, tested)
	states["notify"] = IntegrationState{status}
	httpx.WriteJSON(w, http.StatusOK, IntegrationStates{Integrations: states, CredentialKeyReady: s.credentialKey() != ""})
}
