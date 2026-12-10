package outbound

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"syscall"
	"time"
)

// ErrRedirect is returned instead of following a redirect: the target of a
// redirect was never checked against the rule that allowed the request.
var ErrRedirect = errors.New("出站请求不跟随跳转")

// Purpose names what a client is for.
type Purpose struct {
	// Name appears in errors and logs, for example "salt-master" or "webhook".
	Name string
	// Registered lists the host:port endpoints registered for this purpose
	// (the address of a Salt master, of an object store). They may be
	// internal addresses; only this purpose's client lets them through.
	Registered []string
	// UserSupplied marks targets that users type: webhooks, API call steps,
	// HTTP checks, component file addresses. They are always checked in
	// strict mode, whatever the global setting.
	UserSupplied bool
}

type registeredKey struct{}

// NewClient returns the client for one purpose. It never uses a proxy (the
// dialed address would be the proxy's), never follows redirects, and checks
// every address it dials.
func NewClient(cache *Cache, purpose Purpose, timeout time.Duration) *http.Client {
	registered := map[string]bool{}
	for _, endpoint := range purpose.Registered {
		registered[strings.ToLower(endpoint)] = true
	}
	dialer := &net.Dialer{
		Timeout: timeout,
		// ControlContext runs for each address actually dialed, after the
		// name is resolved; address is an IP and a port.
		ControlContext: func(ctx context.Context, _, address string, _ syscall.RawConn) error {
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return fmt.Errorf("%w：无法识别的地址 %s", ErrDenied, address)
			}
			policy := cache.Policy(ctx)
			switch {
			case ctx.Value(registeredKey{}) != nil:
				policy = Policy{} // a registered endpoint: only the always-denied addresses are refused
			case purpose.UserSupplied:
				policy.Strict = true
			}
			if err := policy.Check(ap.Addr()); err != nil {
				return fmt.Errorf("%s：%w", purpose.Name, err)
			}
			return nil
		},
	}
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if registered[strings.ToLower(addr)] {
				ctx = context.WithValue(ctx, registeredKey{}, true)
			}
			return dialer.DialContext(ctx, network, addr)
		},
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:    timeout,
		ResponseHeaderTimeout:  timeout,
		MaxResponseHeaderBytes: 64 << 10,
	}
	return &http.Client{
		Timeout:       timeout,
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return ErrRedirect },
	}
}
