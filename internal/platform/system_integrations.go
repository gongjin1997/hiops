package platform

import (
	"context"
	"net/http"
	"os"
	"strings"

	"liveops/internal/legacyobject"
)

func (s *Server) registerSystemIntegrations(m *http.ServeMux) {
	m.HandleFunc("GET /liveops/api/v1/system/integrations/status", s.readSystemIntegrationsStatus)
}

type obsRepoSummary struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Host             string `json:"host"`
	SignatureVersion string `json:"signatureVersion"`
	Region           string `json:"region"`
	CachePath        string `json:"cachePath"`
}

type externalProviderSummary struct {
	Key        string `json:"key"`
	Name       string `json:"name"`
	Category   string `json:"category"`
	Configured bool   `json:"configured"`
	Mode       string `json:"mode"`
	Note       string `json:"note"`
}

// readSystemIntegrationsStatus returns a sanitized, read-only operational
// overview of B-class external cloud providers, self-hosted S3/MinIO & Harbor
// replacements, CSB retirement switch, and C-class outbound SSRF security posture.
// No credentials, tokens, or secrets are ever exposed.
func (s *Server) readSystemIntegrationsStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.actor(w, r); !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()

	schemaVersion := 0
	_ = s.DB.QueryRowContext(ctx, `SELECT coalesce(max(version),0) FROM relay_schema_versions`).Scan(&schemaVersion)

	repos := s.listSanitizedOBSRepos(ctx)
	envRegistries := s.listSanitizedEnvRegistries(ctx)

	csbDisabled := s.options.DisableCSB || strings.EqualFold(strings.TrimSpace(os.Getenv("LIVEOPS_DISABLE_CSB")), "true")
	allowlist := legacyobject.OutboundAllowlistFromEnv()
	strictSSRF := legacyobject.OutboundStrictFromEnv()

	defaultSig := strings.TrimSpace(s.options.Delivery.Storage.SignatureVersion)
	if defaultSig == "" {
		defaultSig = strings.TrimSpace(os.Getenv("LIVEOPS_OBS_SIGNATURE"))
	}
	if defaultSig == "" {
		defaultSig = "v2"
	}
	defaultRegion := strings.TrimSpace(s.options.Delivery.Storage.Region)
	if defaultRegion == "" {
		defaultRegion = strings.TrimSpace(os.Getenv("LIVEOPS_OBS_REGION"))
	}

	hasGaia := len(s.options.CMDBGaiaProviders) > 0 || strings.TrimSpace(os.Getenv("LIVEOPS_GAIA_BASE_URL")) != "" || strings.TrimSpace(os.Getenv("LIVEOPS_CMDB_GAIA_URL")) != ""
	hasHWC := len(s.options.ECSProviders) > 0 || len(s.options.ACLProviders) > 0 || strings.TrimSpace(os.Getenv("LIVEOPS_HWC_ENDPOINT")) != ""
	hasXAC := len(s.options.XACProviders) > 0 || strings.TrimSpace(os.Getenv("LIVEOPS_XAC_URL")) != ""
	hasIAC := s.options.IaCProvider != nil || len(s.options.IaCProviders) > 0 || len(s.options.ComponentProviders) > 0 || len(s.options.EKSProviders) > 0 || strings.TrimSpace(os.Getenv("LIVEOPS_IAC_URL")) != "" || s.options.Delivery.QueryIACPrevSpecs != nil
	hasCloudDragon := foundationCloudDragonFromEnv() != nil
	hasCSB := !csbDisabled && (len(s.options.CSBStackProviders) > 0 || strings.TrimSpace(os.Getenv("LIVEOPS_CSB_URL")) != "")
	workKeyLen := len(s.options.ConfigCenter.WorkKey)

	providers := []externalProviderSummary{
		{
			Key: "csb", Name: "华为云 CSB / Heat 编排", Category: "B/C",
			Configured: hasCSB,
			Mode: func() string {
				if csbDisabled {
					return "disabled"
				}
				return "optional"
			}(),
			Note: "已支持 LIVEOPS_DISABLE_CSB=true 一键退役；推荐以 535 sqlTool、Go Agent / Salt 3008.6 及自建 MinIO/Harbor 平替",
		},
		{
			Key: "obs-minio", Name: "对象存储（自建 MinIO SigV4 / 兼容 OBS SigV2）", Category: "A/平替",
			Configured: s.options.Delivery.Storage.Configured() || len(repos) > 0,
			Mode:       "self-hosted-ready",
			Note:       "支持单仓库级 signatureVersion(v4/v2) 与 region 配置，可同实例混用自建局域网 MinIO(SigV4) 与历史 OBS(SigV2)",
		},
		{
			Key: "harbor-swr", Name: "容器镜像仓库（自建 Harbor / Registry / 兼容 SWR）", Category: "A/平替",
			Configured: s.options.Delivery.KittingRegistryURL != "" || len(envRegistries) > 0,
			Mode:       "self-hosted-ready",
			Note:       "支持私有自签 CA 证书与局域网 HTTP 仓库，原生兼容 Harbor Docker Registry V2 Schema 2",
		},
		{
			Key: "gaia", Name: "Gaia 主机感知与拨测", Category: "B-可选第三方",
			Configured: hasGaia, Mode: providerMode(hasGaia),
			Note: "按需可选（当前暂不启用）；本地 CMDB、Go Agent 与 Salt 3008.6 已原生闭环主机资产扫描与健康探测",
		},
		{
			Key: "hwc", Name: "华为云 HWC / HEDS 资源编排", Category: "B-可选第三方",
			Configured: hasHWC, Mode: providerMode(hasHWC),
			Note: "按需可选（当前暂不启用）；已有主机运维、内置 10 类运维步骤与 Salt/Agent 无需 HWC 即可完整运行",
		},
		{
			Key: "xac", Name: "XAC 模板发布引擎", Category: "B-可选第三方",
			Configured: hasXAC, Mode: providerMode(hasXAC),
			Note: "按需可选（当前暂不启用）；本地版本化应用模型、运行组与 sqlTool 已替代核心发布流程",
		},
		{
			Key: "iac", Name: "IaC CCE/组件编排网关", Category: "B-可选第三方",
			Configured: hasIAC, Mode: providerMode(hasIAC),
			Note: "按需可选（当前暂不启用）；离线模式自动基于本地 deploy_specification_history 提供规格汇总与对比",
		},
		{
			Key: "clouddragon", Name: "CloudDragon 制品库", Category: "B-可选第三方",
			Configured: hasCloudDragon, Mode: providerMode(hasCloudDragon),
			Note: "按需可选（当前暂不启用）；推荐直接使用本地/自建 MinIO(SigV4) 与 Harbor 私仓管理齐套制品",
		},
	}

	writeJSON(w, 200, map[string]any{
		"schemaVersion": schemaVersion,
		"csb": map[string]any{
			"disabled":      csbDisabled,
			"envVar":        "LIVEOPS_DISABLE_CSB",
			"affectedSteps": []string{"deployByCsb", "createEcs", "createCloudDns", "createCloudELB", "gaussOp"},
			"replacement":   "使用 1.9.13.535 sqlTool、内置 10 类运维步骤、Go Agent / Salt 3008.6 与自建 MinIO/Harbor 平替",
		},
		"outboundSecurity": map[string]any{
			"strictMode":      strictSSRF,
			"allowlist":       allowlist,
			"metadataBlocked": true,
			"guardWired":      []string{"sendAPI", "objectStore", "cloudDragon", "registry"},
		},
		"objectStorage": map[string]any{
			"defaultSignatureVersion": defaultSig,
			"defaultRegion":           defaultRegion,
			"defaultConfigured":       s.options.Delivery.Storage.Configured(),
			"repositories":            repos,
		},
		"registries": envRegistries,
		"securityPosture": map[string]any{
			"sshPasswordExecDisabled":   true,
			"basementChannelRetired":    true,
			"saltCheckReadOnlyKeyList":  true,
			"saltManagedRoot":           "/liveops/files/",
			"saltRemoteCopyMaxBytes":    32 << 20,
			"operationLogParamsRedacted": true,
			"operationLogAESGCMEnabled":  strings.TrimSpace(s.options.Delivery.CredentialKey) != "" || workKeyLen == 16 || workKeyLen == 24 || workKeyLen == 32,
		},
		"externalProviders": providers,
	})
}

