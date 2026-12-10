package environment

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"hiops/internal/delivery"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/keyring"
	"hiops/internal/outbound"
	"hiops/internal/store"
)

const environmentRegistrySchema = `
CREATE TABLE ` + store.LegacyTablePrefix + `environment_registry (
 environment_id text PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
 registry_url text NOT NULL, registry_namespace text NOT NULL, token_realm text NOT NULL,
 auth_mode text NOT NULL CHECK (auth_mode IN ('anonymous','basic','bearer','` + httpx.LegacyRegistryAuthSigned + `')),
 sealed_credentials bytea,
 revision integer NOT NULL CHECK (revision>0),
 CHECK ((auth_mode='anonymous' AND sealed_credentials IS NULL) OR (auth_mode<>'anonymous' AND sealed_credentials IS NOT NULL))
);
`

const environmentRegistryPrivateTLSSchema = `
ALTER TABLE ` + store.LegacyTablePrefix + `environment_registry ADD COLUMN IF NOT EXISTS ca_cert_pem text NOT NULL DEFAULT '';
ALTER TABLE ` + store.LegacyTablePrefix + `environment_registry ADD COLUMN IF NOT EXISTS allow_insecure_http boolean NOT NULL DEFAULT false;
`

type registryConfiguration struct {
	URL               string `json:"url"`
	Namespace         string `json:"namespace"`
	TokenRealm        string `json:"tokenRealm"`
	Mode              string `json:"mode"`
	CACertPEM         string `json:"caCertPem,omitempty"`
	AllowInsecureHTTP bool   `json:"allowInsecureHttp,omitempty"`
}
type registrySettingsView struct {
	registryConfiguration
	Revision       int    `json:"revision"`
	HasCredentials bool   `json:"hasCredentials"`
	Source         string `json:"source"`
}
type registrySecret struct {
	Username        string `json:"username,omitempty"`
	Password        string `json:"password,omitempty"`
	Token           string `json:"token,omitempty"`
	RegionalProject string `json:"regionalProject,omitempty"`
	AccessKey       string `json:"accessKey,omitempty"`
	SecretKey       string `json:"secretKey,omitempty"`
}
type registrySettingsInput struct {
	registryConfiguration
	Revision    *int            `json:"revision"`
	Credentials *registrySecret `json:"credentials"`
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
FROM ` + store.LegacyTablePrefix + `environment_registry WHERE environment_id=$1`

func registrySecretBinding(env string, cfg registryConfiguration) string {
	parts := []string{httpx.LegacyRegistryAADPrefix, env, cfg.URL, cfg.Namespace, cfg.TokenRealm, cfg.Mode}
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

func (s *Service) installedRegistry(env string) registrySettingsView {
	if _, view, ok := ResolveOCIRegistry(context.Background(), s.controlDB(), s.credentialKey(), env); ok {
		return view
	}
	view := registrySettingsView{Source: "unset"}
	if env != s.legacyProject() || s.Delivery.KittingRegistryURL == "" {
		return view
	}
	target, err := delivery.NormalizeRegistryTargetWithOptions(s.Delivery.KittingRegistryURL, s.Delivery.KittingRegistryNamespace, s.Delivery.KittingRegistryAllowInsecureHTTP)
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
	s.registerDeclared(m, httpx.RouteSpec{Method: "GET", Pattern: endpoint, Permission: iam.PermEnvSettingsWrite, PlatformPermission: iam.PermSystemEnvironmentRead, Scope: httpx.ScopeEnvironment, EnvParam: "env", DenyStatus: 404}, s.readRegistrySettings)
	s.registerDeclared(m, httpx.RouteSpec{Method: "PUT", Pattern: endpoint, Permission: iam.PermEnvSettingsWrite, PlatformPermission: iam.PermSystemEnvironmentWrite, Scope: httpx.ScopeEnvironment, EnvParam: "env", DenyStatus: 404}, s.writeRegistrySettings)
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
		writeJSON(w, 200, s.installedRegistry(env))
	case err != nil:
		internalError(w, err)
	default:
		writeJSON(w, 200, row.registrySettingsView)
	}
}

func (s *Service) writeRegistrySettings(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actor(w, r)
	if !ok {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	var in registrySettingsInput
	if !decodeLimit(w, r, &in, 24<<10) {
		return
	}
	if in.Revision == nil || *in.Revision < 0 {
		fail(w, 422, "需要有此环境的镜像仓库设置版本")
		return
	}
	in.CACertPEM = strings.TrimSpace(in.CACertPEM)
	if err := delivery.ValidateRegistryCACert(in.CACertPEM); err != nil {
		fail(w, 422, err.Error())
		return
	}
	target, err := delivery.NormalizeRegistryTargetWithOptions(in.URL, in.Namespace, in.AllowInsecureHTTP)
	if err != nil {
		fail(w, 422, err.Error())
		return
	}
	realm, err := delivery.NormalizeRegistryRealmWithOptions(in.TokenRealm, in.AllowInsecureHTTP)
	if err != nil {
		fail(w, 422, err.Error())
		return
	}
	regPurpose := outbound.Purpose{Name: "oci-registry", Registered: []string{target.URL, realm}}
	if err := outbound.CheckPurposeURLForSave(r.Context(), nil, regPurpose, target.URL); err != nil {
		fail(w, 422, "镜像仓库地址未通过安全策略校验："+err.Error())
		return
	}
	if realm != "" {
		if err := outbound.CheckPurposeURLForSave(r.Context(), nil, regPurpose, realm); err != nil {
			fail(w, 422, "令牌地址未通过安全策略校验："+err.Error())
			return
		}
	}
	in.URL, in.Namespace, in.TokenRealm = target.URL, target.Namespace, realm
	switch in.Mode {
	case "anonymous", "basic", "bearer", httpx.LegacyRegistryAuthSigned:
	default:
		fail(w, 422, "请选择有效的仓库认证方式")
		return
	}
	ctx, env := r.Context(), r.PathValue("env")
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		internalError(w, err)
		return
	}
	defer tx.Rollback()
	_, admin, err := lockLocalSession(r, tx, actor.ID, false)
	if err != nil {
		changeHTTP(w, err)
		return
	}
	if err = lockReleaseProject(ctx, tx, env); err != nil {
		internalError(w, err)
		return
	}
	var allowed bool
	err = tx.QueryRowContext(ctx, environmentAdministration, env, actor.ID, admin).Scan(&allowed)
	if err != nil {
		internalError(w, err)
		return
	}
	if !allowed {
		fail(w, 404, "环境不存在或尚未授权管理")
		return
	}
	// Hold the membership while a scoped admin changes repository settings.
	if !admin {
		var role string
		err = tx.QueryRowContext(ctx, `SELECT role FROM memberships WHERE project_id=$1 AND user_id=$2 FOR SHARE`, env, actor.ID).Scan(&role)
		if errors.Is(err, sql.ErrNoRows) || err == nil && role != "admin" {
			fail(w, 404, "环境不存在或尚未授权管理")
			return
		}
		if err != nil {
			internalError(w, err)
			return
		}
	}
	old, err := readRegisteredRegistry(tx.QueryRowContext(ctx, selectEnvironmentRegistry+" FOR UPDATE", env))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		internalError(w, err)
		return
	}
	if old.Revision != *in.Revision {
		fail(w, 409, "镜像仓库设置已更新，请刷新后重试")
		return
	}
	var sealed []byte
	if in.Credentials == nil && in.Mode != "anonymous" {
		if old.registryConfiguration != in.registryConfiguration || !old.HasCredentials {
			fail(w, 422, "更改仓库地址、命名空间、令牌地址或认证方式后，请重新输入凭据")
			return
		}
		sealed = old.sealed
	} else if in.Credentials != nil {
		wire, err := registryCredentialsWire(in.registryConfiguration, *in.Credentials)
		if err != nil {
			fail(w, 422, err.Error())
			return
		}
		if in.Mode != "anonymous" {
			sealed, err = keyring.SealCredential(s.Delivery.CredentialKey, registrySecretBinding(env, in.registryConfiguration), wire)
			if err != nil {
				fail(w, 422, "环境的加密密钥未配置")
				return
			}
		}
	}
	revision := old.Revision + 1
	_, err = tx.ExecContext(ctx, `INSERT INTO `+store.LegacyTablePrefix+`environment_registry (environment_id,registry_url,registry_namespace,token_realm,auth_mode,ca_cert_pem,allow_insecure_http,sealed_credentials,revision)
VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) ON CONFLICT (environment_id) DO UPDATE SET registry_url=excluded.registry_url,
registry_namespace=excluded.registry_namespace,token_realm=excluded.token_realm,auth_mode=excluded.auth_mode,ca_cert_pem=excluded.ca_cert_pem,
allow_insecure_http=excluded.allow_insecure_http,sealed_credentials=excluded.sealed_credentials,revision=excluded.revision`,
		env, in.URL, in.Namespace, in.TokenRealm, in.Mode, in.CACertPEM, in.AllowInsecureHTTP, nullableRegistryCiphertext(sealed), revision)
	if err == nil {
		err = audit(ctx, tx, env, actor.ID, "environment.registry.update", env)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		internalError(w, err)
		return
	}
	writeJSON(w, 200, registrySettingsView{registryConfiguration: in.registryConfiguration, Revision: revision, HasCredentials: len(sealed) > 0, Source: "environment"})
}

func nullableRegistryCiphertext(raw []byte) any {
	if len(raw) == 0 {
		return nil
	}
	return raw
}

func registryCredentialsWire(cfg registryConfiguration, secret registrySecret) (string, error) {
	for _, value := range []string{secret.Username, secret.Password, secret.Token, secret.RegionalProject, secret.AccessKey, secret.SecretKey} {
		if len(value) > 4096 || strings.ContainsAny(value, "\r\n\x00") {
			return "", errors.New("镜像仓库凭据无效")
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
		valid = secret == registrySecret{}
	case "basic":
		valid = secret.Username != "" && secret.Password != "" && secret.Token == "" && secret.RegionalProject == "" && secret.AccessKey == "" && secret.SecretKey == ""
		fields["username"], fields["password"] = secret.Username, secret.Password
	case "bearer":
		valid = secret.Token != "" && !strings.ContainsAny(secret.Token, " \t") && secret.Username == "" && secret.Password == "" && secret.RegionalProject == "" && secret.AccessKey == "" && secret.SecretKey == ""
		fields["token"] = secret.Token
	case httpx.LegacyRegistryAuthSigned:
		valid = secret.RegionalProject != "" && secret.AccessKey != "" && secret.SecretKey != "" && secret.Username == "" && secret.Password == "" && secret.Token == ""
		fields["regionalProject"], fields["accessKey"], fields["secretKey"] = secret.RegionalProject, secret.AccessKey, secret.SecretKey
	}
	if !valid {
		return "", errors.New("请填写所选仓库认证方式所需的凭据")
	}
	target := delivery.RegistryTarget{URL: cfg.URL, Namespace: cfg.Namespace}
	u, err := url.Parse(cfg.URL)
	if err != nil {
		return "", errors.New("镜像仓库地址无效")
	}
	raw, err := json.Marshal(map[string]map[string]any{u.Host: fields})
	if err != nil {
		return "", err
	}
	return string(raw), delivery.ValidRegistryCredential(target, string(raw))
}

func (s *Service) registryDeliveryOptions() delivery.Options {
	opts := s.Delivery
	env := s.legacyProject()
	rootEnv := env
	if s.RootLegacyProject != nil {
		rootEnv = s.RootLegacyProject()
	}
	defaults := opts
	if s.RootDeliveryOptions != nil {
		defaults = s.RootDeliveryOptions()
	}
	opts.ResolveDeliveryStorage = func(ctx context.Context, tx *sql.Tx) (delivery.DeliveryStorageSettings, bool) {
		return ResolveDeliveryStorage(ctx, s.controlQuerier(tx), env)
	}
	opts.ResolveRegistry = func(ctx context.Context, tx *sql.Tx) (delivery.EnvironmentRegistry, error) {
		row, err := readRegisteredRegistry(tx.QueryRowContext(ctx, selectEnvironmentRegistry, env))
		if errors.Is(err, sql.ErrNoRows) {
			if reg, _, ok := ResolveOCIRegistry(ctx, s.controlQuerier(tx), s.credentialKey(), env); ok {
				return reg, nil
			}
			if rootEnv != env {
				return delivery.EnvironmentRegistry{}, nil
			}
			return delivery.EnvironmentRegistry{
				Target:            delivery.RegistryTarget{URL: defaults.KittingRegistryURL, Namespace: defaults.KittingRegistryNamespace},
				CACertPEM:         defaults.KittingRegistryCACertPEM,
				AllowInsecureHTTP: defaults.KittingRegistryAllowInsecureHTTP,
				Credentials:       func(delivery.RegistryTarget) (string, error) { return defaults.KittingRegistryAuth, nil },
			}, nil
		}
		if err != nil {
			return delivery.EnvironmentRegistry{}, err
		}
		target := delivery.RegistryTarget{URL: row.URL, Namespace: row.Namespace}
		return delivery.EnvironmentRegistry{
			Target:            target,
			CACertPEM:         row.CACertPEM,
			AllowInsecureHTTP: row.AllowInsecureHTTP,
			Credentials: func(actual delivery.RegistryTarget) (string, error) {
				if target != actual {
					return "", nil
				}
				if row.Mode == "anonymous" {
					return registryCredentialsWire(row.registryConfiguration, registrySecret{})
				}
				clear, err := keyring.OpenCredential(opts.CredentialKey, registrySecretBinding(env, row.registryConfiguration), row.sealed)
				if err != nil {
					return "", errors.New("无法解密当前环境镜像仓库凭据")
				}
				return clear, nil
			}}, nil
	}
	return opts
}
