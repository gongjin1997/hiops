package environment

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/recordformat"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"hiops/internal/httpx"

	auditpkg "hiops/internal/audit"
	"hiops/internal/delivery/kitting/oci"
	delivwire "hiops/internal/delivery/wire"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/keyring"
	"hiops/internal/outbound"
	"hiops/internal/store"
)

var EnvironmentRegistrySchema = `
CREATE TABLE ` + store.BootstrapTablePrefix + `environment_registry (
 environment_id text PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
 registry_url text NOT NULL, registry_namespace text NOT NULL, token_realm text NOT NULL,
 auth_mode text NOT NULL CHECK (auth_mode IN ('anonymous','basic','bearer','` + recordformat.V1().Reference.RegistryMode + `')),
 sealed_credentials bytea,
 revision integer NOT NULL CHECK (revision>0),
 CHECK ((auth_mode='anonymous' AND sealed_credentials IS NULL) OR (auth_mode<>'anonymous' AND sealed_credentials IS NOT NULL))
);
`

const environmentRegistryPrivateTLSSchema = `
ALTER TABLE ` + store.BootstrapTablePrefix + `environment_registry ADD COLUMN IF NOT EXISTS ca_cert_pem text NOT NULL DEFAULT '';
ALTER TABLE ` + store.BootstrapTablePrefix + `environment_registry ADD COLUMN IF NOT EXISTS allow_insecure_http boolean NOT NULL DEFAULT false;
`

type EnvRegistryConfiguration struct {
	URL               string `json:"url" label:"镜像仓库地址" required:"true" maxLength:"1024"`
	Namespace         string `json:"namespace" label:"镜像命名空间" required:"true" maxLength:"255"`
	TokenRealm        string `json:"tokenRealm" label:"令牌认证地址" maxLength:"1024"`
	Mode              string `json:"mode" label:"仓库认证方式" required:"true" desc:"支持 anonymous、basic、bearer 等认证方式"`
	CACertPEM         string `json:"caCertPem,omitempty" label:"私有 CA 根证书（PEM）"`
	AllowInsecureHTTP bool   `json:"allowInsecureHttp,omitempty" label:"允许局域网 HTTP 访问"`
}
type registrySettingsView struct {
	EnvRegistryConfiguration
	Revision       int    `json:"revision"`
	HasCredentials bool   `json:"hasCredentials"`
	Source         string `json:"source"`
}

// EnvRegistryCredentialsInput carries write-only registry authentication credentials.
type EnvRegistryCredentialsInput struct {
	Username        string `json:"username,omitempty" label:"用户名" maxLength:"4096"`
	Password        string `json:"password,omitempty" label:"密码" writeOnly:"true" maxLength:"4096"`
	Token           string `json:"token,omitempty" label:"访问令牌" writeOnly:"true" maxLength:"4096"`
	RegionalProject string `json:"regionalProject,omitempty" label:"区域项目标识" maxLength:"4096"`
	AccessKey       string `json:"accessKey,omitempty" label:"访问密钥标识（AccessKey）" writeOnly:"true" maxLength:"4096"`
	SecretKey       string `json:"secretKey,omitempty" label:"访问密钥（SecretKey）" writeOnly:"true" maxLength:"4096"`
}

// EnvRegistrySettingsRequest is the request payload for PUT /api/v1/system/environments/{env}/registry.
type EnvRegistrySettingsRequest struct {
	EnvRegistryConfiguration
	Revision    *int                         `json:"revision" label:"当前修订号" required:"true" minimum:"0"`
	Credentials *EnvRegistryCredentialsInput `json:"credentials,omitempty" label:"仓库认证凭据" writeOnly:"true"`
}

type registryRow struct {
	registrySettingsView
	sealed []byte
}

func readRegisteredRegistry(scanner interface{ Scan(...any) error }) (registryRow, error) {
	row := registryRow{}
	err := scanner.Scan(&row.URL, &row.Namespace, &row.TokenRealm, &row.Mode, &row.CACertPEM, &row.AllowInsecureHTTP, &row.Revision, &row.sealed)
	row.Source = "environment"
	row.HasCredentials = len(row.sealed) > 0
	return row, err
}

