package outbound_test

import (
	"errors"
	"net/netip"
	"testing"

	"hiops/internal/outbound"
)

func TestRobotHostsDoNotGrantAddresses(t *testing.T) {
	hosts := []string{"qyapi.weixin.qq.com", "oapi.dingtalk.com", "open.feishu.cn"}
	outbound.SetDefaultCache(nil)
	outbound.SetStaticOutboundPolicyForTest(outbound.OutboundPolicy{Allowlist: hosts})
	t.Cleanup(func() { outbound.SetOutboundPolicyProvider(nil) })
	p := outbound.DefaultPolicy(t.Context())
	if !p.Strict || len(p.Allowlist) != 0 {
		t.Fatal("domain-only list weakened policy")
	}
	for _, addr := range []string{"127.0.0.1", "10.1.1.1", "169.254.169.254", "::1", "0.0.0.0"} {
		if !errors.Is(p.Check(netip.MustParseAddr(addr)), outbound.ErrDenied) {
			t.Fatal("unexpected address grant")
		}
	}
	mixed, err := outbound.ParseAllowlist(append(hosts, "192.168.1.0/24", "192.168.2.5"))
	if err != nil || len(mixed) != 2 || mixed[0].String() != "192.168.1.0/24" || mixed[1].String() != "192.168.2.5/32" {
		t.Fatal("IP or CIDR changed")
	}
	for _, bad := range []string{"*.dingtalk.com", "oapi.dingtalk.com.", "OPEN.FEISHU.CN", "open.feishu.cn:443", "qyapi.weixin.qq.com.example", "https://open.feishu.cn", "@qyapi.weixin.qq.com", "inner.open.feishu.cn"} {
		if _, err := outbound.ParseAllowlist([]string{bad}); err == nil || outbound.ValidateOutboundAllowlistEntry(bad) == nil {
			t.Fatal("invalid host accepted")
		}
	}
}
