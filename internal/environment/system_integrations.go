package environment

import (
	"context"
	"database/sql"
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
	// CredentialKeyReady 表示服务是否具备保存密码和令牌的凭据加密密钥。
	CredentialKeyReady bool `json:"credentialKeyReady"`
}

// IntegrationState 只有状态，不带地址、凭据和测试原文。
type IntegrationState struct {
	Status string `json:"status"`
}

// readSystemIntegrationsStatus 只读取平台级设置。环境自己的连接在对应环境查看。
func (s *Service) readSystemIntegrationsStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Actor(w, r); !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	db := s.controlDB()
	states, err := platformConnectionStates(ctx, db)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	notify, tested, err := notification.IntegrationState(ctx, db)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	status, _ := computeIntegrationStatus(notify, notify, tested)
	states["notify"] = IntegrationState{Status: status}
	httpx.WriteJSON(w, http.StatusOK, IntegrationStates{Integrations: states, CredentialKeyReady: s.credentialKey() != ""})
}

// Query the three platform settings together. Empty and disabled settings
// must not inherit the result of a previous successful probe. No credential,
// remote address from a different scope or probe message belongs in this view.
func platformConnectionStates(ctx context.Context, db *sql.DB) (map[string]IntegrationState, error) {
	rows, err := db.QueryContext(ctx, `SELECT k.section,k.kind,
 COALESCE(i.enabled,false),COALESCE(i.config,'{}'::jsonb),COALESCE(i.last_test_status,'untested'),
 EXISTS(SELECT 1 FROM iam_sso_providers WHERE enabled)
 FROM (VALUES ('storage',$2::text),('registry',$3::text),('upstreams',$4::text)) k(section,kind)
 LEFT JOIN env_integrations i ON i.scope=$1 AND i.kind=k.kind`,
		IntegrationScopePlatform, IntegrationKindObjectStore, IntegrationKindOCIRegistry, IntegrationKindUpstreamDefaults)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	states := make(map[string]IntegrationState, 5)
	var sso bool
	for rows.Next() {
		var section, kind, last string
		var enabled bool
		var config []byte
		if err := rows.Scan(&section, &kind, &enabled, &config, &last, &sso); err != nil {
			return nil, err
		}
		status, _ := computeIntegrationStatus(enabled && integrationConfigNonEmpty(kind, config), enabled, last)
		states[section] = IntegrationState{Status: status}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	status, _ := computeIntegrationStatus(sso, sso, "untested")
	states["sso"] = IntegrationState{Status: status}
	return states, nil
}
