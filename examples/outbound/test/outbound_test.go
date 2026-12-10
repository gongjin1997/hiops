package outbound_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/examples/outbound"
)

func TestPolicyCheck(t *testing.T) {
	allow, err := outbound.ParseAllowlist([]string{"10.1.0.0/16", "192.168.5.7", "169.254.0.0/16"})
	if err != nil {
		t.Fatal(err)
	}
	strict := outbound.Policy{Strict: true, Allowlist: allow}
	lax := outbound.Policy{}
	cases := []struct {
		addr        string
		strict, lax bool // allowed?
	}{
		{"203.0.113.10", true, true},
		{"127.0.0.1", false, true},
		{"::1", false, true},
		{"10.2.3.4", false, true},
		{"10.1.3.4", true, true}, // allowlisted range
		{"192.168.5.7", true, true},
		{"192.168.5.8", false, true},
		{"100.64.1.1", false, true},
		{"fe80::1", false, true},
		{"::ffff:127.0.0.1", false, true}, // IPv4-mapped
		{"64:ff9b::7f00:1", false, true},  // NAT64 for 127.0.0.1
		{"169.254.169.254", false, false}, // metadata: never, even allowlisted
		{"64:ff9b::a9fe:a9fe", false, false},
		{"fd00:ec2::254", false, false},
		{"0.0.0.0", false, false},
		{"224.0.0.1", false, false},
		{"169.254.10.10", true, true}, // link-local, allowlisted
	}
	for _, c := range cases {
		addr := netip.MustParseAddr(c.addr)
		if got := strict.Check(addr) == nil; got != c.strict {
			t.Errorf("strict.Check(%s) allowed=%v, want %v", c.addr, got, c.strict)
		}
		if got := lax.Check(addr) == nil; got != c.lax {
			t.Errorf("lax.Check(%s) allowed=%v, want %v", c.addr, got, c.lax)
		}
	}
	if err := strict.Check(netip.MustParseAddr("127.0.0.1")); !errors.Is(err, outbound.ErrDenied) {
		t.Errorf("refusal %v does not wrap ErrDenied", err)
	}
	if _, err := outbound.ParseAllowlist([]string{"intranet"}); err == nil {
		t.Error("ParseAllowlist accepted a name")
	}
}

// fakeLoader serves a policy or an error and counts the reads.
type fakeLoader struct {
	mu     sync.Mutex
	policy outbound.Policy
	err    error
	reads  int
}

func (f *fakeLoader) set(p outbound.Policy, err error) {
	f.mu.Lock()
	f.policy, f.err = p, err
	f.mu.Unlock()
}

func (f *fakeLoader) load(context.Context) (outbound.Policy, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	return f.policy, f.err
}

func TestCacheNeverRelaxesOnFailure(t *testing.T) {
	ctx := t.Context()
	loader := &fakeLoader{err: errors.New("connection pool exhausted")}
	cache := outbound.NewCache(loader.load, time.Minute)
	now := time.Unix(1_800_000_000, 0)
	cache.SetClock(func() time.Time { return now })

	// Never read: strict.
	if p := cache.Policy(ctx); !p.Strict {
		t.Fatal("no policy read yet, but the cache is not strict")
	}

	// A strict policy is read; then reads fail: it stays strict.
	loader.set(outbound.Policy{Strict: true}, nil)
	cache.Invalidate()
	if p := cache.Policy(ctx); !p.Strict {
		t.Fatal("strict policy not applied")
	}
	loader.set(outbound.Policy{}, errors.New("database down"))
	now = now.Add(2 * time.Minute)
	if p := cache.Policy(ctx); !p.Strict {
		t.Fatal("a failed read relaxed the policy")
	}

	// Within the TTL the cache does not read again; Invalidate forces it.
	loader.set(outbound.Policy{Strict: false}, nil)
	reads := loader.reads
	cache.Policy(ctx)
	if loader.reads != reads {
		t.Fatalf("read again within the TTL: %d reads, want %d", loader.reads, reads)
	}
	cache.Invalidate()
	if p := cache.Policy(ctx); p.Strict || loader.reads != reads+1 {
		t.Fatalf("after Invalidate: strict=%v reads=%d, want the saved setting read once", p.Strict, loader.reads)
	}
}

func hostPort(t *testing.T, server *httptest.Server) string {
	t.Helper()
	u, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return u.Host
}

func get(client *http.Client, target string) error {
	resp, err := client.Get(target)
	if err != nil {
		return err
	}
	resp.Body.Close()
	return nil
}

func TestClientsByPurpose(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/moved" {
			http.Redirect(w, r, "http://203.0.113.10/", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	endpoint := hostPort(t, server) // 127.0.0.1:port
	_, port, _ := strings.Cut(endpoint, ":")

	lax := outbound.NewCache(func(context.Context) (outbound.Policy, error) { return outbound.Policy{}, nil }, time.Minute)
	broken := outbound.NewCache(func(context.Context) (outbound.Policy, error) {
		return outbound.Policy{}, errors.New("settings unreadable")
	}, time.Minute)
	const timeout = 5 * time.Second

	webhook := outbound.NewClient(lax, outbound.Purpose{Name: "webhook", UserSupplied: true}, timeout)
	if err := get(webhook, server.URL); !errors.Is(err, outbound.ErrDenied) {
		t.Errorf("user-supplied target on loopback: %v, want ErrDenied even in lax mode", err)
	}
	// The check runs on the resolved address: a name that resolves to an
	// internal address is refused when it is dialed.
	if err := get(webhook, "http://localhost:"+port+"/"); !errors.Is(err, outbound.ErrDenied) {
		t.Errorf("name resolving to loopback: %v, want ErrDenied", err)
	}

	salt := outbound.NewClient(broken, outbound.Purpose{Name: "salt-master", Registered: []string{endpoint}}, timeout)
	if err := get(salt, server.URL); err != nil {
		t.Errorf("registered endpoint through its own purpose: %v", err)
	}
	store := outbound.NewClient(broken, outbound.Purpose{Name: "object-store", Registered: []string{"10.0.0.5:9000"}}, timeout)
	if err := get(store, server.URL); !errors.Is(err, outbound.ErrDenied) {
		t.Errorf("Salt master through the object-store client with the policy unreadable: %v, want ErrDenied", err)
	}

	platform := outbound.NewClient(lax, outbound.Purpose{Name: "platform"}, timeout)
	if err := get(platform, server.URL); err != nil {
		t.Errorf("lax policy, platform purpose: %v", err)
	}
	if err := get(platform, server.URL+"/moved"); !errors.Is(err, outbound.ErrRedirect) {
		t.Errorf("redirect: %v, want ErrRedirect", err)
	}
	if transport := platform.Transport.(*http.Transport); transport.Proxy != nil {
		t.Error("the client uses a proxy; the dial check would see the proxy's address")
	}
}
