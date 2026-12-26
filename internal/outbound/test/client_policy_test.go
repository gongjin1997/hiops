package outbound_test

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/outbound"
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
		strict, lax bool
	}{
		{"203.0.113.10", true, true},
		{"127.0.0.1", false, true},
		{"::1", false, true},
		{"10.2.3.4", false, true},
		{"10.1.3.4", true, true},
		{"192.168.5.7", true, true},
		{"192.168.5.8", false, true},
		{"100.64.1.1", false, true},
		{"fe80::1", false, true},
		{"::ffff:127.0.0.1", false, true},
		{"64:ff9b::7f00:1", false, true},
		{"169.254.169.254", false, false},
		{"64:ff9b::a9fe:a9fe", false, false},
		{"fd00:ec2::254", false, false},
		{"0.0.0.0", false, false},
		{"224.0.0.1", false, false},
		{"255.255.255.255", false, false},
		{"169.254.10.10", true, true},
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
		t.Error("ParseAllowlist accepted a hostname")
	}
}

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
	cache.SetClockForTest(func() time.Time { return now })

	if p := cache.Policy(ctx); !p.Strict {
		t.Fatal("unloaded cache must fail closed (strict=true)")
	}

	loader.set(outbound.Policy{Strict: true}, nil)
	cache.Invalidate()
	if p := cache.Policy(ctx); !p.Strict {
		t.Fatal("strict policy not applied")
	}
	loader.set(outbound.Policy{}, errors.New("database down"))
	now = now.Add(2 * time.Minute)
	if p := cache.Policy(ctx); !p.Strict {
		t.Fatal("a failed DB read relaxed strict policy")
	}

	loader.set(outbound.Policy{Strict: false}, nil)
	reads := loader.reads
	cache.Policy(ctx)
	if loader.reads != reads {
		t.Fatalf("read again within TTL: %d reads, want %d", loader.reads, reads)
	}
	cache.Invalidate()
	if p := cache.Policy(ctx); p.Strict || loader.reads != reads+1 {
		t.Fatalf("after Invalidate: strict=%v reads=%d", p.Strict, loader.reads)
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

func doGet(client *http.Client, target string) error {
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
	endpoint := hostPort(t, server)
	_, port, _ := strings.Cut(endpoint, ":")

	lax := outbound.NewCache(func(context.Context) (outbound.Policy, error) { return outbound.Policy{}, nil }, time.Minute)
	broken := outbound.NewCache(func(context.Context) (outbound.Policy, error) {
		return outbound.Policy{}, errors.New("settings unreadable")
	}, time.Minute)
	allowLoopback, _ := outbound.ParseAllowlist([]string{"127.0.0.1"})
	allowCache := outbound.NewCache(func(context.Context) (outbound.Policy, error) {
		return outbound.Policy{Strict: true, Allowlist: allowLoopback}, nil
	}, time.Minute)
	const timeout = 5 * time.Second

	// User-supplied target MUST be refused on loopback even in lax mode.
	webhook := outbound.NewClient(lax, outbound.Purpose{Name: "approval-webhook", UserSupplied: true}, timeout)
	if err := doGet(webhook, server.URL); !errors.Is(err, outbound.ErrDenied) {
		t.Errorf("user-supplied target on loopback: %v, want ErrDenied even in lax mode", err)
	}
	if err := doGet(webhook, "http://localhost:"+port+"/"); !errors.Is(err, outbound.ErrDenied) {
		t.Errorf("hostname resolving to loopback: %v, want ErrDenied", err)
	}
	// Explicitly allowlisted target succeeds for UserSupplied.
	allowedUser := outbound.NewClient(allowCache, outbound.Purpose{Name: "service-check", UserSupplied: true}, timeout)
	if err := doGet(allowedUser, server.URL); err != nil {
		t.Errorf("allowlisted user-supplied target failed: %v", err)
	}

	// Registered infrastructure endpoint passes ONLY through its own purpose client.
	salt := outbound.NewClient(broken, outbound.Purpose{Name: "salt-master", Registered: []string{server.URL}}, timeout)
	if err := doGet(salt, server.URL); err != nil {
		t.Errorf("registered salt endpoint through salt purpose failed: %v", err)
	}
	store := outbound.NewClient(broken, outbound.Purpose{Name: "object-store", Registered: []string{"10.0.0.5:9000"}}, timeout)
	if err := doGet(store, server.URL); !errors.Is(err, outbound.ErrDenied) {
		t.Errorf("salt endpoint through object-store client: %v, want ErrDenied", err)
	}

	// Dynamic RegisteredFunc grants and revokes immediately.
	var dynAllowed []string
	gw := outbound.NewClient(broken, outbound.Purpose{
		Name:           "gateway-upstream",
		RegisteredFunc: func(context.Context) []string { return dynAllowed },
	}, timeout)
	if err := doGet(gw, server.URL); !errors.Is(err, outbound.ErrDenied) {
		t.Errorf("unregistered dynamic upstream: %v, want ErrDenied", err)
	}
	dynAllowed = []string{server.URL}
	if err := doGet(gw, server.URL); err != nil {
		t.Errorf("dynamically registered upstream failed: %v", err)
	}

	// Redirects are refused by default and Proxy is always nil.
	platform := outbound.NewClient(lax, outbound.Purpose{Name: "platform"}, timeout)
	if err := doGet(platform, server.URL+"/moved"); !errors.Is(err, outbound.ErrRedirect) {
		t.Errorf("redirect: %v, want ErrRedirect", err)
	}
	if tr := platform.Transport.(*http.Transport); tr.Proxy != nil {
		t.Error("client transport must never configure a proxy")
	}

	// Cloud metadata addresses (AWS/GCP/Azure + Aliyun 100.100.100.200 + Tencent 169.254.0.23)
	// MUST be denied in ALL modes and ALL purposes, even when allowlisted or platform-registered (问题 24e).
	allMetaAllow, _ := outbound.ParseAllowlist([]string{"100.100.100.200/32", "169.254.0.23/32", "169.254.169.254/32"})
	for _, meta := range []string{"100.100.100.200", "169.254.0.23", "169.254.169.254", "169.254.170.2", "fd00:ec2::254", "255.255.255.255"} {
		addr := netip.MustParseAddr(meta)
		for _, p := range []outbound.Policy{
			{},
			{Strict: true},
			{Strict: true, Allowlist: allMetaAllow},
		} {
			if err := p.Check(addr); !errors.Is(err, outbound.ErrDenied) {
				t.Errorf("always-denied addr %s with policy %+v: got %v, want ErrDenied", meta, p, err)
			}
		}
		metaURL := "http://" + meta + "/latest/meta-data/"
		if strings.Contains(meta, ":") {
			metaURL = "http://[" + meta + "]/latest/meta-data/"
		}
		for _, purp := range []outbound.Purpose{
			{Name: "object-store", Registered: []string{metaURL}},
			{Name: "gateway-upstream", Registered: []string{metaURL}},
			{Name: "webhook", UserSupplied: true},
		} {
			if err := outbound.CheckPurposeURLForSave(context.Background(), lax, purp, metaURL); !errors.Is(err, outbound.ErrDenied) {
				t.Errorf("CheckPurposeURLForSave(%s, %+v): got %v, want ErrDenied", metaURL, purp, err)
			}
		}
	}

	// Suggestion 5: Cache.Policy MUST NOT hold its mutex across slow DB reloads so
	// concurrent callers immediately receive the last loaded policy without blocking.
	started := make(chan struct{})
	release := make(chan struct{})
	var callNum int
	var nowMu sync.Mutex
	curNow := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	slowCache := outbound.NewCache(func(ctx context.Context) (outbound.Policy, error) {
		callNum++
		if callNum == 1 {
			return outbound.Policy{Strict: true}, nil
		}
		close(started)
		select {
		case <-release:
			return outbound.Policy{Strict: false}, nil
		case <-ctx.Done():
			return outbound.Policy{}, ctx.Err()
		}
	}, time.Second)
	slowCache.SetClockForTest(func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return curNow
	})
	if pol := slowCache.Policy(context.Background()); !pol.Strict {
		t.Fatalf("expected initial strict=true, got %+v", pol)
	}
	nowMu.Lock()
	curNow = curNow.Add(5 * time.Second)
	nowMu.Unlock()
	refreshDone := make(chan outbound.Policy, 1)
	go func() {
		refreshDone <- slowCache.Policy(context.Background())
	}()
	<-started
	fastStart := time.Now()
	fastPol := slowCache.Policy(context.Background())
	if elapsed := time.Since(fastStart); elapsed > 200*time.Millisecond || !fastPol.Strict {
		t.Fatalf("concurrent Cache.Policy blocked (%v) or returned wrong policy %+v", elapsed, fastPol)
	}
	close(release)
	if refreshed := <-refreshDone; refreshed.Strict {
		t.Fatalf("expected refreshed policy strict=false, got %+v", refreshed)
	}
}

