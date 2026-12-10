package httpx

import (
	"context"
	"net"

	"hiops/internal/outbound"
)

// ValidateOutboundURL implements 1.9.13.535 UrlSecurityUtil SSRF protection.
func ValidateOutboundURL(ctx context.Context, rawURL string, whitelist []string) error {
	return outbound.ValidateOutboundURL(ctx, rawURL, whitelist)
}

// ValidatePublicOutboundURL enforces strict SSRF protection that blocks all
// private, link-local, multicast, loopback, and unspecified addresses unless
// explicitly allowed by whitelist.
func ValidatePublicOutboundURL(ctx context.Context, rawURL string, whitelist []string) error {
	return outbound.ValidatePublicOutboundURL(ctx, rawURL, whitelist)
}

func ValidateOutboundURLWithResolver(ctx context.Context, rawURL string, whitelist []string, blockAllPrivateWithoutWhitelist bool, lookup func(context.Context, string) ([]net.IP, error)) error {
	return validateOutboundURLWithResolver(ctx, rawURL, whitelist, blockAllPrivateWithoutWhitelist, lookup)
}

func validateOutboundURLWithResolver(ctx context.Context, rawURL string, whitelist []string, blockAllPrivateWithoutWhitelist bool, lookup func(context.Context, string) ([]net.IP, error)) error {
	return outbound.ValidateOutboundURLWithResolver(ctx, rawURL, whitelist, blockAllPrivateWithoutWhitelist, lookup)
}
