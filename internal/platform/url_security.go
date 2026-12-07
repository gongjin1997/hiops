package platform

import (
	"context"
	"net"

	"liveops/internal/legacyobject"
)

// ValidateOutboundURL implements 1.9.13.535 UrlSecurityUtil SSRF protection.
func ValidateOutboundURL(ctx context.Context, rawURL string, whitelist []string) error {
	return legacyobject.ValidateOutboundURL(ctx, rawURL, whitelist)
}

// ValidatePublicOutboundURL enforces strict SSRF protection that blocks all
// private, link-local, multicast, loopback, and unspecified addresses unless
// explicitly allowed by whitelist.
func ValidatePublicOutboundURL(ctx context.Context, rawURL string, whitelist []string) error {
	return legacyobject.ValidatePublicOutboundURL(ctx, rawURL, whitelist)
}

func validateOutboundURLWithResolver(ctx context.Context, rawURL string, whitelist []string, blockAllPrivateWithoutWhitelist bool, lookup func(context.Context, string) ([]net.IP, error)) error {
	return legacyobject.ValidateOutboundURLWithResolver(ctx, rawURL, whitelist, blockAllPrivateWithoutWhitelist, lookup)
}
