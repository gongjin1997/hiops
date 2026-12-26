package httpx

import (
	"net"
	"net/http"
	"strings"
)

// ClientIPKey extracts a normalized client host key from r.RemoteAddr.
func ClientIPKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil || host == "" {
		return strings.TrimSpace(r.RemoteAddr)
	}
	return host
}
