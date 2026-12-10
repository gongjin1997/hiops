package environment

import (
	"context"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"net/http"
	"strings"

	"hiops/internal/outbound"
	"hiops/internal/retention"
	"hiops/internal/store"
)

func (s *Service) registerSystemIntegrations(m *http.ServeMux) {
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: "/system/integrations/status", Permission: iam.PermSystemIntegrationRead, Scope: httpx.ScopePlatform}, s.readSystemIntegrationsStatus)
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
	Key        string `json:"key"`
	Name       string `json:"name"`
	Category   string `json:"category"`
	Configured bool   `json:"configured"`
	Mode       string `json:"mode"`
	Note       string `json:"note"`
}

// readSystemIntegrationsStatus returns a sanitized, read-only operational
// overview of self-hosted S3/MinIO & Harbor replacements, transitional
// integrations, and outbound SSRF security posture.
// No credentials, tokens, or secrets are ever exposed.
func (s *Service) readSystemIntegrationsStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.actor(w, r); !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()

	schemaVersion := 0
	_ = s.DB.QueryRowContext(ctx, `SELECT coalesce(max(version),0) FROM relay_schema_versions`).Scan(&schemaVersion)

	repos := s.listSanitizedObjectStoreRepos(ctx)
	envRegistries := s.listSanitizedEnvRegistries(ctx)

	policy := outbound.CurrentOutboundPolicy(ctx)
	allowlist := policy.Allowlist
	if allowlist == nil {
		allowlist = []string{}
	}
	strictSSRF := policy.Strict

	defaultSig := strings.TrimSpace(s.Delivery.Storage.SignatureVersion)
	if defaultSig == "" {
		defaultSig = "v2"
	}
	defaultRegion := strings.TrimSpace(s.Delivery.Storage.Region)

	workKeyLen := s.ConfigWorkKeyLen

	providers := []externalProviderSummary{
		{
			Key: httpx.LegacyStoreMinIOKey, Name: "对象存储（自建 MinIO SigV4 / 兼容对象存储 SigV2）", Category: "自建平替",
			Configured: s.Delivery.Storage.Configured() || len(repos) > 0,
			Mode:       "self-hosted-ready",
			Note:       "支持单仓库级 signatureVersion(v4/v2) 与 region 配置，可同实例混用自建 MinIO(SigV4) 与 SigV2 对象存储",
		},
		{
			Key: "harbor-registry", Name: "容器镜像仓库（自建 Harbor / Registry）", Category: "自建平替",
			Configured: s.Delivery.KittingRegistryURL != "" || len(envRegistries) > 0,
			Mode:       "self-hosted-ready",
			Note:       "支持私有自签 CA 证书与局域网 HTTP 仓库，原生兼容 Docker Registry V2 Schema 2",
		},
	}

	secView, _ := s.loadSecuritySettingsView(ctx)
	saltView, _ := s.loadSaltSettingsView(ctx)
	rtView, _, _ := ReadRuntimeSettings(ctx, s.DB)
	retView, _ := retention.LoadPolicy(ctx, s.DB)

	writeJSON(w, 200, map[string]any{
		"schemaVersion": schemaVersion,
		"outboundSecurity": map[string]any{
			"strictMode":      strictSSRF,
			"allowlist":       allowlist,
			"metadataBlocked": true,
			"guardWired": []string{
				"sendAPI", "objectStore", "registry", "serviceCheck",
				"approvalWebhook", "componentURL", "fileSignature",
				"saltMaster", "gatewayUpstream", "ssoOIDC",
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
			"defaultConfigured":       s.Delivery.Storage.Configured(),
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
			"operationLogAESGCMEnabled":  strings.TrimSpace(s.Delivery.CredentialKey) != "" || workKeyLen == 16 || workKeyLen == 24 || workKeyLen == 32,
		},
		"externalProviders": providers,
	})
}

func (s *Service) listSanitizedObjectStoreRepos(ctx context.Context) []objectStoreRepoSummary {
	out := []objectStoreRepoSummary{}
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
		var item objectStoreRepoSummary
		if rows.Scan(&item.ID, &item.Name, &item.Host, &item.CachePath, &item.SignatureVersion, &item.Region) == nil {
			out = append(out, item)
		}
	}
	return out
}

func (s *Service) listSanitizedEnvRegistries(ctx context.Context) []map[string]any {
	out := []map[string]any{}
	rows, err := s.DB.QueryContext(ctx, `SELECT environment_id,registry_url,registry_namespace,auth_mode,ca_cert_pem<>'',allow_insecure_http,revision FROM `+store.LegacyTablePrefix+`environment_registry ORDER BY environment_id LIMIT 100`)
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