func providerMode(configured bool) string {
	if configured {
		return "configured"
	}
	return "optional-disabled"
}

func (s *Server) listSanitizedOBSRepos(ctx context.Context) []obsRepoSummary {
	out := []obsRepoSummary{}
	var hasProto bool
	_ = s.DB.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM information_schema.columns
 WHERE table_schema=current_schema() AND table_name='ops_obsconfig_t' AND column_name='signature_version'
)`).Scan(&hasProto)
	query := `SELECT id,name,host,cache_path,'','' FROM ops_obsconfig_t ORDER BY created_date,id LIMIT 100`
	if hasProto {
		query = `SELECT id,name,host,cache_path,coalesce(signature_version,''),coalesce(region,'') FROM ops_obsconfig_t ORDER BY created_date,id LIMIT 100`
	}
	rows, err := s.DB.QueryContext(ctx, query)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var item obsRepoSummary
		if rows.Scan(&item.ID, &item.Name, &item.Host, &item.CachePath, &item.SignatureVersion, &item.Region) == nil {
			out = append(out, item)
		}
	}
	return out
}

func (s *Server) listSanitizedEnvRegistries(ctx context.Context) []map[string]any {
	out := []map[string]any{}
	rows, err := s.DB.QueryContext(ctx, `SELECT environment_id,registry_url,registry_namespace,auth_mode,ca_cert_pem<>'',allow_insecure_http,revision FROM liveops_environment_registry ORDER BY environment_id LIMIT 100`)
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
	return out
}
