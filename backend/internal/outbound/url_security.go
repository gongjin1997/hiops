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

func resolveOutboundHost(ctx context.Context, host string) ([]net.IP, error) {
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

// Compile builds the address policy. A list containing only registered robot
// hosts still enables strict mode, without granting access to any address.
func (p OutboundPolicy) Compile() (Policy, error) {
	allow, err := ParseAllowlist(p.Allowlist)
	if err != nil {
		return StrictDefault, err
	}
	return Policy{Strict: p.Strict || len(p.Allowlist) > 0, Allowlist: allow}, nil
}

// SetStaticOutboundPolicyForTest replaces the active cache with a fixed policy.
func SetStaticOutboundPolicyForTest(raw OutboundPolicy) {
	p, err := raw.Compile()
	SetDefaultCache(NewCache(func(context.Context) (Policy, error) { return p, err }, 0))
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
