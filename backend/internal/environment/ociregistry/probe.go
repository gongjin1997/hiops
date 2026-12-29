package ociregistry

import (
	"context"
	"errors"
	"hiops/internal/outbound"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

type probe struct {
	base              *url.URL
	auth              RegistryAuthentication
	allowInsecureHTTP bool
	client            *http.Client
}

// get answers one bearer challenge when the registration has no fixed token.
func (p *probe) get(ctx context.Context, target *url.URL) (int, error) {
	status, headers, err := p.request(ctx, target, p.auth.Token)
	if err != nil || status != http.StatusUnauthorized || p.auth.Token != "" {
		return status, err
	}
	challenge, ok := bearerChallenge(headers.Values("WWW-Authenticate"))
	if !ok {
		return status, nil
	}
	token, err := p.exchangeToken(ctx, challenge)
	if err != nil {
		return status, err
	}
	status, _, err = p.request(ctx, target, token)
	return status, err
}

func (p *probe) request(ctx context.Context, target *url.URL, bearer string) (int, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return 0, nil, errors.New("无法建立镜像仓库请求")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	} else if p.auth.Username != "" {
		req.SetBasicAuth(p.auth.Username, p.auth.Password)
	}
	res, err := p.client.Do(req)
	// The full error names addresses. Only the two causes that an administrator
	// can act on are passed on.
	for _, cause := range []error{outbound.ErrDenied, context.DeadlineExceeded} {
		if errors.Is(err, cause) {
			return 0, nil, cause
		}
	}
	if err != nil {
		return 0, nil, errors.New("无法连接镜像仓库")
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
	return res.StatusCode, res.Header, nil
}

// ProbeRegistry executes a live /v2/ ping (including bearer/basic authentication
// handshake when configured) against the specified OCI registry endpoint.
func ProbeRegistry(ctx context.Context, base, credentials, caCertPEM string, allowInsecureHTTP bool) error {
	if !strings.Contains(base, "://") {
		base = "https://" + base
	}
	endpoint, err := url.Parse(strings.TrimSpace(base))
	if err != nil || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.RawQuery != "" ||
		endpoint.Fragment != "" || (endpoint.Path != "" && endpoint.Path != "/") {
		return errors.New("镜像仓库登记配置无效")
	}
	auth, err := RegistryLogin(endpoint.Host, credentials)
	if err != nil {
		return err
	}
	allowHTTP := allowInsecureHTTP || auth.AllowInsecureHTTP
	effectiveCA := strings.TrimSpace(caCertPEM)
	if effectiveCA == "" {
		effectiveCA = strings.TrimSpace(auth.CACertPEM)
	}
	ip := net.ParseIP(endpoint.Hostname())
	if endpoint.Scheme != "https" && !(endpoint.Scheme == "http" && (allowHTTP || endpoint.Hostname() == "localhost" || (ip != nil && ip.IsLoopback()))) {
		return errors.New("镜像仓库需要 HTTPS 或本机 HTTP")
	}
	client, err := RegistryHTTPClient(effectiveCA)
	if err != nil {
		return err
	}
	registry := &probe{
		base:              endpoint,
		auth:              auth,
		allowInsecureHTTP: allowHTTP,
		client:            client,
	}
	target := endpoint.ResolveReference(&url.URL{Path: "/v2/"})
	status, err := registry.get(ctx, target)
	if err != nil {
		return err
	}
	if status == http.StatusOK {
		return nil
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		return errors.New("镜像仓库认证失败（HTTP " + strconv.Itoa(status) + "）")
	}
	return errors.New("镜像仓库连通性测试失败（HTTP " + strconv.Itoa(status) + "）")
}
