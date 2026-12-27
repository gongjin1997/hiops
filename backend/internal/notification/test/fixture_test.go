package notification_test

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"hiops/internal/app"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/notification"
	"hiops/internal/outbound"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

const (
	api      = "/api/v1"
	system   = api + "/system"
	channels = system + "/notification-channels"
	tests    = system + "/notification-tests/"
	main     = api + "/environments/main"
	options  = main + "/notification-options?purpose="
	admin    = "initial-admin"
	signing  = "fixture-signing-marker"
	target   = "/fixture-hook-marker?route=fixture-query-marker"
)

type object = map[string]any
type fixture struct {
	t          *testing.T
	s          *app.Server
	h          http.Handler
	receiver   *httptest.Server
	mu         sync.Mutex
	events     []string
	deliveries []string
	bodies     [][]byte
	response   atomic.Int32
	hold       atomic.Pointer[waitForReceipt]
	unsigned   atomic.Bool
}

type waitForReceipt struct {
	entered chan struct{}
	release chan struct{}
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dsn := os.Getenv(testkit.DatabaseEnv)
	if dsn == "" {
		t.Skip("isolated PostgreSQL is required")
	}
	db := testkit.FreshDB(t, dsn)
	s, err := app.New(t.Context(), db, app.Options{EnvironmentDSN: dsn, AdminPassword: "Sample-Only!123456", Delivery: wire.Options{CredentialKey: strings.Repeat("38", 32)}, SoftwareStageDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		s.Close()
		outbound.SetDefaultCache(nil)
		outbound.SetPlatformRegisteredProvider(nil)
		outbound.SetOutboundPolicyProvider(nil)
	})
	f := &fixture{t: t, s: s, h: s.Handler(nil)}
	f.exec(`INSERT INTO env_environments(id,name) VALUES('other','隔离环境');
 INSERT INTO iam_users(id,username,name,password_hash) VALUES('readuser','readuser','只读','fixture'),('operator','operator','实施','fixture');
 INSERT INTO iam_memberships(environment_id,user_id,role,level) VALUES('main','readuser','viewer','read'),('main','operator','operator','operate')`)
	for _, user := range []string{admin, "readuser", "operator"} {
		f.exec(`INSERT INTO iam_sessions(token_hash,user_id,expires_at) VALUES($1,$2,clock_timestamp()+interval '1 hour')`, store.TokenDigest("fixture-"+user), user)
	}
	f.response.Store(204)
	f.receiver = httptest.NewTLSServer(http.HandlerFunc(f.receive))
	t.Cleanup(f.receiver.Close)
	// Trust only the generated local receiver within this test process. Production
	// still uses the normal verifying transport, with no special test endpoint.
	cert := filepath.Join(t.TempDir(), "receiver.crt")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.receiver.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SSL_CERT_FILE", cert)
	f.policy(true)
	return f
}

func (f *fixture) policy(allow bool) {
	ips := []string{}
	if allow {
		ips = append(ips, "127.0.0.1")
	}
	f.call("PUT", system+"/settings/security", admin, "", object{"outboundStrict": true, "outboundAllowlist": ips, "auditRetentionDays": 180}, 200, nil)
}

func (f *fixture) receive(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(r.Body)
	valid := testkit.SignedByHiops(r, raw, signing)
	if f.unsigned.Load() {
		valid = r.Header.Get(httpx.HiopsSignatureHeader) == "" && r.Header.Get(httpx.HiopsDateHeader) == ""
	}
	if err != nil || r.Method != "POST" || !valid {
		f.t.Error("invalid request or signature")
	}
	var body struct{ Event, Message, DeliveryID, Environment, Purpose, SourceID, EventVersion, Title, Text, OccurredAt, TimeZone string }
	if json.Unmarshal(raw, &body) != nil || body.Event != r.Header.Get("X-Hiops-Event") || r.Header.Get("X-Hiops-Delivery") == "" || r.Header.Get("X-Hiops-Idempotency-Key") != r.Header.Get("X-Hiops-Delivery") {
		f.t.Error("invalid delivery envelope")
	}
	if body.Event == "test" {
		if body.Message != "这是一条通知渠道测试消息" || body.Purpose != "test" || body.Title != "【Hand Infra OPS】通知渠道测试" || body.DeliveryID != r.Header.Get("X-Hiops-Delivery") || !strings.Contains(body.Text, "收到这条消息说明渠道可用，不需要回复。") {
			f.t.Error("test body is not fixed")
		}
	} else if body.Environment != "main" || body.SourceID == "" || body.EventVersion == "" || body.DeliveryID != r.Header.Get("X-Hiops-Delivery") {
		f.t.Error("missing business references")
	}
	if body.OccurredAt == "" || body.TimeZone == "" || body.Title == "" || !strings.HasPrefix(body.Text, body.Title+"\n") || !strings.Contains(body.Text, "\n来自 Hand Infra OPS") || len(body.Text) > 2000 {
		f.t.Error("incomplete snapshot")
	}
	if sensitive(string(raw)) {
		f.t.Error("secret in Webhook payload")
	}
	f.mu.Lock()
	f.bodies = append(f.bodies, raw)
	f.events = append(f.events, body.Event)
	f.deliveries = append(f.deliveries, r.Header.Get("X-Hiops-Delivery"))
	f.mu.Unlock()
	status := int(f.response.Load())
	if pause := f.hold.Swap(nil); pause != nil {
		close(pause.entered)
		select {
		case <-pause.release:
		case <-r.Context().Done():
			return
		}
	}
	if status == 0 {
		panic(http.ErrAbortHandler)
	}
	if status == 302 {
		w.Header().Set("Location", f.receiver.URL+"/redirected")
	}
	w.WriteHeader(status)
	if status == 200 {
		_, _ = io.WriteString(w, strings.Repeat("x", 65537))
	}
	if status >= 400 {
		_, _ = io.WriteString(w, signing+target)
	}
}

