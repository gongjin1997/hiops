package legacyobject

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
)

var cloudMetadataIPs = []net.IP{
	net.ParseIP("169.254.169.254"),
	net.ParseIP("169.254.170.2"),
	net.ParseIP("fd00:ec2::254"),
}

// OutboundAllowlistFromEnv reads comma-separated IPs/CIDRs from LIVEOPS_OUTBOUND_ALLOWLIST.
func OutboundAllowlistFromEnv() []string {
	raw := strings.TrimSpace(os.Getenv("LIVEOPS_OUTBOUND_ALLOWLIST"))
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// OutboundStrictFromEnv reports whether strict SSRF mode (blocking all non-whitelisted
// private/loopback/link-local targets) is active via LIVEOPS_OUTBOUND_STRICT=true
// or an explicit LIVEOPS_OUTBOUND_ALLOWLIST.
func OutboundStrictFromEnv() bool {
	if len(OutboundAllowlistFromEnv()) > 0 {
		return true
	}
	v := strings.ToLower(strings.TrimSpace(os.Getenv("LIVEOPS_OUTBOUND_STRICT")))
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

// CheckOutboundURLPolicy enforces LiveOps 1.9.13.535 SSRF protection across
// outbound HTTP clients (sendAPI, ObjectStore, CloudDragon, Registry).
//   - Always enforces http/https scheme, non-empty host, and blocks cloud metadata IPs
//     (169.254.169.254 / 169.254.170.2 / fd00:ec2::254) plus unspecified 0.0.0.0/::.
//   - When LIVEOPS_OUTBOUND_ALLOWLIST or LIVEOPS_OUTBOUND_STRICT=true is set,
//     enforces full ValidatePublicOutboundURL against the allowlist (blocking any
//     non-whitelisted loopback/private/link-local address).
func CheckOutboundURLPolicy(ctx context.Context, rawURL string) error {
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
	allowlist := OutboundAllowlistFromEnv()
	if len(allowlist) > 0 || OutboundStrictFromEnv() {
		return ValidatePublicOutboundURL(ctx, trimmed, allowlist)
	}
	// Even in default LAN-compatible mode, resolve hostnames and block cloud metadata / unspecified IPs.
	if net.ParseIP(host) == nil {
		if addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host); err == nil {
			for _, a := range addrs {
				if isAlwaysBlockedMetadataOrUnspecified(a.IP) {
					return fmt.Errorf("不允许访问受保护地址: %s", a.IP.String())
				}
			}
		}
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

// ValidateOutboundURL implements 1.9.13.535 UrlSecurityUtil SSRF protection:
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
		if lookup == nil {
			lookup = func(ctx context.Context, h string) ([]net.IP, error) {
				addrs, err := net.DefaultResolver.LookupIPAddr(ctx, h)
				if err != nil {
					return nil, err
				}
				res := make([]net.IP, 0, len(addrs))
				for _, a := range addrs {
					res = append(res, a.IP)
				}
				return res, nil
			}
		}
		ips, err = lookup(ctx, host)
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

func isBlockedOutboundIP(ip net.IP, whitelist []string, strictPrivate bool) bool {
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
	return ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast()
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