// TestNoDirectHTTPClientInPlatformCode enforces the P4-15 audit invariant:
// platform code under internal/ and cmd/ MUST construct outbound HTTP clients
// exclusively through internal/outbound (never directly constructing http.Client
// or using http.DefaultClient / http.Get / http.Post / http.Head / http.PostForm).
// Allowed exceptions: internal/outbound itself, node agent (internal/agent, cmd/hiops-agent),
// standalone upgrader (cmd/hiops-upgrader), and *_test.go files.
func TestNoDirectHTTPClientInPlatformCode(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve test file path")
	}
	repoRoot := filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", "..", ".."))

	var violations []string
	fset := token.NewFileSet()

	for _, top := range []string{"internal", "cmd"} {
		root := filepath.Join(repoRoot, top)
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, relErr := filepath.Rel(repoRoot, path)
			if relErr != nil {
				return relErr
			}
			relSlash := filepath.ToSlash(rel)
			if d.IsDir() {
				switch relSlash {
				case "internal/outbound", "internal/agent", "cmd/hiops-agent", "cmd/hiops-upgrader":
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(relSlash, ".go") || strings.HasSuffix(relSlash, "_test.go") {
				return nil
			}
			file, parseErr := parser.ParseFile(fset, path, nil, 0)
			if parseErr != nil {
				t.Errorf("parse %s: %v", relSlash, parseErr)
				return nil
			}
			httpAliases := map[string]bool{}
			for _, imp := range file.Imports {
				if strings.Trim(imp.Path.Value, `"`) == "net/http" {
					name := "http"
					if imp.Name != nil {
						name = imp.Name.Name
					}
					httpAliases[name] = true
				}
			}
			if len(httpAliases) == 0 {
				return nil
			}
			ast.Inspect(file, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.CompositeLit:
					if sel, ok := node.Type.(*ast.SelectorExpr); ok {
						if id, ok := sel.X.(*ast.Ident); ok && httpAliases[id.Name] && sel.Sel.Name == "Client" {
							pos := fset.Position(node.Pos())
							violations = append(violations, relSlash+":"+strings.TrimPrefix(pos.String(), path+":")+" direct http.Client{} literal")
						}
					}
				case *ast.CallExpr:
					if id, ok := node.Fun.(*ast.Ident); ok && id.Name == "new" && len(node.Args) == 1 {
						if sel, ok := node.Args[0].(*ast.SelectorExpr); ok {
							if pkgID, ok := sel.X.(*ast.Ident); ok && httpAliases[pkgID.Name] && sel.Sel.Name == "Client" {
								pos := fset.Position(node.Pos())
								violations = append(violations, relSlash+":"+strings.TrimPrefix(pos.String(), path+":")+" direct new(http.Client)")
							}
						}
					}
					if sel, ok := node.Fun.(*ast.SelectorExpr); ok {
						if id, ok := sel.X.(*ast.Ident); ok && httpAliases[id.Name] {
							switch sel.Sel.Name {
							case "Get", "Post", "Head", "PostForm":
								pos := fset.Position(node.Pos())
								violations = append(violations, relSlash+":"+strings.TrimPrefix(pos.String(), path+":")+" direct http."+sel.Sel.Name+"()")
							}
						}
					}
				case *ast.SelectorExpr:
					if id, ok := node.X.(*ast.Ident); ok && httpAliases[id.Name] && node.Sel.Name == "DefaultClient" {
						pos := fset.Position(node.Pos())
						violations = append(violations, relSlash+":"+strings.TrimPrefix(pos.String(), path+":")+" direct http.DefaultClient")
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	if len(violations) > 0 {
		t.Fatalf("platform code must construct outbound HTTP clients via internal/outbound:\n%s", strings.Join(violations, "\n"))
	}
}
