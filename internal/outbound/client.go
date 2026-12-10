package outbound

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// Purpose identifies what one outbound client or dialer is used for.
// Only platform-level registered infrastructure endpoints (queried via PlatformPurpose
// from platform-scope configs or startup settings) are exempted from strict mode.
// Environment-level configs and user-supplied targets NEVER self-register (方案 3.9 / 问题 24).
type Purpose struct {
	Name            string
	PlatformPurpose string
	Registered      []string
	RegisteredFunc  func(context.Context) []string
	UserSupplied    bool
}

type clientOptions struct {
	tlsConfig           *tls.Config
	disableCompression  bool
	disableKeepAlives   bool
	idleConnTimeout     time.Duration
	maxIdleConnsPerHost int
	useLastResponse     bool
	maxRedirects        int
	customTransport     http.RoundTripper
}

// ClientOption customizes a purpose-scoped outbound HTTP client.
type ClientOption func(*clientOptions)

// WithTLSConfig sets a custom TLS config (e.g. private CA for OCI registry).
func WithTLSConfig(cfg *tls.Config) ClientOption {
	return func(o *clientOptions) { o.tlsConfig = cfg }
}

// WithDisableCompression disables automatic gzip decoding on the transport.
func WithDisableCompression(v bool) ClientOption {
	return func(o *clientOptions) { o.disableCompression = v }
}

// WithDisableKeepAlives disables HTTP keep-alive connection reuse.
func WithDisableKeepAlives(v bool) ClientOption {
	return func(o *clientOptions) { o.disableKeepAlives = v }
}

// WithIdleConnTimeout sets IdleConnTimeout on the transport.
func WithIdleConnTimeout(d time.Duration) ClientOption {
	return func(o *clientOptions) { o.idleConnTimeout = d }
}

// WithMaxIdleConnsPerHost sets MaxIdleConnsPerHost on the transport.
func WithMaxIdleConnsPerHost(n int) ClientOption {
	return func(o *clientOptions) { o.maxIdleConnsPerHost = n }
}

// WithUseLastResponse returns 3xx responses directly without following redirects
// (used by S3/registry/gateway clients that inspect redirect responses themselves).
func WithUseLastResponse() ClientOption {
	return func(o *clientOptions) { o.useLastResponse = true }
}

// WithMaxRedirects allows up to n redirects when each redirect target passes
// the exact same purpose policy check (default 0: redirects refused).
func WithMaxRedirects(n int) ClientOption {
	return func(o *clientOptions) { o.maxRedirects = n }
}

// WithCustomTransport replaces the underlying RoundTripper (intended solely for
// explicit test-injected transports such as httptest TLS fixtures).
func WithCustomTransport(tr http.RoundTripper) ClientOption {
	return func(o *clientOptions) { o.customTransport = tr }
}

type registeredEndpointKey struct{}

func isRegisteredEndpoint(ctx context.Context, staticSet map[string]bool, purpose Purpose, addr string) bool {
	norm := strings.ToLower(strings.TrimSpace(addr))
	if norm == "" {
		return false
	}
	if staticSet[norm] {
		return true
	}
	matchRaw := func(raws []string) bool {
		for _, raw := range raws {
			ep := EndpointFromURL(raw)
			if ep == "" {
				ep = strings.ToLower(strings.TrimSpace(raw))
			}
			if ep != "" && ep == norm {
				return true
			}
		}
		return false
	}
	if purpose.RegisteredFunc != nil && matchRaw(purpose.RegisteredFunc(ctx)) {
		return true
	}
	if purpose.PlatformPurpose != "" && matchRaw(platformRegisteredEndpoints(ctx, purpose.PlatformPurpose)) {
		return true
	}
	return false
}

func resolvePolicyFor(ctx context.Context, cache *Cache) Policy {
	if cache != nil {
		return cache.Policy(ctx)
	}
	return DefaultPolicy(ctx)
}

