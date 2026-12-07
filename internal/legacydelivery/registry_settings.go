package legacydelivery

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/url"
	"strings"
)

// RegistryTarget identifies the endpoint and namespace covered by a registration.
type RegistryTarget struct {
	URL, Namespace string
}

// EnvironmentRegistry carries the public default and a lazy, scope-checked
// credential lookup. Parse and queue operations can use it without secrets.
type EnvironmentRegistry struct {
	Target            RegistryTarget
	CACertPEM         string
	AllowInsecureHTTP bool
	Credentials       func(RegistryTarget) (string, error)
}

func NormalizeRegistryTarget(base, namespace string) (RegistryTarget, error) {
	return NormalizeRegistryTargetWithOptions(base, namespace, false)
}

func NormalizeRegistryTargetWithOptions(base, namespace string, allowInsecureHTTP bool) (RegistryTarget, error) {
	base, namespace = strings.TrimSpace(base), strings.TrimSpace(namespace)
	if base == "" || len(base) > 1024 || len(namespace) > 255 || !registryRepository.MatchString(namespace+"/image") {
		return RegistryTarget{}, errors.New("镜像仓库地址或命名空间无效")
	}
	if !strings.Contains(base, "://") {
		base = "https://" + base
	}
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" ||
		u.RawPath != "" || (u.Path != "" && u.Path != "/") || strings.HasSuffix(u.Host, ":") {
		return RegistryTarget{}, errors.New("镜像仓库需要有效的根地址")
	}
	ip := net.ParseIP(u.Hostname())
	u.Host = strings.ToLower(u.Host)
	if u.Scheme != "https" && !(u.Scheme == "http" && (allowInsecureHTTP || u.Hostname() == "localhost" || ip.IsLoopback())) {
		return RegistryTarget{}, errors.New("镜像仓库需要 HTTPS 或本机 HTTP")
	}
	u.Path = ""
	return RegistryTarget{URL: u.String(), Namespace: namespace}, nil
}

func NormalizeRegistryRealm(raw string) (string, error) {
	return NormalizeRegistryRealmWithOptions(raw, false)
}

func NormalizeRegistryRealmWithOptions(raw string, allowInsecureHTTP bool) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 1024 || !validRegistryRealmWithHTTP(u, allowInsecureHTTP) || u.RawQuery != "" || u.ForceQuery || u.Opaque != "" {
		return "", errors.New("镜像仓库固定令牌地址无效")
	}
	u.Host = strings.ToLower(u.Host)
	return u.String(), nil
}

func ValidRegistryCredential(target RegistryTarget, raw string) error {
	u, err := url.Parse(target.URL)
	if err != nil {
		return err
	}
	_, err = registryLogin(u.Host, raw)
	return err
}

func (o Options) environmentRegistry(ctx context.Context, tx *sql.Tx) (EnvironmentRegistry, error) {
	if o.ResolveRegistry != nil {
		return o.ResolveRegistry(ctx, tx)
	}
	return EnvironmentRegistry{
		Target:            RegistryTarget{URL: o.KittingRegistryURL, Namespace: o.KittingRegistryNamespace},
		CACertPEM:         o.KittingRegistryCACertPEM,
		AllowInsecureHTTP: o.KittingRegistryAllowInsecureHTTP,
		Credentials:       func(RegistryTarget) (string, error) { return o.KittingRegistryAuth, nil },
	}, nil
}

func (r EnvironmentRegistry) RuleValues() object {
	host := strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(r.Target.URL, "https://"), "http://"), "/")
	return object{"imageRepo": host, "imageOrga": r.Target.Namespace}
}

func pinKittingRegistry(meta object, target RegistryTarget) {
	if target.URL != "" && target.Namespace != "" {
		meta["registryURL"], meta["registryNamespace"] = target.URL, target.Namespace
	}
}
