package legacydelivery

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type registryAuthentication struct {
	Token, Username, Password string
	TokenRealm                string
	CACertPEM                 string `json:"caCertPem,omitempty"`
	AllowInsecureHTTP         bool   `json:"allowInsecureHttp,omitempty"`
}

type registryCredentials struct {
	registryAuthentication
	RegionalProject, AccessKey, SecretKey string
}

func registryLogin(host, raw string) (registryAuthentication, error) {
	var a registryAuthentication
	if raw == "" {
		return a, nil
	}
	if len(raw) > 64<<10 {
		return a, errors.New("镜像仓库认证配置超出上限")
	}
	var entries map[string]registryCredentials
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		return a, errors.New("镜像仓库认证配置无效")
	}
	creds := entries[host]
	a = creds.registryAuthentication
	if creds.AccessKey != "" || creds.SecretKey != "" || creds.RegionalProject != "" {
		if a.Token != "" || a.Username != "" || a.Password != "" || creds.AccessKey == "" || creds.SecretKey == "" || creds.RegionalProject == "" ||
			strings.ContainsAny(creds.RegionalProject+creds.AccessKey, "@:/ \t\r\n\x00") {
			return registryAuthentication{}, errors.New("SWR 区域项目或访问密钥配置无效")
		}
		key := hmac.New(sha256.New, []byte(creds.SecretKey))
		key.Write([]byte(creds.AccessKey))
		a.Username = creds.RegionalProject + "@" + creds.AccessKey
		a.Password = hex.EncodeToString(key.Sum(nil))
	}
	if strings.ContainsAny(a.Username+a.Token+a.Password, "\r\n\x00") || strings.Contains(a.Username, ":") ||
		a.Token != "" && (a.Username != "" || a.Password != "") || a.Username == "" && a.Password != "" {
		return registryAuthentication{}, errors.New("仓库认证字段无效")
	}
	if a.TokenRealm != "" {
		realm, e := url.Parse(a.TokenRealm)
		if e != nil || !validRegistryRealmWithHTTP(realm, a.AllowInsecureHTTP) || realm.RawQuery != "" {
			return registryAuthentication{}, errors.New("登记的仓库令牌端点无效")
		}
	}
	if err := ValidateRegistryCACert(a.CACertPEM); err != nil {
		return registryAuthentication{}, err
	}
	return a, nil
}

// ValidateRegistryCACert verifies an optional PEM-encoded CA certificate bundle
// used to trust private Harbor / OCI registries signed by an internal CA.
func ValidateRegistryCACert(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if len(raw) > 64<<10 {
		return errors.New("镜像仓库自签 CA 证书超出长度上限")
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(raw)) {
		return errors.New("镜像仓库自签 CA 证书格式无效")
	}
	return nil
}