const selectEnvironmentRegistry = `SELECT registry_url,registry_namespace,token_realm,auth_mode,ca_cert_pem,allow_insecure_http,revision,sealed_credentials
FROM env_registries WHERE environment_id=$1`

func registrySecretBinding(env string, cfg EnvRegistryConfiguration) string {
	parts := []string{recordformat.V1().Envelope.Registry, env, cfg.URL, cfg.Namespace, cfg.TokenRealm, cfg.Mode}
	// Preserve exact legacy AAD for existing rows when private Harbor extensions are unset.
	if cfg.CACertPEM != "" || cfg.AllowInsecureHTTP {
		flag := "0"
		if cfg.AllowInsecureHTTP {
			flag = "1"
		}
		parts = append(parts, cfg.CACertPEM, flag)
	}
	return strings.Join(parts, "\x00")
}

func (s *Service) InstalledRegistry(env string) registrySettingsView {
	if _, view, ok := ResolveOCIRegistry(context.Background(), s.controlDB(), s.credentialKey(), env); ok {
		return view
	}
	view := registrySettingsView{Source: "unset"}
	if env != s.LegacyProject() || s.Delivery.KittingRegistryURL == "" {
		return view
	}
	target, err := oci.NormalizeRegistryTargetWithOptions(s.Delivery.KittingRegistryURL, s.Delivery.KittingRegistryNamespace, s.Delivery.KittingRegistryAllowInsecureHTTP)
	if err != nil {
		return view
	}
	view.Source = "installation"
	view.URL, view.Namespace = target.URL, target.Namespace
	view.CACertPEM = s.Delivery.KittingRegistryCACertPEM
	view.AllowInsecureHTTP = s.Delivery.KittingRegistryAllowInsecureHTTP
	view.HasCredentials = s.Delivery.KittingRegistryAuth != ""
	return view
}

func (s *Service) registerRegistrySettings(m *http.ServeMux) {
	const endpoint = "/system/environments/{env}/registry"
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: endpoint, Permission: perm.PermEnvSettingsWrite, PlatformPermission: perm.PermSystemEnvironmentRead, Scope: httpx.ScopeEnvironment, EnvParam: "env", DenyStatus: 404, Summary: "查询指定环境的镜像仓库配置"}, s.readRegistrySettings)
	s.registerDeclared(m, httpx.RouteSpec{Method: "PUT", Pattern: endpoint, Permission: perm.PermEnvSettingsWrite, PlatformPermission: perm.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, EnvParam: "env", DenyStatus: 404, Summary: "保存指定环境的镜像仓库配置", Request: EnvRegistrySettingsRequest{}}, s.writeRegistrySettings)
}

func (s *Service) readRegistrySettings(w http.ResponseWriter, r *http.Request) {
	if !s.readEnvironmentAdministrator(w, r) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	env := r.PathValue("env")
	row, err := readRegisteredRegistry(s.DB.QueryRowContext(r.Context(), selectEnvironmentRegistry, env))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		httpx.WriteJSON(w, 200, s.InstalledRegistry(env))
	case err != nil:
		httpx.InternalError(w, err)
	default:
		httpx.WriteJSON(w, 200, row.registrySettingsView)
	}
}

