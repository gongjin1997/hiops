package oci

import (
	"errors"
	"net"
	"net/url"
	"strings"

	"hiops/internal/delivery/wire"
)

func NormalizeRegistryTarget(base, namespace string) (wire.RegistryTarget, error) {
	return NormalizeRegistryTargetWithOptions(base, namespace, false)
}

func NormalizeRegistryTargetWithOptions(base, namespace string, allowInsecureHTTP bool) (wire.RegistryTarget, error) {
	base, namespace = strings.TrimSpace(base), strings.TrimSpace(namespace)
	if base == "" || len(base) > 1024 || len(namespace) > 255 || !registryRepository.MatchString(namespace+"/image") {
		return wire.RegistryTarget{}, errors.New("镜像仓库地址或命名空间无效")
	}
	if !strings.Contains(base, "://") {
		base = "https://" + base
	}
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" ||
		u.RawPath != "" || (u.Path != "" && u.Path != "/") || strings.HasSuffix(u.Host, ":") {
		return wire.RegistryTarget{}, errors.New("镜像仓库需要有效的根地址")
	}
	ip := net.ParseIP(u.Hostname())
	u.Host = strings.ToLower(u.Host)
	if u.Scheme != "https" && !(u.Scheme == "http" && (allowInsecureHTTP || u.Hostname() == "localhost" || ip.IsLoopback())) {
		return wire.RegistryTarget{}, errors.New("镜像仓库需要 HTTPS 或本机 HTTP")
	}
	u.Path = ""
	return wire.RegistryTarget{URL: u.String(), Namespace: namespace}, nil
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

func ValidRegistryCredential(target wire.RegistryTarget, raw string) error {
	u, err := url.Parse(target.URL)
	if err != nil {
		return err
	}
	_, err = RegistryLogin(u.Host, raw)
	return err
}
