package outbound_test

import (
	"context"
	"net"
	"testing"

	"hiops/internal/outbound"
)

func TestValidateOutboundURLWithResolver(t *testing.T) {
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

	if err := outbound.ValidateOutboundURLWithResolver(ctx, "http://loop.example/api", nil, false, fakeLookup); err == nil {
		t.Fatal("expected loopback blocked")
	}
	if err := outbound.ValidateOutboundURLWithResolver(ctx, "http://meta.example/latest", nil, true, fakeLookup); err == nil {
		t.Fatal("expected metadata blocked")
	}
	if err := outbound.ValidateOutboundURLWithResolver(ctx, "https://harbor.internal/v2/", []string{"192.168.2.0/24"}, true, fakeLookup); err != nil {
		t.Fatalf("expected whitelisted internal host allowed: %v", err)
	}
	if err := outbound.ValidateOutboundURLWithResolver(ctx, "https://public.example/api", nil, true, fakeLookup); err != nil {
		t.Fatalf("expected public host allowed: %v", err)
	}
}
