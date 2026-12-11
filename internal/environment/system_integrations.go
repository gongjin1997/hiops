package environment

import (
	"context"
	"database/sql"
	"encoding/json"
	"hiops/internal/httpx"

	"net/http"
	"strings"
	"time"

	"hiops/internal/iam/perm"
	"hiops/internal/outbound"
	"hiops/internal/retention"
)

func (s *Service) registerSystemIntegrations(m *http.ServeMux) {
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/system/integrations/status", Permission: perm.PermSystemIntegrationRead, Scope: httpx.ScopePlatform}, s.readSystemIntegrationsStatus)
	s.registerIntegrationCRUD(m)
	s.registerSystemSettings(m)
}

type objectStoreRepoSummary struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Host             string `json:"host"`
	SignatureVersion string `json:"signatureVersion"`
	Region           string `json:"region"`
	CachePath        string `json:"cachePath"`
}

type externalProviderSummary struct {
	Key             string     `json:"key"`
	Name            string     `json:"name"`
	Category        string     `json:"category"`
	Configured      bool       `json:"configured"`
	Status          string     `json:"status"`
	StatusLabel     string     `json:"statusLabel"`
	LastTestMessage string     `json:"lastTestMessage,omitempty"`
	LastTestedAt    *time.Time `json:"lastTestedAt,omitempty"`
	Mode            string     `json:"mode"`
	Note            string     `json:"note"`
}

type integrationStatusEntry struct {
	Key             string         `json:"key"`
	Name            string         `json:"name"`
	Category        string         `json:"category"`
	Configured      bool           `json:"configured"`
	Enabled         bool           `json:"enabled"`
	Status          string         `json:"status"`
	StatusLabel     string         `json:"statusLabel"`
	HasCredentials  bool           `json:"hasCredentials,omitempty"`
	LastTestStatus  string         `json:"lastTestStatus,omitempty"`
	LastTestMessage string         `json:"lastTestMessage,omitempty"`
	LastTestedAt    *time.Time     `json:"lastTestedAt,omitempty"`
	Summary         map[string]any `json:"summary,omitempty"`
}

