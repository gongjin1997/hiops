package outbound

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
)

var (
	cloudMetadataIPs = []net.IP{
		net.ParseIP("169.254.169.254"),
		net.ParseIP("169.254.170.2"),
		net.ParseIP("fd00:ec2::254"),
		net.ParseIP("255.255.255.255"),
	}
	extraInternalPrefixes = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("198.18.0.0/15"),
	}
	nat64Prefix = netip.MustParsePrefix("64:ff9b::/96")

	outboundLookupMu   sync.RWMutex
	outboundLookupHost func(context.Context, string) ([]net.IP, error)
)

// SetOutboundLookupHost overrides hostname resolution for outbound URL checks and
// SafeOutboundDialContext (pass nil to restore net.DefaultResolver). Intended for tests
// such as DNS rebinding verification.
func SetOutboundLookupHost(fn func(context.Context, string) ([]net.IP, error)) {
	outboundLookupMu.Lock()
	outboundLookupHost = fn
	outboundLookupMu.Unlock()
}

func resolveOutboundHost(ctx context.Context, host string, override func(context.Context, string) ([]net.IP, error)) ([]net.IP, error) {
	if override != nil {
		return override(ctx, host)
	}
	outboundLookupMu.RLock()
	custom := outboundLookupHost
	outboundLookupMu.RUnlock()
	if custom != nil {
		return custom(ctx, host)
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	res := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		res = append(res, a.IP)
	}
	return res, nil
}

// OutboundPolicy describes the live outbound SSRF protection settings
// stored in the database (系统管理 › 集成配置 › 安全).
type OutboundPolicy struct {
	Strict    bool     `json:"strictMode"`
	Allowlist []string `json:"allowlist"`
}

var (
	outboundPolicyMu       sync.RWMutex
	outboundPolicyProvider func(context.Context) OutboundPolicy
)

// SetOutboundPolicyProvider installs a live provider (typically backed by DB system_settings)
// consulted on every outbound URL check and dial-time address check.
func SetOutboundPolicyProvider(fn func(context.Context) OutboundPolicy) {
	outboundPolicyMu.Lock()
	outboundPolicyProvider = fn
	outboundPolicyMu.Unlock()
}

// SetStaticOutboundPolicy sets a fixed in-memory outbound policy (useful for tests).
func SetStaticOutboundPolicy(policy OutboundPolicy) {
	cp := OutboundPolicy{
		Strict:    policy.Strict,
		Allowlist: append([]string(nil), policy.Allowlist...),
	}
	SetOutboundPolicyProvider(func(context.Context) OutboundPolicy {
		return OutboundPolicy{
			Strict:    cp.Strict,
			Allowlist: append([]string(nil), cp.Allowlist...),
		}
	})
}

