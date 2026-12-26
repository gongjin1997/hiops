package outbound

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
)

var (
	cloudMetadataIPs = []net.IP{
		net.ParseIP("169.254.169.254"),
		net.ParseIP("169.254.170.2"),
		net.ParseIP("fd00:ec2::254"),
		net.ParseIP("255.255.255.255"),
	}

	outboundLookupMu   sync.RWMutex
	outboundLookupHost func(context.Context, string) ([]net.IP, error)
)

// SetOutboundLookupHostForTest overrides hostname resolution for outbound URL checks and
// SafeOutboundDialContext (pass nil to restore net.DefaultResolver). Intended for tests
// such as DNS rebinding verification.
func SetOutboundLookupHostForTest(fn func(context.Context, string) ([]net.IP, error)) {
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

// SetStaticOutboundPolicyForTest sets a fixed in-memory outbound policy (useful for tests).
func SetStaticOutboundPolicyForTest(policy OutboundPolicy) {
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