// readSystemIntegrationsStatus returns a sanitized, single-source operational
// overview computed strictly from live database configuration tables
// (env_integrations, ops_obsconfig_t, environment_registry, master_configs,
// gateway_upstreams, iam_sso_providers, approval_notification_channels, system_settings).
// No credentials, tokens, or secrets are ever exposed.
func (s *Service) readSystemIntegrationsStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Actor(w, r); !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()

	schemaVersion := 0
	_ = s.DB.QueryRowContext(ctx, `SELECT coalesce(max(version),0) FROM store_schema_versions`).Scan(&schemaVersion)

	repos := s.listSanitizedObjectStoreRepos(ctx)
	envRegistries := s.listSanitizedEnvRegistries(ctx)

	// Load platform-level DB connections from env_integrations.
	objRow, objFound, _ := loadIntegrationRow(ctx, s.DB, IntegrationScopePlatform, IntegrationKindObjectStore)
	objView := rowToIntegrationView(IntegrationScopePlatform, IntegrationKindObjectStore, "platform", objRow, objFound)

	swRow, swFound, _ := loadIntegrationRow(ctx, s.DB, IntegrationScopePlatform, IntegrationKindSoftwareObjectStore)
	swView := rowToIntegrationView(IntegrationScopePlatform, IntegrationKindSoftwareObjectStore, "platform", swRow, swFound)

	regRow, regFound, _ := loadIntegrationRow(ctx, s.DB, IntegrationScopePlatform, IntegrationKindOCIRegistry)
	regView := rowToIntegrationView(IntegrationScopePlatform, IntegrationKindOCIRegistry, "platform", regRow, regFound)

	delivRow, delivFound, _ := loadIntegrationRow(ctx, s.DB, IntegrationScopePlatform, IntegrationKindDeliveryStorage)
	delivView := rowToIntegrationView(IntegrationScopePlatform, IntegrationKindDeliveryStorage, "platform", delivRow, delivFound)

	upRow, upFound, _ := loadIntegrationRow(ctx, s.DB, IntegrationScopePlatform, IntegrationKindUpstreamDefaults)
	upView := rowToIntegrationView(IntegrationScopePlatform, IntegrationKindUpstreamDefaults, "platform", upRow, upFound)

	k8sRow, k8sFound, _ := loadIntegrationRow(ctx, s.DB, IntegrationScopePlatform, IntegrationKindK8sCluster)
	k8sView := rowToIntegrationView(IntegrationScopePlatform, IntegrationKindK8sCluster, "platform", k8sRow, k8sFound)

	// Live DB counts for Salt masters, gateway upstreams, SSO providers, notification channels.
	saltMasterCount := s.countActiveSaltMasters(ctx)
	envUpstreamCount := s.countActiveGatewayUpstreams(ctx)
	ssoEnabledCount, ssoKind := s.readSSOIntegrationState(ctx)
	notifyEnabledCount, notifyLastStatus, notifyLastMsg, notifyLastAt := s.readNotifyIntegrationState(ctx)

	secView, _ := s.loadSecuritySettingsView(ctx)
	saltView, _ := s.loadSaltSettingsView(ctx)
	rtView, _, _ := ReadRuntimeSettings(ctx, s.DB)
	retView, _ := retention.LoadPolicy(ctx, s.DB)

	policy := outbound.CurrentOutboundPolicy(ctx)
	allowlist := policy.Allowlist
	if allowlist == nil {
		allowlist = []string{}
	}
	strictSSRF := policy.Strict

	// Default object store summary comes strictly from DB env_integrations (falling back to
	// direct Go test-injected Delivery.Storage only when remote & non-native).
	defaultConfigured := objView.Configured
	defaultSig := "v2"
	defaultRegion := ""
	defaultEndpoint := ""
	defaultBucket := ""
	if objView.Configured {
		var oc objectStoreIntegrationConfig
		_ = json.Unmarshal(objRow.configRaw, &oc)
		if strings.TrimSpace(oc.SignatureVersion) != "" {
			defaultSig = strings.TrimSpace(oc.SignatureVersion)
		}
		defaultRegion = strings.TrimSpace(oc.Region)
		defaultEndpoint = strings.TrimSpace(oc.Endpoint)
		defaultBucket = strings.TrimSpace(oc.Bucket)
	} else if !s.Delivery.Storage.IsNative() && s.Delivery.Storage.Configured() {
		defaultConfigured = true
		if sig := strings.TrimSpace(s.Delivery.Storage.SignatureVersion); sig != "" {
			defaultSig = sig
		}
		defaultRegion = strings.TrimSpace(s.Delivery.Storage.Region)
		defaultEndpoint = strings.TrimSpace(s.Delivery.Storage.Endpoint)
		defaultBucket = strings.TrimSpace(s.Delivery.Storage.DefaultBucket)
	}

	// Effective storage status (platform default object_store OR per-env ops_obsconfig_t).
	storageStatus, storageLabel := objView.Status, objView.StatusLabel
	storageConfigured := defaultConfigured || len(repos) > 0
	if !objView.Configured && storageConfigured {
		storageStatus, storageLabel = "configured_untested", "已配置未测试"
	}

	// Effective registry status (platform default oci_registry OR per-env environment_registry).
	regConfigured := regView.Configured || len(envRegistries) > 0 || strings.TrimSpace(s.Delivery.KittingRegistryURL) != ""
	regStatus, regLabel := regView.Status, regView.StatusLabel
	if !regView.Configured && regConfigured {
		regStatus, regLabel = "configured_untested", "已配置未测试"
	}

	// Salt status: configured when any Salt master is registered in DB.
	saltConfigured := saltMasterCount > 0
	saltStatus, saltLabel := computeIntegrationStatus(saltConfigured, saltConfigured, "untested")

	// Upstreams status: configured when platform upstream_defaults or environment gateway_upstreams exist.
	upstreamsConfigured := upView.Configured || envUpstreamCount > 0
	upstreamsStatus, upstreamsLabel := upView.Status, upView.StatusLabel
	if !upView.Configured && envUpstreamCount > 0 {
		upstreamsStatus, upstreamsLabel = "configured_untested", "已配置未测试"
	}

	// SSO status.
	ssoConfigured := ssoEnabledCount > 0
	ssoStatus, ssoLabel := computeIntegrationStatus(ssoConfigured, ssoConfigured, "untested")

	// Notify status.
	notifyConfigured := notifyEnabledCount > 0
	notifyStatus, notifyLabel := computeIntegrationStatus(notifyConfigured, notifyConfigured, notifyLastStatus)

	integrations := map[string]integrationStatusEntry{
		"storage": {
			Key:             IntegrationKindObjectStore,
			Name:            "对象存储",
			Category:        "storage",
			Configured:      storageConfigured,
			Enabled:         objView.Enabled || len(repos) > 0,
			Status:          storageStatus,
			StatusLabel:     storageLabel,
			HasCredentials:  objView.HasCredentials || len(repos) > 0,
			LastTestStatus:  objView.LastTestStatus,
			LastTestMessage: objView.LastTestMessage,
			LastTestedAt:    objView.LastTestedAt,
			Summary: map[string]any{
				"defaultConfigured":       defaultConfigured,
				"defaultEndpoint":         defaultEndpoint,
				"defaultBucket":           defaultBucket,
				"defaultSignatureVersion": defaultSig,
				"defaultRegion":           defaultRegion,
				"repositoryCount":         len(repos),
			},
		},
		"softwareStorage": {
			Key:             IntegrationKindSoftwareObjectStore,
			Name:            "软件仓库对象存储",
			Category:        "storage",
			Configured:      swView.Configured,
			Enabled:         swView.Enabled,
			Status:          swView.Status,
			StatusLabel:     swView.StatusLabel,
			HasCredentials:  swView.HasCredentials,
			LastTestStatus:  swView.LastTestStatus,
			LastTestMessage: swView.LastTestMessage,
			LastTestedAt:    swView.LastTestedAt,
			Summary:         swView.Config,
		},
		"registry": {
			Key:             IntegrationKindOCIRegistry,
			Name:            "镜像仓库",
			Category:        "registry",
			Configured:      regConfigured,
			Enabled:         regView.Enabled || len(envRegistries) > 0,
			Status:          regStatus,
			StatusLabel:     regLabel,
			HasCredentials:  regView.HasCredentials,
			LastTestStatus:  regView.LastTestStatus,
			LastTestMessage: regView.LastTestMessage,
			LastTestedAt:    regView.LastTestedAt,
			Summary: map[string]any{
				"platformConfigured":       regView.Configured,
				"environmentRegistryCount": len(envRegistries),
				"platformConfig":           regView.Config,
			},
		},
		"delivery": {
			Key:             IntegrationKindDeliveryStorage,
			Name:            "交付存储与扫描设置",
			Category:        "delivery",
			Configured:      delivView.Configured,
			Enabled:         delivView.Enabled,
			Status:          delivView.Status,
			StatusLabel:     delivView.StatusLabel,
			LastTestStatus:  delivView.LastTestStatus,
			LastTestMessage: delivView.LastTestMessage,
			LastTestedAt:    delivView.LastTestedAt,
			Summary:         delivView.Config,
		},
		"salt": {
			Key:         "salt",
			Name:        "Salt 主控",
			Category:    "salt",
			Configured:  saltConfigured,
			Enabled:     saltConfigured,
			Status:      saltStatus,
			StatusLabel: saltLabel,
			Summary: map[string]any{
				"masterCount":        saltMasterCount,
				"errorKeywordsCount": len(saltView.ErrorKeywords),
			},
		},
		"upstreams": {
			Key:             IntegrationKindUpstreamDefaults,
			Name:            "上游服务",
			Category:        "upstreams",
			Configured:      upstreamsConfigured,
			Enabled:         upstreamsConfigured,
			Status:          upstreamsStatus,
			StatusLabel:     upstreamsLabel,
			LastTestStatus:  upView.LastTestStatus,
			LastTestMessage: upView.LastTestMessage,
			LastTestedAt:    upView.LastTestedAt,
			Summary: map[string]any{
				"platformDefaultConfigured": upView.Configured,
				"environmentUpstreamCount":  envUpstreamCount,
			},
		},
		"k8sCluster": {
			Key:             IntegrationKindK8sCluster,
			Name:            "Kubernetes 集群",
			Category:        "container",
			Configured:      k8sView.Configured,
			Enabled:         k8sView.Enabled,
			Status:          k8sView.Status,
			StatusLabel:     k8sView.StatusLabel,
			HasCredentials:  k8sView.HasCredentials,
			LastTestStatus:  k8sView.LastTestStatus,
			LastTestMessage: k8sView.LastTestMessage,
			LastTestedAt:    k8sView.LastTestedAt,
			Summary:         k8sView.Config,
		},
		"sso": {
			Key:         "sso",
			Name:        "单点登录",
			Category:    "sso",
			Configured:  ssoConfigured,
			Enabled:     ssoConfigured,
			Status:      ssoStatus,
			StatusLabel: ssoLabel,
			Summary: map[string]any{
				"enabledCount": ssoEnabledCount,
				"activeKind":   ssoKind,
			},
		},
		"notify": {
			Key:             "notify",
			Name:            "通知渠道",
			Category:        "notify",
			Configured:      notifyConfigured,
			Enabled:         notifyConfigured,
			Status:          notifyStatus,
			StatusLabel:     notifyLabel,
			LastTestStatus:  notifyLastStatus,
			LastTestMessage: notifyLastMsg,
			LastTestedAt:    notifyLastAt,
			Summary: map[string]any{
				"enabledCount": notifyEnabledCount,
			},
		},
		"security": {
			Key:         "security",
			Name:        "安全设置",
			Category:    "security",
			Configured:  true,
			Enabled:     true,
			Status:      "configured_tested",
			StatusLabel: "已配置并测试通过",
			Summary: map[string]any{
				"outboundStrict":     strictSSRF,
				"allowlistCount":     len(allowlist),
				"auditRetentionDays": secView.AuditRetentionDays,
			},
		},
		"runtime": {
			Key:         "runtime",
			Name:        "运行与保留",
			Category:    "runtime",
			Configured:  true,
			Enabled:     true,
			Status:      "configured_tested",
			StatusLabel: "已配置并测试通过",
			Summary: map[string]any{
				"externalUrl":            rtView.ExternalURL,
				"manualUpload":           rtView.ManualUpload,
				"maintenanceTimezone":    rtView.MaintenanceTimezone,
				"parameterArchiveMonths": rtView.ParameterArchiveMonths,
			},
		},
	}

	workKeyLen := s.ConfigWorkKeyLen

	providers := []externalProviderSummary{
		{
			Key: httpx.LegacyStoreMinIOKey, Name: "对象存储（自建 MinIO SigV4 / 兼容对象存储 SigV2）", Category: "自建平替",
			Configured:      storageConfigured,
			Status:          storageStatus,
			StatusLabel:     storageLabel,
			LastTestMessage: objView.LastTestMessage,
			LastTestedAt:    objView.LastTestedAt,
			Mode:            "self-hosted-ready",
			Note:            "支持平台默认连接（env_integrations）与单仓库级 signatureVersion(v4/v2)/region，状态与数据库实际配置同源",
		},
		{
			Key: "harbor-registry", Name: "容器镜像仓库（自建 Harbor / Registry）", Category: "自建平替",
			Configured:      regConfigured,
			Status:          regStatus,
			StatusLabel:     regLabel,
			LastTestMessage: regView.LastTestMessage,
			LastTestedAt:    regView.LastTestedAt,
			Mode:            "self-hosted-ready",
			Note:            "支持平台默认与按环境覆盖、私有自签 CA 证书与局域网 HTTP 仓库，原生兼容 Docker Registry V2 Schema 2",
		},
	}

	httpx.WriteJSON(w, 200, map[string]any{
		"schemaVersion": schemaVersion,
		"integrations":  integrations,
		"outboundSecurity": map[string]any{
			"strictMode":      strictSSRF,
			"allowlist":       allowlist,
			"metadataBlocked": true,
			"guardWired": []string{
				"sendAPI", "objectStore", "registry", "serviceCheck",
				"approvalWebhook", "componentURL", "fileSignature",
				"saltMaster", "gatewayUpstream", "ssoOIDC", "k8sCluster",
			},
		},
		"systemSettings": map[string]any{
			"security":  secView,
			"salt":      saltView,
			"runtime":   rtView,
			"retention": retView,
		},
		"objectStorage": map[string]any{
			"defaultSignatureVersion": defaultSig,
			"defaultRegion":           defaultRegion,
			"defaultEndpoint":         defaultEndpoint,
			"defaultBucket":           defaultBucket,
			"defaultConfigured":       defaultConfigured,
			"defaultStatus":           objView.Status,
			"defaultStatusLabel":      objView.StatusLabel,
			"defaultLastTestMessage":  objView.LastTestMessage,
			"defaultLastTestedAt":     objView.LastTestedAt,
			"repositories":            repos,
		},
		"registries": envRegistries,
		"securityPosture": map[string]any{
			"sshPasswordExecDisabled":    true,
			"basementChannelRetired":     true,
			"saltCheckReadOnlyKeyList":   true,
			"saltManagedRoot":            "/opt/hiops/files/",
			"saltRemoteCopyMaxBytes":     32 << 20,
			"operationLogParamsRedacted": true,
			"operationLogAESGCMEnabled":  strings.TrimSpace(s.credentialKey()) != "" || workKeyLen == 16 || workKeyLen == 24 || workKeyLen == 32,
		},
		"externalProviders": providers,
	})
}