func registryHTTPClient(caCertPEM string) (*http.Client, error) {
	caCertPEM = strings.TrimSpace(caCertPEM)
	client := &http.Client{
		Timeout:       120 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	if caCertPEM == "" {
		return client, nil
	}
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	if !pool.AppendCertsFromPEM([]byte(caCertPEM)) {
		return nil, errors.New("镜像仓库自签 CA 证书格式无效")
	}
	base, ok := http.DefaultTransport.(*http.Transport)
	var tr *http.Transport
	if ok {
		tr = base.Clone()
	} else {
		tr = &http.Transport{}
	}
	tr.TLSClientConfig = &tls.Config{
		RootCAs:    pool,
		MinVersion: tls.VersionTLS12,
	}
	client.Transport = tr
	return client, nil
}

func validRegistryRealm(u *url.URL) bool {
	return validRegistryRealmWithHTTP(u, false)
}

func validRegistryRealmWithHTTP(u *url.URL, allowInsecureHTTP bool) bool {
	if u == nil || u.Hostname() == "" || u.Path == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	if u.Scheme == "http" {
		return allowInsecureHTTP || u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()
	}
	return false
}

// Split HTTP challenges outside quoted strings. A scope's pull,push value
// contains a comma; blindly splitting the header would change its permissions.
func bearerChallenge(headers []string) (map[string]string, bool) {
	for _, header := range headers {
		var parts []string
		start := 0
		quoted, escaped := false, false
		for i, ch := range header {
			switch {
			case escaped:
				escaped = false
			case ch == '\\' && quoted:
				escaped = true
			case ch == '"':
				quoted = !quoted
			case ch == ',' && !quoted:
				parts = append(parts, strings.TrimSpace(header[start:i]))
				start = i + 1
			}
		}
		if quoted || escaped {
			continue
		}
		parts = append(parts, strings.TrimSpace(header[start:]))
		var attrs map[string]string
		for _, part := range parts {
			if i := strings.IndexAny(part, " \t"); i > 0 && !strings.Contains(part[:i], "=") && !strings.HasPrefix(strings.TrimSpace(part[i:]), "=") {
				if attrs != nil {
					return attrs, attrs["realm"] != ""
				}
				if !strings.EqualFold(part[:i], "Bearer") {
					continue
				}
				attrs = map[string]string{}
				part = strings.TrimSpace(part[i:])
			}
			if attrs == nil {
				continue
			}
			key, value, ok := strings.Cut(part, "=")
			if !ok {
				return nil, false
			}
			key = strings.ToLower(strings.TrimSpace(key))
			value = strings.TrimSpace(value)
			if strings.HasPrefix(value, "\"") {
				s, e := strconv.Unquote(value)
				if e != nil {
					return nil, false
				}
				value = s
			}
			if _, exists := attrs[key]; exists || key == "" || strings.ContainsAny(value, "\r\n\x00") {
				return nil, false
			}
			attrs[key] = value
		}
		if attrs != nil {
			return attrs, attrs["realm"] != ""
		}
	}
	return nil, false
}

func (r *kittingImageRegistry) exchangeRegistryToken(ctx context.Context, challenge map[string]string) (string, error) {
	realm, err := url.Parse(challenge["realm"])
	if err != nil || !validRegistryRealmWithHTTP(realm, r.allowInsecureHTTP) || realm.RawQuery != "" {
		return "", errors.New("镜像仓库返回的令牌端点无效")
	}
	allowed := realm.Scheme == r.base.Scheme && strings.EqualFold(realm.Host, r.base.Host)
	if r.auth.TokenRealm != "" {
		allowed = realm.String() == r.auth.TokenRealm
	}
	if !allowed {
		return "", errors.New("镜像仓库的令牌端点不属于登记来源")
	}
	scope := challenge["scope"]
	if scope == "" {
		scope = "repository:" + r.repo + ":pull,push"
	}
	parts := strings.Split(scope, ":")
	if len(parts) != 3 || parts[0] != "repository" || parts[1] != r.repo {
		return "", errors.New("镜像仓库请求了目标之外的令牌范围")
	}
	for _, action := range strings.Split(parts[2], ",") {
		if action != "pull" && action != "push" {
			return "", errors.New("镜像仓库令牌权限无效")
		}
	}
	query := realm.Query()
	query.Set("scope", scope)
	if s := challenge["service"]; s != "" {
		query.Set("service", s)
	}
	if r.auth.Username != "" {
		query.Set("account", r.auth.Username)
	}
	realm.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, "GET", realm.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	if r.auth.Username != "" {
		req.SetBasicAuth(r.auth.Username, r.auth.Password)
	}
	resp, err := r.client.Do(req)
	if err != nil {
		return "", errors.New("无法连接已登记的仓库令牌服务")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", errors.New("仓库令牌服务没有确认认证")
	}
	var out struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (64<<10)+1))
	if err != nil || len(data) > 64<<10 || json.Unmarshal(data, &out) != nil {
		return "", errors.New("仓库令牌响应格式错误")
	}
	if out.Token == "" {
		out.Token = out.AccessToken
	}
	if out.Token == "" || len(out.Token) > 32<<10 || strings.ContainsAny(out.Token, " \t\r\n\x00") {
		return "", errors.New("仓库未返回有效的访问令牌")
	}
	return out.Token, nil
}
