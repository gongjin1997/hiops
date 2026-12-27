package outbound_test

import (
	"context"
	"errors"
	"net"
	"testing"

	"hiops/internal/outbound"
)

// The check looks at the address a name resolves to, not at the name.
func TestPurposeURLFollowsTheResolvedAddress(t *testing.T) {
	outbound.SetOutboundLookupHostForTest(func(_ context.Context, host string) ([]net.IP, error) {
		if ip := map[string]string{"loop.example": "127.0.0.1", "meta.example": "169.254.169.254", "registry.example": "192.168.2.162", "public.example": "93.184.216.34"}[host]; ip != "" {
			return []net.IP{net.ParseIP(ip)}, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: host}
	})
	t.Cleanup(func() { outbound.SetOutboundLookupHostForTest(nil) })
	t.Cleanup(func() { outbound.SetOutboundPolicyProvider(nil) })
	outbound.SetStaticOutboundPolicyForTest(outbound.OutboundPolicy{Allowlist: []string{"192.168.2.0/24"}})

	platform, user := outbound.Purpose{Name: "platform"}, outbound.Purpose{Name: "webhook", UserSupplied: true}
	registered := outbound.Purpose{Name: "store", Registered: []string{"http://loop.example:9000", "http://meta.example"}}
	for _, c := range []struct {
		purpose outbound.Purpose
		url     string
		allowed bool
	}{
		{platform, "https://public.example/api", true},
		{platform, "https://registry.example/v2/", true},
		{platform, "http://loop.example/api", false},
		{platform, "http://meta.example/latest", false},
		{user, "http://loop.example/api", false},
		{registered, "http://loop.example:9000/bucket", true},
		{registered, "http://loop.example:9001/bucket", false},
		{registered, "http://meta.example/latest", false},
		{platform, "https://unknown.example/", false},
		{platform, "ftp://public.example/", false},
		{platform, "https:///path", false},
		{platform, " ", false},
	} {
		err := outbound.CheckPurposeURL(t.Context(), nil, c.purpose, c.url)
		if (err == nil) != c.allowed || err != nil && !errors.Is(err, outbound.ErrDenied) {
			t.Errorf("%s %q: %v, want allowed %v", c.purpose.Name, c.url, err, c.allowed)
		}
	}
	// A name that does not resolve yet may be saved by an administrator, not by a user.
	if err := outbound.CheckPurposeURLForSave(t.Context(), platform, "https://unknown.example/"); err != nil {
		t.Error(err)
	}
	if err := outbound.CheckPurposeURLForSave(t.Context(), user, "https://unknown.example/"); err == nil {
		t.Error("unresolved user address saved")
	}
}