func (s *Service) writeRegistrySettings(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.IAM.Actor(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	var in EnvRegistrySettingsRequest
	if !httpx.DecodeLimit(w, r, &in, 24<<10) {
		return
	}
	if in.Revision == nil || *in.Revision < 0 {
		httpx.FailField(w, "revision", "需要有此环境的镜像仓库设置版本")
		return
	}
	in.CACertPEM = strings.TrimSpace(in.CACertPEM)
	if err := oci.ValidateRegistryCACert(in.CACertPEM); err != nil {
		httpx.FailField(w, "caCertPem", safeRegistryCACertError(in.CACertPEM))
		return
	}
	target, err := oci.NormalizeRegistryTargetWithOptions(in.URL, in.Namespace, in.AllowInsecureHTTP)
	if err != nil {
		httpx.FailField(w, "url", safeRegistryTargetError(in.URL, in.Namespace, in.AllowInsecureHTTP))
		return
	}
	realm, err := oci.NormalizeRegistryRealmWithOptions(in.TokenRealm, in.AllowInsecureHTTP)
	if err != nil {
		httpx.FailField(w, "tokenRealm", "镜像仓库固定令牌地址无效")
		return
	}
	regPurpose := outbound.Purpose{Name: "oci-registry", PlatformPurpose: "oci_registry"}
	if err := outbound.CheckPurposeURLForSave(r.Context(), nil, regPurpose, target.URL); err != nil {
		httpx.FailField(w, "url", "镜像仓库地址未通过出站安全策略校验，请核对地址与平台白名单")
		return
	}
	if realm != "" {
		if err := outbound.CheckPurposeURLForSave(r.Context(), nil, regPurpose, realm); err != nil {
			httpx.FailField(w, "tokenRealm", "令牌地址未通过出站安全策略校验，请核对地址与平台白名单")
			return
		}
	}
	in.URL, in.Namespace, in.TokenRealm = target.URL, target.Namespace, realm
	switch in.Mode {
	case "anonymous", "basic", "bearer", recordformat.V1().Reference.RegistryMode:
	default:
		httpx.FailField(w, "mode", "请选择有效的仓库认证方式")
		return
	}
	ctx, env := r.Context(), r.PathValue("env")
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	defer tx.Rollback()
	_, admin, err := iam.LockLocalSession(r, tx, actor.ID, false)
	if err != nil {
		httpx.ChangeHTTP(w, err)
		return
	}
	if err = store.LockReleaseProject(ctx, tx, env); err != nil {
		httpx.InternalError(w, err)
		return
	}
	var allowed bool
	err = tx.QueryRowContext(ctx, store.EnvironmentAdministrationQuery, env, actor.ID, admin).Scan(&allowed)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	if !allowed {
		httpx.Fail(w, 404, "环境不存在或尚未授权管理")
		return
	}
	// Hold the membership while a scoped admin changes repository settings.
	if !admin {
		var role string
		err = tx.QueryRowContext(ctx, `SELECT role FROM iam_memberships WHERE project_id=$1 AND user_id=$2`, env, actor.ID).Scan(&role)
		if errors.Is(err, sql.ErrNoRows) || err == nil && role != "admin" {
			httpx.Fail(w, 404, "环境不存在或尚未授权管理")
			return
		}
		if err != nil {
			httpx.InternalError(w, err)
			return
		}
	}
	old, err := readRegisteredRegistry(tx.QueryRowContext(ctx, selectEnvironmentRegistry+" FOR UPDATE", env))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		httpx.InternalError(w, err)
		return
	}
	if old.Revision != *in.Revision {
		httpx.Fail(w, 409, "镜像仓库设置已更新，请刷新后重试")
		return
	}
	var sealed []byte
	if in.Credentials == nil && in.Mode != "anonymous" {
		if old.EnvRegistryConfiguration != in.EnvRegistryConfiguration || !old.HasCredentials {
			httpx.FailField(w, "credentials", "更改仓库地址、命名空间、令牌地址或认证方式后，请重新输入凭据")
			return
		}
		sealed = old.sealed
	} else if in.Credentials != nil {
		wire, err := RegistryCredentialsWire(in.EnvRegistryConfiguration, *in.Credentials)
		if err != nil {
			httpx.FailField(w, "credentials", safeEnvValidationMessage(err, "镜像仓库凭据无效"))
			return
		}
		if in.Mode != "anonymous" {
			sealed, err = keyring.SealCredential(s.Delivery.CredentialKey, registrySecretBinding(env, in.EnvRegistryConfiguration), wire)
			if err != nil {
				httpx.Fail(w, 422, "环境的加密密钥未配置")
				return
			}
		}
	}
	revision := old.Revision + 1
	_, err = tx.ExecContext(ctx, `INSERT INTO env_registries (environment_id,registry_url,registry_namespace,token_realm,auth_mode,ca_cert_pem,allow_insecure_http,sealed_credentials,revision)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) ON CONFLICT (environment_id) DO UPDATE SET registry_url=excluded.registry_url,
registry_namespace=excluded.registry_namespace,token_realm=excluded.token_realm,auth_mode=excluded.auth_mode,ca_cert_pem=excluded.ca_cert_pem,
allow_insecure_http=excluded.allow_insecure_http,sealed_credentials=excluded.sealed_credentials,revision=excluded.revision`, env, in.URL, in.Namespace, in.TokenRealm, in.Mode, in.CACertPEM, in.AllowInsecureHTTP, nullableRegistryCiphertext(sealed), revision)
	if err == nil {
		err = auditpkg.Record(ctx, tx, env, actor.ID, "environment.registry.update", env)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, 200, registrySettingsView{EnvRegistryConfiguration: in.EnvRegistryConfiguration, Revision: revision, HasCredentials: len(sealed) > 0, Source: "environment"})
}