func checkPurposeAddr(ctx context.Context, cache *Cache, purpose Purpose, registered bool, addr netip.Addr) error {
	var policy Policy
	switch {
	case registered:
		// Registered infrastructure endpoint: only always-denied addresses are refused.
		policy = Policy{}
	case purpose.UserSupplied:
		policy = resolvePolicyFor(ctx, cache)
		policy.Strict = true
	default:
		policy = resolvePolicyFor(ctx, cache)
	}
	if err := policy.Check(addr); err != nil {
		if purpose.Name != "" {
			return fmt.Errorf("%s：%w", purpose.Name, err)
		}
		return err
	}
	return nil
}

// CheckPurposeURL validates a raw URL before sending an outbound request under
// the given purpose (resolving DNS and enforcing strict mode for UserSupplied targets).
func CheckPurposeURL(ctx context.Context, cache *Cache, purpose Purpose, rawURL string) error {
	return checkPurposeURL(ctx, cache, purpose, rawURL, false)
}

// CheckPurposeURLForSave validates a raw URL when persisting an administrator-configured
// infrastructure endpoint (e.g. object store, OCI registry, or gateway upstream).
// It enforces scheme/host rules, immediately rejects literal forbidden IPs and any
// resolvable hostnames pointing to forbidden IPs, while allowing unresolvable hostnames
// to be saved so air-gapped or pre-provisioned endpoints can be configured; dial-time
// checks via NewClient/CheckPurposeURL still strictly resolve and validate before connecting.
func CheckPurposeURLForSave(ctx context.Context, cache *Cache, purpose Purpose, rawURL string) error {
	return checkPurposeURL(ctx, cache, purpose, rawURL, true)
}

func checkPurposeURL(ctx context.Context, cache *Cache, purpose Purpose, rawURL string, allowUnresolvedHost bool) error {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return fmt.Errorf("%w：URL不能为空", ErrDenied)
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("%w：URL格式不合法: %s", ErrDenied, trimmed)
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("%w：仅允许http/https协议，当前协议: %s", ErrDenied, u.Scheme)
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return fmt.Errorf("%w：URL主机地址为空: %s", ErrDenied, trimmed)
	}
	staticSet := buildRegisteredSet(purpose.Registered)
	ep := EndpointFromURL(trimmed)
	registered := isRegisteredEndpoint(ctx, staticSet, purpose, ep)

	var ips []net.IP
	if parsed := net.ParseIP(host); parsed != nil {
		ips = []net.IP{parsed}
	} else {
		ips, err = resolveOutboundHost(ctx, host, nil)
		if err != nil || len(ips) == 0 {
			if allowUnresolvedHost && !purpose.UserSupplied {
				return nil
			}
			return fmt.Errorf("%w：无法解析主机地址: %s", ErrDenied, host)
		}
	}
	for _, ip := range ips {
		addr, ok := netip.AddrFromSlice(ip)
		if !ok {
			return fmt.Errorf("%w：无法识别的地址 %s", ErrDenied, ip.String())
		}
		if err := checkPurposeAddr(ctx, cache, purpose, registered, addr); err != nil {
			return err
		}
	}
	return nil
}

func buildRegisteredSet(entries []string) map[string]bool {
	out := make(map[string]bool, len(entries))
	for _, raw := range entries {
		ep := EndpointFromURL(raw)
		if ep == "" {
			ep = strings.ToLower(strings.TrimSpace(raw))
		}
		if ep != "" {
			out[ep] = true
		}
	}
	return out
}