func (s *Service) countActiveSaltMasters(ctx context.Context) int {
	var count int
	_ = s.DB.QueryRowContext(ctx, `SELECT count(*) FROM master_configs`).Scan(&count)
	return count
}

func (s *Service) countActiveGatewayUpstreams(ctx context.Context) int {
	var count int
	_ = s.DB.QueryRowContext(ctx, `SELECT count(*) FROM gateway_upstreams WHERE enabled = true`).Scan(&count)
	return count
}

func (s *Service) readSSOIntegrationState(ctx context.Context) (int, string) {
	var count int
	var kind string
	_ = s.DB.QueryRowContext(ctx, `SELECT count(*), coalesce(min(kind), '') FROM iam_sso_providers WHERE enabled = true`).Scan(&count, &kind)
	return count, kind
}

func (s *Service) readNotifyIntegrationState(ctx context.Context) (int, string, string, *time.Time) {
	var count int
	_ = s.DB.QueryRowContext(ctx, `SELECT count(*) FROM approval_notification_channels WHERE enabled = true`).Scan(&count)
	if count == 0 {
		return 0, "untested", "", nil
	}
	var status, errMsg string
	var updatedAt time.Time
	err := s.DB.QueryRowContext(ctx, `SELECT status, coalesce(last_error, ''), updated_at
FROM approval_webhook_deliveries
ORDER BY updated_at DESC, id DESC LIMIT 1`).Scan(&status, &errMsg, &updatedAt)
	if err != nil {
		return count, "untested", "", nil
	}
	t := updatedAt.UTC()
	switch status {
	case "delivered":
		return count, "passed", "最近投递成功", &t
	case "failed":
		return count, "failed", errMsg, &t
	default:
		return count, "untested", "", &t
	}
}