func nullableRegistryCiphertext(raw []byte) any {
	if len(raw) == 0 {
		return nil
	}
	return raw
}

var registryNamespaceSegmentRe = regexp.MustCompile(`^[a-z0-9]+([._-][a-z0-9]+)*(/[a-z0-9]+([._-][a-z0-9]+)*)*$`)

func safeRegistryCACertError(raw string) string {
	if len(strings.TrimSpace(raw)) > 64<<10 {
		return "镜像仓库自签 CA 证书超出长度上限"
	}
	return "镜像仓库自签 CA 证书格式无效"
}

func safeRegistryTargetError(base, namespace string, allowInsecureHTTP bool) string {
	base, namespace = strings.TrimSpace(base), strings.TrimSpace(namespace)
	if base == "" || len(base) > 1024 || len(namespace) > 255 || !registryNamespaceSegmentRe.MatchString(namespace) {
		return "镜像仓库地址或命名空间无效"
	}
	if !strings.Contains(base, "://") {
		base = "https://" + base
	}
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" ||
		u.RawPath != "" || (u.Path != "" && u.Path != "/") || strings.HasSuffix(u.Host, ":") {
		return "镜像仓库需要有效的根地址"
	}
	ip := net.ParseIP(u.Hostname())
	host := strings.ToLower(u.Hostname())
	if u.Scheme != "https" && !(u.Scheme == "http" && (allowInsecureHTTP || host == "localhost" || (ip != nil && ip.IsLoopback()))) {
		return "镜像仓库需要 HTTPS 或本机 HTTP"
	}
	return "镜像仓库地址或命名空间无效"
}

func safeRegistryCredentialError(cfg EnvRegistryConfiguration, secret EnvRegistryCredentialsInput, rawLen int) string {
	if rawLen > 64<<10 {
		return "镜像仓库认证配置超出上限"
	}
	if cfg.Mode == recordformat.V1().Reference.RegistryMode && strings.ContainsAny(secret.RegionalProject+secret.AccessKey, "@:/ \t\r\n\x00") {
		return "镜像仓库区域项目或访问密钥配置无效"
	}
	if strings.Contains(secret.Username, ":") {
		return "仓库认证字段无效"
	}
	if cfg.CACertPEM != "" && oci.ValidateRegistryCACert(cfg.CACertPEM) != nil {
		return safeRegistryCACertError(cfg.CACertPEM)
	}
	return "镜像仓库凭据无效"
}