// DialContext builds a purpose-scoped dialer function enforcing the outbound
// policy on every resolved IP address at dial time (used by HTTP clients, LDAP,
// and SQL step database connectors).
func DialContext(cache *Cache, purpose Purpose, timeout time.Duration) func(ctx context.Context, network, addr string) (net.Conn, error) {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	staticSet := buildRegisteredSet(purpose.Registered)

	dialer := &net.Dialer{
		Timeout:   timeout,
		KeepAlive: 30 * time.Second,
		ControlContext: func(ctx context.Context, _, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return fmt.Errorf("%w：无法识别的地址 %s", ErrDenied, address)
			}
			registered := ctx.Value(registeredEndpointKey{}) != nil
			return checkPurposeAddr(ctx, cache, purpose, registered, ap.Addr())
		},
	}

	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		registered := isRegisteredEndpoint(ctx, staticSet, purpose, addr)
		if registered {
			ctx = context.WithValue(ctx, registeredEndpointKey{}, true)
		}
		// If a deterministic DNS resolver override is installed (tests), validate its
		// resolved IPs directly before dialing them.
		outboundLookupMu.RLock()
		customLookup := outboundLookupHost
		outboundLookupMu.RUnlock()
		if customLookup != nil {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("%w：无效的目标地址: %s", ErrDenied, addr)
			}
			var ips []net.IP
			if ip := net.ParseIP(host); ip != nil {
				ips = []net.IP{ip}
			} else {
				ips, err = customLookup(ctx, host)
				if err != nil || len(ips) == 0 {
					return nil, fmt.Errorf("%w：无法解析主机地址: %s", ErrDenied, host)
				}
			}
			for _, ip := range ips {
				parsed, ok := netip.AddrFromSlice(ip)
				if !ok {
					return nil, fmt.Errorf("%w：无法识别的地址 %s", ErrDenied, ip.String())
				}
				if err := checkPurposeAddr(ctx, cache, purpose, registered, parsed); err != nil {
					return nil, err
				}
			}
			var lastErr error
			for _, ip := range ips {
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			return nil, lastErr
		}
		return dialer.DialContext(ctx, network, addr)
	}
}

// NewClient constructs a purpose-scoped outbound HTTP client (方案 3.9, P4-15).
// It never uses HTTP proxies, never follows redirects unless explicitly enabled
// with re-validation, and checks every resolved IP address at dial time.
func NewClient(cache *Cache, purpose Purpose, timeout time.Duration, opts ...ClientOption) *http.Client {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	var cfg clientOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	dialContext := DialContext(cache, purpose, timeout)

	tlsCfg := cfg.tlsConfig
	if tlsCfg == nil {
		tlsCfg = &tls.Config{MinVersion: tls.VersionTLS12}
	} else {
		tlsCfg = tlsCfg.Clone()
		if tlsCfg.MinVersion == 0 {
			tlsCfg.MinVersion = tls.VersionTLS12
		}
	}

	var transport http.RoundTripper
	if cfg.customTransport != nil {
		transport = cfg.customTransport
	} else {
		tr := &http.Transport{
			Proxy:                  nil,
			DialContext:            dialContext,
			TLSClientConfig:        tlsCfg,
			TLSHandshakeTimeout:    timeout,
			ResponseHeaderTimeout:  timeout,
			MaxResponseHeaderBytes: 64 << 10,
			DisableCompression:     cfg.disableCompression,
			DisableKeepAlives:      cfg.disableKeepAlives,
		}
		if cfg.idleConnTimeout > 0 {
			tr.IdleConnTimeout = cfg.idleConnTimeout
		}
		if cfg.maxIdleConnsPerHost > 0 {
			tr.MaxIdleConnsPerHost = cfg.maxIdleConnsPerHost
		}
		transport = tr
	}

	checkRedirect := func(req *http.Request, via []*http.Request) error {
		if cfg.useLastResponse {
			return http.ErrUseLastResponse
		}
		if cfg.maxRedirects <= 0 {
			return ErrRedirect
		}
		if len(via) >= cfg.maxRedirects {
			return fmt.Errorf("%w：重定向次数过多", ErrRedirect)
		}
		if err := CheckPurposeURL(req.Context(), cache, purpose, req.URL.String()); err != nil {
			return fmt.Errorf("重定向目标被出站安全策略拦截: %w", err)
		}
		return nil
	}

	return &http.Client{
		Timeout:       timeout,
		Transport:     transport,
		CheckRedirect: checkRedirect,
	}
}
