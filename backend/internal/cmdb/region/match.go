package region

import (
	"net/netip"
	"slices"
	"strings"
)

// subject 是归类时要看的主机内容。
type subject struct {
	name      string
	addresses []string // 登记的地址和采集到的网卡地址
	labels    map[string]string
}

// MatchHostname 按通配符比较主机名，* 是任意一段，? 是一个字符，不区分大小写。
func MatchHostname(pattern, name string) bool {
	p, s := []rune(strings.ToLower(pattern)), []rune(strings.ToLower(name))
	pi, si, star, mark := 0, 0, -1, 0
	for si < len(s) {
		switch {
		case pi < len(p) && (p[pi] == '?' || p[pi] == s[si]):
			pi++
			si++
		case pi < len(p) && p[pi] == '*':
			star, mark = pi, si
			pi++
		case star >= 0: // 上一个 * 多吃一个字符再试
			mark++
			pi, si = star+1, mark
		default:
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

func (r *RegionRule) matches(host subject) bool {
	if len(r.CIDRs) > 0 && !slices.ContainsFunc(host.addresses, r.covers) {
		return false
	}
	if len(r.HostnamePatterns) > 0 && !slices.ContainsFunc(r.HostnamePatterns, func(pattern string) bool { return MatchHostname(pattern, host.name) }) {
		return false
	}
	for key, want := range r.Labels {
		if got, ok := host.labels[key]; !ok || !strings.EqualFold(got, want) {
			return false
		}
	}
	return true
}

func (r *RegionRule) covers(address string) bool {
	addr, err := netip.ParseAddr(address)
	return err == nil && slices.ContainsFunc(r.CIDRs, func(cidr string) bool {
		prefix, err := netip.ParsePrefix(cidr)
		return err == nil && prefix.Contains(addr.Unmap())
	})
}

// match 返回第一条命中的规则，rules 已经按匹配顺序排好。
func match(rules []RegionRule, host subject) *RegionRule {
	for i := range rules {
		if rules[i].matches(host) {
			return &rules[i]
		}
	}
	return nil
}