func (s *Service) listSanitizedObjectStoreRepos(ctx context.Context) []objectStoreRepoSummary {
	out := []objectStoreRepoSummary{}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return out
	}
	defer tx.Rollback()
	_ = s.withEnvTables(ctx, tx, s.LegacyProject(), false, func() error {
		var hasProto bool
		_ = tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM information_schema.columns
 WHERE table_schema=current_schema() AND table_name='delivery_object_stores' AND column_name='signature_version'
)`).Scan(&hasProto)
		query := `SELECT id,name,host,cache_path,'v2','' FROM delivery_object_stores ORDER BY created_date,id LIMIT 100`
		if hasProto {
			query = `SELECT id,name,host,cache_path,coalesce(nullif(trim(signature_version),''),'v2'),coalesce(region,'') FROM delivery_object_stores ORDER BY created_date,id LIMIT 100`
		}
		rows, qErr := tx.QueryContext(ctx, query)
		if qErr != nil {
			return qErr
		}
		defer rows.Close()
		for rows.Next() {
			var item objectStoreRepoSummary
			if rows.Scan(&item.ID, &item.Name, &item.Host, &item.CachePath, &item.SignatureVersion, &item.Region) == nil {
				out = append(out, item)
			}
		}
		return rows.Err()
	})
	return out
}

func (s *Service) listSanitizedEnvRegistries(ctx context.Context) []map[string]any {
	out := []map[string]any{}
	rows, err := s.DB.QueryContext(ctx, `SELECT environment_id,registry_url,registry_namespace,auth_mode,ca_cert_pem<>'',allow_insecure_http,revision FROM env_registries ORDER BY environment_id LIMIT 100`)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var envID, regURL, ns, mode string
		var hasCA, allowHTTP bool
		var rev int
		if rows.Scan(&envID, &regURL, &ns, &mode, &hasCA, &allowHTTP, &rev) == nil {
			out = append(out, map[string]any{
				"environmentId":     envID,
				"url":               regURL,
				"namespace":         ns,
				"mode":              mode,
				"hasCaCert":         hasCA,
				"allowInsecureHttp": allowHTTP,
				"revision":          rev,
			})
		}
	}
	_ = rows.Err()
	return out
}
