package region

import (
	"net/netip"
	"slices"
	"strings"

	"hiops/internal/cmdb/catalog"
)

// HostMatchInput carries host attributes evaluated against RegionRules.
type HostMatchInput struct {
	Hostname  string
	Addresses []string
	Labels    map[string]string
}

// MatchHostnamePattern performs case-insensitive glob matching (* matches any sequence, ? matches any single rune).
func MatchHostnamePattern(pattern, value string) bool {
	p := []rune(strings.ToLower(strings.TrimSpace(pattern)))
	s := []rune(strings.ToLower(strings.TrimSpace(value)))
	pi, si := 0, 0
	starIdx, matchIdx := -1, 0
	for si < len(s) {
		if pi < len(p) && (p[pi] == '?' || p[pi] == s[si]) {
			pi++
			si++
		} else if pi < len(p) && p[pi] == '*' {
			starIdx = pi
			matchIdx = si
			pi++
		} else if starIdx != -1 {
			pi = starIdx + 1
			matchIdx++
			si = matchIdx
		} else {
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

// matches 判断一条规则是否命中：写了的条件都要满足，同一种条件里有一个满足就行。
func (r *RegionRule) matches(host HostMatchInput) bool {
	if r.Enabled != nil && !*r.Enabled || len(r.CIDRs)+len(r.HostnamePatterns)+len(r.Labels) == 0 {
		return false
	}
	if len(r.CIDRs) > 0 && !slices.ContainsFunc(host.Addresses, r.covers) {
		return false
	}
	if len(r.HostnamePatterns) > 0 && !slices.ContainsFunc(r.HostnamePatterns, func(pattern string) bool {
		return MatchHostnamePattern(pattern, host.Hostname)
	}) {
		return false
	}
	for key, want := range r.Labels {
		if got, ok := host.Labels[key]; !ok || !strings.EqualFold(strings.TrimSpace(got), want) {
			return false
		}
	}
	return true
}

func (r *RegionRule) covers(address string) bool {
	addr, err := netip.ParseAddr(strings.TrimSpace(address))
	if err != nil {
		return false
	}
	return slices.ContainsFunc(r.CIDRs, func(cidr string) bool {
		prefix, err := netip.ParsePrefix(cidr)
		return err == nil && prefix.Contains(addr.Unmap())
	})
}

// Match 返回第一条命中的规则。rules 不要求排好序。
func Match(rules []RegionRule, host HostMatchInput) *RegionRule {
	// 同一批主机共享规则，逐个匹配时不复制、排序整个规则集。
	var best *RegionRule
	for i := range rules {
		rule := &rules[i]
		if best != nil && !rule.before(best) {
			continue
		}
		if rule.matches(host) {
			best = rule
		}
	}
	if best == nil {
		return nil
	}
	match := *best
	return &match
}

func (r *RegionRule) before(other *RegionRule) bool {
	if r.Priority != other.Priority {
		return r.Priority < other.Priority
	}
	if !r.CreatedAt.Equal(other.CreatedAt) {
		return r.CreatedAt.Before(other.CreatedAt)
	}
	return r.ID < other.ID
}

// ExtractHostMatchInput extracts hostname, IP addresses (primary + interfaces), and labels from a host catalog.Doc.
func ExtractHostMatchInput(host catalog.Doc) HostMatchInput {
	in := HostMatchInput{
		Hostname: host.Str("host_name"),
		Labels:   map[string]string{},
	}
	seenAddr := map[string]bool{}
	addAddr := func(raw string) {
		raw = strings.TrimSpace(raw)
		if raw != "" && !seenAddr[raw] {
			seenAddr[raw] = true
			in.Addresses = append(in.Addresses, raw)
		}
	}
	addAddr(host.Str("host_innerip"))
	if ifaces, ok := host["interfaces"].([]any); ok {
		for _, item := range ifaces {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if addrs, ok := m["addresses"].([]any); ok {
				for _, a := range addrs {
					if s, ok := a.(string); ok {
						addAddr(s)
					}
				}
			}
		}
	}
	if rawLabels, ok := host["labels"].(map[string]any); ok {
		for k, v := range rawLabels {
			if s, ok := v.(string); ok && strings.TrimSpace(k) != "" {
				in.Labels[strings.TrimSpace(k)] = strings.TrimSpace(s)
			}
		}
	}
	// Also expose common flat host tags if not present in labels.
	for _, key := range []string{"env", "environment", "role", "idc", "cluster", "os_info", "uname"} {
		if _, exists := in.Labels[key]; !exists {
			if val := strings.TrimSpace(host.Str(key)); val != "" {
				in.Labels[key] = val
			}
		}
	}
	return in
}
