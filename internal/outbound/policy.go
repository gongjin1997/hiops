package outbound

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
)

// ErrDenied wraps every outbound address refusal.
var ErrDenied = errors.New("出站地址被拒绝")

// ErrRedirect is returned instead of following a redirect unless explicitly permitted.
var ErrRedirect = errors.New("出站请求不跟随跳转")

// Policy is the live outbound protection policy stored in system_settings
// (系统管理 › 集成配置 › 安全).
type Policy struct {
	// Strict refuses internal addresses (loopback, private, link-local,
	// carrier-grade NAT) unless the allowlist contains them.
	Strict    bool
	Allowlist []netip.Prefix
}

// StrictDefault is enforced whenever no policy has ever been loaded successfully.
var StrictDefault = Policy{Strict: true}

var (
	alwaysDeniedAddrs = []netip.Addr{
		netip.MustParseAddr("169.254.169.254"),
		netip.MustParseAddr("169.254.170.2"),
		netip.MustParseAddr("fd00:ec2::254"),
		netip.MustParseAddr("255.255.255.255"),
	}
	internalAddrRanges = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("198.18.0.0/15"),
	}
	nat64AddrPrefix = netip.MustParsePrefix("64:ff9b::/96")

	defaultCacheMu sync.RWMutex
	defaultCache   *Cache
)

// SetDefaultCache installs the process-wide fail-closed outbound policy cache.
func SetDefaultCache(c *Cache) {
	defaultCacheMu.Lock()
	defaultCache = c
	defaultCacheMu.Unlock()
}

// DefaultPolicy returns the active outbound policy from the default fail-closed cache
// (if installed) or the legacy outbound policy provider.
func DefaultPolicy(ctx context.Context) Policy {
	defaultCacheMu.RLock()
	c := defaultCache
	defaultCacheMu.RUnlock()
	if c != nil {
		return c.Policy(ctx)
	}
	outboundPolicyMu.RLock()
	fn := outboundPolicyProvider
	outboundPolicyMu.RUnlock()
	if fn == nil {
		return Policy{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	raw := fn(ctx)
	allow, _ := ParseAllowlist(raw.Allowlist)
	strict := raw.Strict || len(allow) > 0
	return Policy{Strict: strict, Allowlist: allow}
}

// ParseAllowlist parses IP addresses or CIDR ranges stored in system settings.
func ParseAllowlist(entries []string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, entry := range entries {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if prefix, err := netip.ParsePrefix(entry); err == nil {
			out = append(out, prefix.Masked())
			continue
		}
		addr, err := netip.ParseAddr(entry)
		if err != nil {
			return nil, fmt.Errorf("白名单条目不是地址或网段：%q", entry)
		}
		u := addr.Unmap()
		out = append(out, netip.PrefixFrom(u, u.BitLen()))
	}
	return out, nil
}

// Check validates a single dialed IP address against the policy.
// Cloud metadata, unspecified, multicast, and broadcast addresses are ALWAYS refused.
func (p Policy) Check(addr netip.Addr) error {
	addr = unwrapAddr(addr)
	if !addr.IsValid() || addr.IsUnspecified() || addr.IsMulticast() {
		return fmt.Errorf("%w：%s 不能作为出站目标", ErrDenied, addr)
	}
	for _, denied := range alwaysDeniedAddrs {
		if addr == denied {
			return fmt.Errorf("%w：%s 是受保护地址", ErrDenied, addr)
		}
	}
	if !p.Strict || !isInternalAddr(addr) {
		return nil
	}
	for _, allowed := range p.Allowlist {
		if allowed.Contains(addr) {
			return nil
		}
	}
	return fmt.Errorf("%w：严格模式不允许访问内网地址 %s", ErrDenied, addr)
}

func unwrapAddr(addr netip.Addr) netip.Addr {
	addr = addr.Unmap()
	if addr.Is6() && nat64AddrPrefix.Contains(addr) {
		b := addr.As16()
		return netip.AddrFrom4([4]byte(b[12:16]))
	}
	return addr
}

func isInternalAddr(addr netip.Addr) bool {
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() {
		return true
	}
	for _, r := range internalAddrRanges {
		if r.Contains(addr) {
			return true
		}
	}
	return false
}

// Loader reads the outbound policy from persistent storage.
type Loader func(context.Context) (Policy, error)

// Cache holds the live outbound policy with TTL refresh and fail-closed error handling:
// a failed read NEVER relaxes strictness (retains the last loaded policy, or StrictDefault
// if no policy has ever been loaded).
type Cache struct {
	load Loader
	ttl  time.Duration
	now  func() time.Time

	mu      sync.Mutex
	policy  Policy
	loaded  bool
	checked time.Time
	stale   bool
}

// NewCache creates a fail-closed policy cache backed by load.
func NewCache(load Loader, ttl time.Duration) *Cache {
	if ttl <= 0 {
		ttl = 5 * time.Second
	}
	return &Cache{load: load, ttl: ttl, now: time.Now, stale: true}
}

// SetClock replaces the cache clock (for deterministic tests).
func (c *Cache) SetClock(now func() time.Time) {
	c.mu.Lock()
	c.now = now
	c.mu.Unlock()
}

// Policy returns the active policy to enforce right now.
func (c *Cache) Policy(ctx context.Context) Policy {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now := c.now(); c.stale || now.Sub(c.checked) >= c.ttl {
		c.checked, c.stale = now, false
		if c.load != nil {
			if ctx == nil {
				ctx = context.Background()
			}
			if policy, err := c.load(ctx); err == nil {
				if len(policy.Allowlist) > 0 {
					policy.Strict = true
				}
				c.policy, c.loaded = policy, true
			}
		}
	}
	if !c.loaded {
		return StrictDefault
	}
	return Policy{
		Strict:    c.policy.Strict,
		Allowlist: append([]netip.Prefix(nil), c.policy.Allowlist...),
	}
}

// Invalidate marks the cached policy stale so the next Policy call reloads immediately.
func (c *Cache) Invalidate() {
	c.mu.Lock()
	c.stale = true
	c.mu.Unlock()
}

// EndpointFromURL normalizes an HTTP(S) URL or host:port into lowercase "host:port"
// matching the addr argument received by DialContext.
func EndpointFromURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		host, port, err := net.SplitHostPort(raw)
		if err != nil || strings.TrimSpace(host) == "" || strings.TrimSpace(port) == "" {
			return ""
		}
		return strings.ToLower(net.JoinHostPort(strings.TrimSpace(host), strings.TrimSpace(port)))
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return ""
	}
	port := strings.TrimSpace(u.Port())
	if port == "" {
		switch strings.ToLower(strings.TrimSpace(u.Scheme)) {
		case "http":
			port = "80"
		case "https":
			port = "443"
		default:
			return ""
		}
	}
	return strings.ToLower(net.JoinHostPort(host, port))
}