// CurrentOutboundPolicy returns the currently active outbound SSRF policy.
// Defaults to non-strict (metadata & unspecified always blocked) when unconfigured.
func CurrentOutboundPolicy(ctx context.Context) OutboundPolicy {
	outboundPolicyMu.RLock()
	fn := outboundPolicyProvider
	outboundPolicyMu.RUnlock()
	if fn == nil {
		return OutboundPolicy{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	p := fn(ctx)
	if len(p.Allowlist) > 0 {
		// An explicit allowlist always implies strict enforcement against non-whitelisted internal IPs.
		p.Strict = true
	}
	return p
}

// ParseOutboundAllowlist parses and validates a comma-separated list of IP addresses or CIDRs.
func ParseOutboundAllowlist(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []string{}, nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	seen := make(map[string]bool, len(parts))
	for _, p := range parts {
		entry := strings.TrimSpace(p)
		if entry == "" {
			continue
		}
		if err := ValidateOutboundAllowlistEntry(entry); err != nil {
			return nil, err
		}
		if !seen[entry] {
			seen[entry] = true
			out = append(out, entry)
		}
	}
	return out, nil
}

// ValidateOutboundAllowlistEntry accepts IPs, CIDRs and the three fixed
// group robot hosts. No general DNS or wildcard rules are supported.
func ValidateOutboundAllowlistEntry(entry string) error {
	entry = strings.TrimSpace(entry)
	if robotHostEntry(entry) {
		return nil
	}
	if entry == "" {
		return errors.New("出站白名单项不能为空")
	}
	if strings.Contains(entry, "/") {
		ip, _, err := net.ParseCIDR(entry)
		if err != nil {
			return fmt.Errorf("出站白名单 CIDR 格式无效: %s", entry)
		}
		if isAlwaysBlockedMetadataOrUnspecified(ip) {
			return fmt.Errorf("出站白名单不允许放行受保护地址: %s", entry)
		}
		return nil
	}
	ip := net.ParseIP(entry)
	if ip == nil {
		return fmt.Errorf("出站白名单 IP 格式无效: %s", entry)
	}
	if isAlwaysBlockedMetadataOrUnspecified(ip) {
		return fmt.Errorf("出站白名单不允许放行受保护地址: %s", entry)
	}
	return nil
}

// CheckOutboundURLPolicy enforces SSRF protection across outbound HTTP clients
// using the live DB-backed outbound policy (系统管理 › 集成配置 › 安全).
//   - Always enforces http/https scheme, non-empty host, and blocks cloud metadata IPs
//     (169.254.169.254 / 169.254.170.2 / fd00:ec2::254) plus unspecified 0.0.0.0/::.
//   - When strict mode is enabled or an allowlist is configured in system settings,
//     enforces full ValidatePublicOutboundURL against the allowlist (blocking any
//     non-whitelisted loopback/private/link-local address).
func CheckOutboundURLPolicy(ctx context.Context, rawURL string) error {
	return checkOutboundURLPolicy(ctx, rawURL, false, nil)
}

// CheckStrictOutboundURLPolicy ALWAYS enforces strict SSRF protection (blocking loopback,
// cloud metadata, unspecified, and any private/link-local IP not explicitly permitted in the
// system outbound allowlist). Used for user-configurable callback URLs such as approval webhooks.
func CheckStrictOutboundURLPolicy(ctx context.Context, rawURL string) error {
	return checkOutboundURLPolicy(ctx, rawURL, true, nil)
}

func checkOutboundURLPolicy(ctx context.Context, rawURL string, alwaysStrict bool, lookup func(context.Context, string) ([]net.IP, error)) error {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return errors.New("URL不能为空")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("URL格式不合法: %s", trimmed)
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("仅允许http/https协议，当前协议: %s", u.Scheme)
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return fmt.Errorf("URL主机地址为空: %s", trimmed)
	}
	if ip := net.ParseIP(host); ip != nil {
		if isAlwaysBlockedMetadataOrUnspecified(ip) {
			return fmt.Errorf("不允许访问受保护地址: %s", ip.String())
		}
	}
	policy := CurrentOutboundPolicy(ctx)
	if alwaysStrict || policy.Strict || len(policy.Allowlist) > 0 {
		return ValidateOutboundURLWithResolver(ctx, trimmed, policy.Allowlist, true, lookup)
	}
	// Even in default LAN-compatible mode, resolve hostnames and block cloud metadata / unspecified IPs.
	if net.ParseIP(host) == nil {
		ips, _ := resolveOutboundHost(ctx, host, lookup)
		for _, ip := range ips {
			if isAlwaysBlockedMetadataOrUnspecified(ip) {
				return fmt.Errorf("不允许访问受保护地址: %s", ip.String())
			}
		}
	}
	return nil
}

// SafeOutboundDialContext returns a DialContext that resolves the target hostname at dial time,
// validates every resolved IP against the live outbound SSRF policy (preventing DNS rebinding),
// and dials the exact validated IP literal.
func SafeOutboundDialContext(dialer *net.Dialer, alwaysStrict bool) func(context.Context, string, string) (net.Conn, error) {
	if dialer == nil {
		dialer = &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("无效的目标地址: %s", addr)
		}
		policy := CurrentOutboundPolicy(ctx)
		strict := alwaysStrict || policy.Strict || len(policy.Allowlist) > 0

		var ips []net.IP
		if ip := net.ParseIP(host); ip != nil {
			ips = []net.IP{ip}
		} else {
			ips, err = resolveOutboundHost(ctx, host, nil)
			if err != nil || len(ips) == 0 {
				return nil, fmt.Errorf("无法解析主机地址: %s", host)
			}
		}
		for _, ip := range ips {
			if isAlwaysBlockedMetadataOrUnspecified(ip) {
				return nil, fmt.Errorf("不允许访问受保护地址: %s", ip.String())
			}
			if strict && isBlockedOutboundIP(ip, policy.Allowlist, true) {
				return nil, fmt.Errorf("不允许访问内网地址: %s", ip.String())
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
}

// NewSafeOutboundTransport constructs an HTTP transport with dial-time SSRF validation.
func NewSafeOutboundTransport(timeout time.Duration, alwaysStrict bool) *http.Transport {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &http.Transport{
		Proxy:                  nil,
		DialContext:            SafeOutboundDialContext(&net.Dialer{Timeout: timeout}, alwaysStrict),
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:    timeout,
		ResponseHeaderTimeout:  timeout,
		MaxResponseHeaderBytes: 64 << 10,
		DisableKeepAlives:      true,
	}
}

// NewSafeOutboundClient constructs an HTTP client protected by dial-time SSRF validation
// and redirect enforcement. When followRedirects is false, any 3xx redirect is rejected;
// when true, each redirect hop is re-validated against the outbound URL policy.
func NewSafeOutboundClient(timeout time.Duration, alwaysStrict bool, followRedirects bool) *http.Client {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: NewSafeOutboundTransport(timeout, alwaysStrict),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if !followRedirects {
				return errors.New("出站安全策略禁止自动跟随重定向")
			}
			if len(via) >= 5 {
				return errors.New("重定向次数过多")
			}
			if err := checkOutboundURLPolicy(req.Context(), req.URL.String(), alwaysStrict, nil); err != nil {
				return fmt.Errorf("重定向目标被出站安全策略拦截: %w", err)
			}
			return nil
		},
	}
}

func isAlwaysBlockedMetadataOrUnspecified(ip net.IP) bool {
	if ip == nil || ip.IsUnspecified() {
		return true
	}
	for _, blocked := range cloudMetadataIPs {
		if blocked != nil && blocked.Equal(ip) {
			return true
		}
	}
	return false
}

// ValidateOutboundURL implements UrlSecurityUtil SSRF protection:
// - Allows only http/https schemes and non-empty host.
// - Resolves host IPs (or parses literal IP) and always blocks loopback & unspecified addresses.
// - When whitelist is non-empty, blocks any internal/private/link-local/multicast IP not matched by an exact IP or CIDR in whitelist.
func ValidateOutboundURL(ctx context.Context, rawURL string, whitelist []string) error {
	return ValidateOutboundURLWithResolver(ctx, rawURL, whitelist, false, nil)
}

// ValidatePublicOutboundURL enforces strict SSRF protection that blocks all
// private, link-local, multicast, loopback, and unspecified addresses unless
// explicitly allowed by whitelist.
func ValidatePublicOutboundURL(ctx context.Context, rawURL string, whitelist []string) error {
	return ValidateOutboundURLWithResolver(ctx, rawURL, whitelist, true, nil)
}

// ValidateOutboundURLWithResolver allows injecting a deterministic DNS resolver for testing.
func ValidateOutboundURLWithResolver(ctx context.Context, rawURL string, whitelist []string, blockAllPrivateWithoutWhitelist bool, lookup func(context.Context, string) ([]net.IP, error)) error {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return errors.New("URL不能为空")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("URL格式不合法: %s", trimmed)
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("仅允许http/https协议，当前协议: %s", u.Scheme)
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return fmt.Errorf("URL主机地址为空: %s", trimmed)
	}

	var ips []net.IP
	if parsedIP := net.ParseIP(host); parsedIP != nil {
		ips = []net.IP{parsedIP}
	} else {
		ips, err = resolveOutboundHost(ctx, host, lookup)
		if err != nil || len(ips) == 0 {
			return fmt.Errorf("无法解析主机地址: %s", host)
		}
	}

	for _, ip := range ips {
		if isBlockedOutboundIP(ip, whitelist, blockAllPrivateWithoutWhitelist) {
			return fmt.Errorf("不允许访问内网地址: %s", ip.String())
		}
	}
	return nil
}