func sensitive(raw string) bool {
	for _, marker := range []string{signing, "fixture-hook-marker", "fixture-query-marker", "fixture-execution-input"} {
		if strings.Contains(raw, marker) {
			return true
		}
	}
	return false
}

func (f *fixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.s.DB.ExecContext(f.t.Context(), query, args...); err != nil {
		f.t.Fatal(err)
	}
}
func (f *fixture) count(query string, want int) {
	f.t.Helper()
	var n int
	if err := f.s.DB.QueryRowContext(f.t.Context(), query).Scan(&n); err != nil || n != want {
		f.t.Fatalf("count=%d want=%d err=%v", n, want, err)
	}
}
func (f *fixture) request(method, path, user, key string, body any) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(body)
	r := httptest.NewRequest(method, path, bytes.NewReader(raw))
	r.Header.Set("Content-Type", "application/json")
	if user != "" {
		r.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: "fixture-" + user})
	}
	if key != "" {
		r.Header.Set(httpx.IdempotencyKeyHeader, key)
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	return w
}
func (f *fixture) call(method, path, user, key string, body any, status int, out any) *httptest.ResponseRecorder {
	f.t.Helper()
	w := f.request(method, path, user, key, body)
	if sensitive(w.Body.String()) {
		f.t.Fatal("sensitive response")
	}
	if w.Code != status {
		var e httpx.ErrorEnvelope
		_ = json.Unmarshal(w.Body.Bytes(), &e)
		f.t.Fatalf("%s %s returned %d want %d, code=%s message=%s", method, path, w.Code, status, e.Error.Code, e.Error.Message)
	}
	if out != nil {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			f.t.Fatal(err)
		}
	}
	return w
}
func (f *fixture) create(name string, purposes ...string) notification.Channel {
	f.t.Helper()
	var c notification.Channel
	f.call("POST", channels, admin, store.UID(), object{"name": name, "kind": "webhook", "enabled": true, "purposes": purposes, "url": f.receiver.URL + target, "signingSecret": signing}, 201, &c)
	if c.ID == "" || c.Revision != 1 || c.URLHost != strings.TrimPrefix(f.receiver.URL, "https://") || !c.HasURL || !c.HasSigningSecret || c.LastTest != nil {
		f.t.Fatal("incorrect channel view")
	}
	return c
}
func (f *fixture) drain(kind string, want int) {
	f.t.Helper()
	n, err := f.s.SchedulerRunner().DrainKindForTest(f.t.Context(), kind, 20)
	if err != nil || n != want {
		f.t.Fatalf("%s drained=%d want=%d err=%v", kind, n, want, err)
	}
}
func (f *fixture) seen(want string) {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if got := strings.Join(f.events, ","); got != want {
		f.t.Fatalf("received %s want %s", got, want)
	}
}
func (f *fixture) status(want string) {
	f.t.Helper()
	var out struct {
		Integrations map[string]struct{ Status string }
	}
	f.call("GET", system+"/integrations/status", admin, "", nil, 200, &out)
	if _, ok := out.Integrations["k8sCluster"]; ok || out.Integrations["notify"].Status != want {
		f.t.Fatalf("notify status=%q want=%q or platform cluster leaked", out.Integrations["notify"].Status, want)
	}
}
func (f *fixture) submit(c notification.Channel, key string) string {
	f.t.Helper()
	var accepted notification.TestAccepted
	f.call("POST", channels+"/"+c.ID+"/test", admin, key, object{"revision": c.Revision}, 202, &accepted)
	if accepted.TestID == "" {
		f.t.Fatal("missing testId")
	}
	return accepted.TestID
}
func (f *fixture) result(id, status string) notification.TestResult {
	f.t.Helper()
	var got notification.TestResult
	f.call("GET", tests+id, admin, "", nil, 200, &got)
	if got.Status != status || got.RequestID == "" || got.Message == "" || got.CreatedAt.IsZero() || (got.FinishedAt == nil) != (status == "pending") {
		f.t.Fatalf("test status=%s message=%s want=%s", got.Status, got.Message, status)
	}
	return got
}
