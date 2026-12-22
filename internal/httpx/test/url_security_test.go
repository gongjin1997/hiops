package httpx_test

import (
	"context"
	"hiops/internal/outbound"
	"net"
	"testing"
)

func TestValidateOutboundURLSecurityParity(t *testing.T) {
	ctx := context.Background()
	fakeLookup := func(_ context.Context, host string) ([]net.IP, error) {
		switch host {
		case "loop.example":
			return []net.IP{net.ParseIP("127.0.0.1")}, nil
		case "meta.example":
			return []net.IP{net.ParseIP("169.254.169.254")}, nil
		case "harbor.internal":
			return []net.IP{net.ParseIP("192.168.2.162")}, nil
		case "public.example":
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		default:
			return nil, &net.DNSError{Err: "no such host", Name: host}
		}
	}

	// Reject empty, non-http/https, loopback, unspecified, unresolvable.
	for _, bad := range []string{
		"",
		"file:///etc/passwd",
		"gopher://127.0.0.1:6379/_INFO",
		"http://127.0.0.1:8080/health",
		"http://[::1]:8080/health",
		"http://0.0.0.0:17880/readyz",
		"http://loop.example/api",
		"https://missing.invalid/api",
	} {
		if err := outbound.ValidateOutboundURLWithResolver(ctx, bad, nil, false, fakeLookup); err == nil {
			t.Fatalf("expected URL %q to be blocked", bad)
		}
	}

	// Strict public mode blocks metadata & private IPs unless whitelisted.
	if err := outbound.ValidateOutboundURLWithResolver(ctx, "http://meta.example/latest/meta-data", nil, true, fakeLookup); err == nil {
		t.Fatal("expected AWS metadata link-local address to be blocked in strict mode")
	}
	if err := outbound.ValidateOutboundURLWithResolver(ctx, "https://harbor.internal/v2/", nil, true, fakeLookup); err == nil {
		t.Fatal("expected RFC1918 private IP to be blocked in strict mode without whitelist")
	}

	// Whitelist CIDR allows authorized self-hosted MinIO/Harbor LAN hosts, still rejects non-whitelisted private/loopback.
	if err := outbound.ValidateOutboundURLWithResolver(ctx, "https://harbor.internal/v2/", []string{"192.168.2.0/24"}, true, fakeLookup); err != nil {
		t.Fatalf("expected whitelisted LAN Harbor host to pass, got: %v", err)
	}
	if err := outbound.ValidateOutboundURLWithResolver(ctx, "http://meta.example/latest", []string{"192.168.2.0/24"}, false, fakeLookup); err == nil {
		t.Fatal("expected non-whitelisted link-local IP to be blocked when whitelist is set")
	}
	if err := outbound.ValidateOutboundURLWithResolver(ctx, "http://127.0.0.1:9000", []string{"127.0.0.0/8"}, false, fakeLookup); err == nil {
		t.Fatal("loopback must always be blocked even if listed in whitelist")
	}

	// Public HTTPS passes cleanly.
	if err := outbound.ValidateOutboundURLWithResolver(ctx, "https://public.example/api", nil, true, fakeLookup); err != nil {
		t.Fatalf("expected public HTTPS URL to pass, got: %v", err)
	}
}