func RegistryCredentialsWire(cfg EnvRegistryConfiguration, secret EnvRegistryCredentialsInput) (string, error) {
	for _, value := range []string{secret.Username, secret.Password, secret.Token, secret.RegionalProject, secret.AccessKey, secret.SecretKey} {
		if len(value) > 4096 || strings.ContainsAny(value, "\r\n\x00") {
			return "", newEnvValidationError("credentials", "镜像仓库凭据无效")
		}
	}
	fields := map[string]any{"tokenRealm": cfg.TokenRealm}
	if cfg.CACertPEM != "" {
		fields["caCertPem"] = cfg.CACertPEM
	}
	if cfg.AllowInsecureHTTP {
		fields["allowInsecureHttp"] = true
	}
	valid := false
	switch cfg.Mode {
	case "anonymous":
		valid = secret == EnvRegistryCredentialsInput{}
	case "basic":
		valid = secret.Username != "" && secret.Password != "" && secret.Token == "" && secret.RegionalProject == "" && secret.AccessKey == "" && secret.SecretKey == ""
		fields["username"], fields["password"] = secret.Username, secret.Password
	case "bearer":
		valid = secret.Token != "" && !strings.ContainsAny(secret.Token, " \t") && secret.Username == "" && secret.Password == "" && secret.RegionalProject == "" && secret.AccessKey == "" && secret.SecretKey == ""
		fields["token"] = secret.Token
	case recordformat.V1().Reference.RegistryMode:
		valid = secret.RegionalProject != "" && secret.AccessKey != "" && secret.SecretKey != "" && secret.Username == "" && secret.Password == "" && secret.Token == ""
		fields["regionalProject"], fields["accessKey"], fields["secretKey"] = secret.RegionalProject, secret.AccessKey, secret.SecretKey
	}
	if !valid {
		return "", newEnvValidationError("credentials", "请填写所选仓库认证方式所需的凭据")
	}
	target := delivwire.RegistryTarget{URL: cfg.URL, Namespace: cfg.Namespace}
	u, err := url.Parse(cfg.URL)
	if err != nil {
		return "", newEnvValidationError("url", "镜像仓库地址无效")
	}
	raw, err := json.Marshal(map[string]map[string]any{u.Host: fields})
	if err != nil {
		return "", newEnvValidationError("credentials", "镜像仓库凭据格式无效")
	}
	if err := oci.ValidRegistryCredential(target, string(raw)); err != nil {
		return "", newEnvValidationError("credentials", safeRegistryCredentialError(cfg, secret, len(raw)))
	}
	return string(raw), nil
}

func (s *Service) RegistryDeliveryOptions() delivwire.Options {
	opts := s.Delivery
	env := s.LegacyProject()
	rootEnv := env
	if s.RootLegacyProject != nil {
		rootEnv = s.RootLegacyProject()
	}
	defaults := opts
	if s.RootDeliveryOptions != nil {
		defaults = s.RootDeliveryOptions()
	}
	if strings.TrimSpace(opts.ObjectStoreCacheRoot) == "" {
		opts.ObjectStoreCacheRoot = defaults.ObjectStoreCacheRoot
	}
	opts.ResolveDeliveryStorage = func(ctx context.Context, tx *sql.Tx) (delivwire.DeliveryStorageSettings, bool) {
		return ResolveDeliveryStorage(ctx, s.controlQuerier(tx), env)
	}
	opts.ResolveRegistry = func(ctx context.Context, tx *sql.Tx) (delivwire.EnvironmentRegistry, error) {
		row, err := readRegisteredRegistry(tx.QueryRowContext(ctx, selectEnvironmentRegistry, env))
		if errors.Is(err, sql.ErrNoRows) {
			if reg, _, ok := ResolveOCIRegistry(ctx, s.controlQuerier(tx), s.credentialKey(), env); ok {
				return reg, nil
			}
			if rootEnv != env {
				return delivwire.EnvironmentRegistry{}, nil
			}
			return delivwire.EnvironmentRegistry{
				Target:            delivwire.RegistryTarget{URL: defaults.KittingRegistryURL, Namespace: defaults.KittingRegistryNamespace},
				CACertPEM:         defaults.KittingRegistryCACertPEM,
				AllowInsecureHTTP: defaults.KittingRegistryAllowInsecureHTTP,
				Credentials:       func(delivwire.RegistryTarget) (string, error) { return defaults.KittingRegistryAuth, nil },
			}, nil
		}
		if err != nil {
			return delivwire.EnvironmentRegistry{}, err
		}
		target := delivwire.RegistryTarget{URL: row.URL, Namespace: row.Namespace}
		return delivwire.EnvironmentRegistry{
			Target:            target,
			CACertPEM:         row.CACertPEM,
			AllowInsecureHTTP: row.AllowInsecureHTTP,
			Credentials: func(actual delivwire.RegistryTarget) (string, error) {
				if target != actual {
					return "", nil
				}
				if row.Mode == "anonymous" {
					return RegistryCredentialsWire(row.EnvRegistryConfiguration, EnvRegistryCredentialsInput{})
				}
				clear, err := keyring.OpenCredential(opts.CredentialKey, registrySecretBinding(env, row.EnvRegistryConfiguration), row.sealed)
				if err != nil {
					return "", errors.New("无法解密当前环境镜像仓库凭据")
				}
				return clear, nil
			}}, nil
	}
	return opts
}