func unwrapOutboundIP(ip net.IP) net.IP {
	if ip == nil {
		return nil
	}
	if addr, ok := netip.AddrFromSlice(ip); ok {
		addr = addr.Unmap()
		if addr.Is6() && nat64Prefix.Contains(addr) {
			b := addr.As16()
			return net.IPv4(b[12], b[13], b[14], b[15])
		}
		return addr.AsSlice()
	}
	return ip
}

func isBlockedOutboundIP(ip net.IP, whitelist []string, strictPrivate bool) bool {
	ip = unwrapOutboundIP(ip)
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || isAlwaysBlockedMetadataOrUnspecified(ip) {
		return true
	}
	if !isInternalOutboundIP(ip) {
		return false
	}
	if len(whitelist) > 0 {
		return !isIPWhitelisted(ip, whitelist)
	}
	return strictPrivate
}

func isInternalOutboundIP(ip net.IP) bool {
	ip = unwrapOutboundIP(ip)
	if ip == nil {
		return true
	}
	if ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
		return true
	}
	if addr, ok := netip.AddrFromSlice(ip); ok {
		addr = addr.Unmap()
		for _, pfx := range extraInternalPrefixes {
			if pfx.Contains(addr) {
				return true
			}
		}
	}
	return false
}

func isIPWhitelisted(ip net.IP, whitelist []string) bool {
	for _, raw := range whitelist {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if strings.Contains(entry, "/") {
			if _, network, err := net.ParseCIDR(entry); err == nil && network.Contains(ip) {
				return true
			}
		} else if allowed := net.ParseIP(entry); allowed != nil && allowed.Equal(ip) {
			return true
		}
	}
	return false
}
