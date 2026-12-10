// Package outbound shows two fixes for the platform's outbound requests
// (audit 2026-12-09, problem 9, and the P4-15 supplement):
//
//   - Cache: a failed read of the outbound policy never relaxes it. The last
//     policy read successfully stays in force; with none, the strict default
//     applies.
//   - NewClient: one HTTP client per purpose. A registered infrastructure
//     endpoint (a Salt master, an object store) is allowed only through the
//     client of its own purpose, targets that users type are always checked
//     strictly, and every address is checked when it is dialed, after DNS
//     resolution, so a name that resolves to an internal address the second
//     time is still refused.
//
// In the platform this replaces the policy provider passed to
// objectstore.SetOutboundPolicyProvider and the clients built with
// objectstore.NewSafeOutboundClient; the policy fields match
// objectstore.OutboundPolicy.
package outbound

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// ErrDenied is wrapped by every refusal.
var ErrDenied = errors.New("出站地址被拒绝")

// Policy is the outbound policy kept in the system settings
// (系统管理 › 集成配置 › 安全).
type Policy struct {
	// Strict refuses internal addresses (loopback, private, link-local,
	// carrier-grade NAT) unless the allowlist contains them.
	Strict    bool
	Allowlist []netip.Prefix
}

// StrictDefault is enforced while no policy has been read successfully.
var StrictDefault = Policy{Strict: true}

var (
	alwaysDenied = []netip.Addr{
		netip.MustParseAddr("169.254.169.254"), // cloud metadata
		netip.MustParseAddr("169.254.170.2"),
		netip.MustParseAddr("fd00:ec2::254"),
		netip.MustParseAddr("255.255.255.255"),
	}
	internalRanges = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"), // carrier-grade NAT
		netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("198.18.0.0/15"),
	}
	nat64 = netip.MustParsePrefix("64:ff9b::/96")
)

// ParseAllowlist reads allowlist entries as stored in the settings: an
// address or a CIDR range.
func ParseAllowlist(entries []string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if prefix, err := netip.ParsePrefix(entry); err == nil {
			out = append(out, prefix.Masked())
			continue
		}
		addr, err := netip.ParseAddr(entry)
		if err != nil {
			return nil, fmt.Errorf("白名单条目不是地址或网段：%q", entry)
		}
		out = append(out, netip.PrefixFrom(addr.Unmap(), addr.Unmap().BitLen()))
	}
	return out, nil
}

// Check decides one dialed address. Metadata, unspecified, multicast and
// broadcast addresses are refused whatever the policy and the allowlist say.
func (p Policy) Check(addr netip.Addr) error {
	addr = unwrap(addr)
	if !addr.IsValid() || addr.IsUnspecified() || addr.IsMulticast() {
		return fmt.Errorf("%w：%s 不能作为出站目标", ErrDenied, addr)
	}
	for _, denied := range alwaysDenied {
		if addr == denied {
			return fmt.Errorf("%w：%s 是受保护地址", ErrDenied, addr)
		}
	}
	if !p.Strict || !isInternal(addr) {
		return nil
	}
	for _, allowed := range p.Allowlist {
		if allowed.Contains(addr) {
			return nil
		}
	}
	return fmt.Errorf("%w：严格模式不允许访问内网地址 %s", ErrDenied, addr)
}

// unwrap returns the IPv4 address carried by an IPv4-mapped or NAT64
// address, so that 64:ff9b::7f00:1 is judged as 127.0.0.1.
func unwrap(addr netip.Addr) netip.Addr {
	addr = addr.Unmap()
	if addr.Is6() && nat64.Contains(addr) {
		b := addr.As16()
		return netip.AddrFrom4([4]byte(b[12:16]))
	}
	return addr
}

func isInternal(addr netip.Addr) bool {
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() {
		return true
	}
	for _, r := range internalRanges {
		if r.Contains(addr) {
			return true
		}
	}
	return false
}

// Loader reads the policy from the database.
type Loader func(context.Context) (Policy, error)

// Cache holds the policy for the outbound checks. It reloads after ttl and
// right after Invalidate. A failed load keeps the last policy read
// successfully, so a database outage or an exhausted connection pool, which
// an outsider may cause, never turns strict mode off.
type Cache struct {
	load Loader
	ttl  time.Duration
	now  func() time.Time

	mu      sync.Mutex
	policy  Policy
	loaded  bool // a policy has been read successfully
	checked time.Time
	stale   bool
}

// NewCache returns a cache that reloads at most every ttl.
func NewCache(load Loader, ttl time.Duration) *Cache {
	return &Cache{load: load, ttl: ttl, now: time.Now, stale: true}
}

// SetClock replaces the clock; tests use it.
func (c *Cache) SetClock(now func() time.Time) {
	c.mu.Lock()
	c.now = now
	c.mu.Unlock()
}

// Policy returns the policy to enforce now.
func (c *Cache) Policy(ctx context.Context) Policy {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now := c.now(); c.stale || now.Sub(c.checked) >= c.ttl {
		c.checked, c.stale = now, false
		if policy, err := c.load(ctx); err == nil {
			c.policy, c.loaded = policy, true
		}
	}
	if !c.loaded {
		return StrictDefault
	}
	return Policy{Strict: c.policy.Strict, Allowlist: append([]netip.Prefix(nil), c.policy.Allowlist...)}
}

// Invalidate makes the next check reload the policy. Call it after the
// setting is saved, and on the other instances from a LISTEN handler for
// the NOTIFY the save sends.
func (c *Cache) Invalidate() {
	c.mu.Lock()
	c.stale = true
	c.mu.Unlock()
}
