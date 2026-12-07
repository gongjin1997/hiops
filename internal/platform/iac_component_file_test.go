package platform

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"liveops/internal/legacyappmodel"
	"liveops/internal/legacydelivery"
	"liveops/internal/legacyobject"
	"liveops/internal/nodeagent"
	"liveops/internal/nodeoperation"
)

func TestIACFileComponentManagedSourcesPostgres(t *testing.T) {
	db := environmentTestDB(t)
	data := bytes.Repeat([]byte("release configuration\n"), 65536)
	digest := releaseHash(data)
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	from := filepath.Join(t.TempDir(), "app.cfg")
	if err := os.WriteFile(from, data, 0600); err != nil {
		t.Fatal(err)
	}
	var direct, objects atomic.Int32
	missing := make(chan struct{})
	resume := make(chan struct{})
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "", 405)
			return
		}
		switch r.URL.Path {
		case "/bin/app.cfg", "/wait/app.cfg", "/wrong/app.cfg", "/short/app.cfg", "/redirect/app.cfg":
			direct.Add(1)
			if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
				t.Error("direct source saw credentials")
			}
			if r.URL.Path == "/wait/app.cfg" {
				close(missing)
				<-resume
			}
			if r.URL.Path == "/wrong/app.cfg" {
				w.Write([]byte("changed"))
				return
			}
			if r.URL.Path == "/short/app.cfg" {
				w.Header().Set("Content-Length", strconv.Itoa(len(data)))
				w.Write(data[:1])
				return
			}
			if r.URL.Path == "/redirect/app.cfg" {
				http.Redirect(w, r, "/bin/app.cfg", 302)
				return
			}
		case "/kit/prefix/app.cfg":
			objects.Add(1)
			mac := hmac.New(sha1.New, []byte("test-secret"))
			fmt.Fprintf(mac, "GET\n\n\n%s\n%s", r.Header.Get("Date"), r.URL.Path)
			if r.Header.Get("Authorization") != "AWS reader:"+base64.StdEncoding.EncodeToString(mac.Sum(nil)) {
				http.Error(w, "", 403)
				return
			}
		default:
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	}))
	defer source.Close()
	rules := []legacyappmodel.IACFileRule{}
	add := func(sourceType, ref, local, bucket, target string) {
		rules = append(rules, legacyappmodel.IACFileRule{Environment: "main", App: "main", User: current.Username, Source: sourceType, Reference: ref, LocalFile: local, Bucket: bucket, Destination: target, Mode: "0750", SHA256: digest})
	}
	add("local", "/registered/legacy.cfg", from, "", "/liveops/files/local.cfg")
	add("url", source.URL+"/bin/app.cfg?version=1", "", "", "/liveops/files/url")
	add("s3", "prefix/app.cfg", "", "kit", "/liveops/files/s3/other.cfg")
	for _, pattern := range []string{"wrong", "short", "wait", "redirect"} {
		add("url", source.URL+"/"+pattern+"/app.cfg", "", "", "/liveops/files/"+pattern)
	}
	raw, err := json.Marshal(rules)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := legacyappmodel.ParseIACFileRegistry(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("LIVEOPS_TEST_DATABASE_URL"), IACFileRules: registry, Delivery: legacydelivery.Options{VersionSourceBucket: "kit", Storage: legacyobject.ObjectStore{Endpoint: source.URL, AccessKey: "reader", SecretKey: "test-secret", DefaultBucket: "kit"}}})
	if err != nil {
		t.Fatal(err)
	}
	defer closeProjectionScopes(s)
	h := s.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	api := httptest.NewServer(h)
	defer api.Close()
	names := []string{"node", "node.dc.test"}
	roots := []string{t.TempDir(), t.TempDir()}
	tokens := []string{strings.Repeat("1a", 24), strings.Repeat("2b", 24)}
	for i, name := range names {
		if _, err = db.Exec("INSERT INTO nodes(id,name,project_id,environment,address,token_hash,last_seen) VALUES($1,$1,'main','staging',$2,$3,clock_timestamp())", name, fmt.Sprintf("192.0.2.%d", i+10), tokenDigest(tokens[i])); err != nil {
			t.Fatal(err)
		}
	}
	type output struct {
		Code string
		Msg  string
		Data struct {
			JobID  string
			Status string
			Stages map[string]struct {
				Status  string
				FileJid string
			}
			Logs map[string][]any
		}
	}
	call := func(method, path string, body any) output {
		t.Helper()
		var out output
		identityRequest(t, h, method, path, body, admin, 200, &out)
		return out
	}
	body := func(rule legacyappmodel.IACFileRule) map[string]any {
		return map[string]any{"appid": "main", "type": "file", "agent": "saltstack", "execUser": current.Username, "sourceType": rule.Source, "filePath": rule.Reference, "targetPath": rule.Destination, "hosts": names, "timeout": 45}
	}
	const route = legacyappmodel.IACJobPrefix
	count := func() int {
		var n int
		if err := db.QueryRow("SELECT count(*) FROM liveops_basic_jobs").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	input := body(rules[1])
	input["hosts"] = []string{"node", "unknown"}
	if res := call("POST", route+"/create", input); res.Code != "201" || direct.Load() != 0 {
		t.Fatal("unknown host contacted source", res)
	}
	input = body(rules[1])
	input["targetPath"] = "/liveops/files/unregistered"
	if res := call("POST", route+"/create", input); res.Code != "201" || direct.Load() != 0 {
		t.Fatal("unregistered target contacted source", res)
	}
	for _, i := range []int{3, 4, 6} {
		if res := call("POST", route+"/create", body(rules[i])); res.Code != "201" || count() != 0 {
			t.Fatal("invalid source published a job", res.Code)
		}
	}
	if direct.Load() != 3 {
		t.Fatal("redirect followed or source retried", direct.Load())
	}
	done := make(chan output, 1)
	go func() { done <- call("POST", route+"/create", body(rules[5])) }()
	select {
	case <-missing:
	case <-time.After(5 * time.Second):
		close(resume)
		t.Fatal("source not reached")
	}
	if _, err = db.Exec("UPDATE nodes SET token_hash='replaced' WHERE id=$1", names[0]); err != nil {
		t.Fatal(err)
	}
	close(resume)
	if out := <-done; out.Code != "201" || count() != 0 {
		t.Fatal("reenrollment during fetch published a job", out)
	}
	if _, err = db.Exec("UPDATE nodes SET token_hash=$2 WHERE id=$1", names[0], tokenDigest(tokens[0])); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 3)
	for i := range ids {
		out := call("POST", route+"/create", body(rules[i]))
		if out.Code != "200" || out.Data.JobID == "" {
			t.Fatalf("source %v: %s", rules[i].Source, out.Msg)
		}
		ids[i] = out.Data.JobID
	}
	if objects.Load() != 1 || direct.Load() != 5 || count() != 3 {
		t.Fatal("wrong source fetch count", objects.Load(), direct.Load(), count())
	}
	// Restart the Go handler over the same durable jobs before either node claims a lease.
	h = s.Handler(nil)
	runCtx, stop := context.WithCancel(t.Context())
	stopped := make(chan error, len(names))
	for i, name := range names {
		go func() {
			stopped <- nodeagent.Run(runCtx, nodeagent.Options{Root: roots[i], ServerURL: api.URL, NodeID: name, Token: tokens[i], PollInterval: 20 * time.Millisecond})
		}()
	}
	defer func() {
		stop()
		for range names {
			select {
			case err := <-stopped:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(5 * time.Second):
				t.Error("node did not stop")
			}
		}
	}()
	for i, id := range ids {
		expires := time.Now().Add(12 * time.Second)
		for {
			if err := s.ReconcileLegacyAppDeploy(t.Context()); err != nil {
				t.Fatal(err)
			}
			out := call("GET", route+"/logs/"+id, nil)
			if out.Code != "200" || out.Data.Status == "fail" || out.Data.Status == "timeout" || time.Now().After(expires) {
				t.Fatal(rules[i].Source, out)
			}
			if out.Data.Status == "success" {
				if len(out.Data.Stages) != len(names) || len(out.Data.Logs) != len(names) {
					t.Fatal("missing host logs", out)
				}
				for _, name := range names {
					if out.Data.Stages[name].FileJid == "" || out.Data.Stages[name].Status != "success" {
						t.Fatal(out)
					}
				}
				break
			}
			time.Sleep(30 * time.Millisecond)
		}
		for _, root := range roots {
			path := filepath.Join(root, "exchange", "main", "staging", []string{"local.cfg", "url/app.cfg", "s3/other.cfg"}[i])
			received, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(received, data) {
				t.Fatal("wrong target contents", path, err)
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			stat := info.Sys().(*syscall.Stat_t)
			if info.Mode().Perm() != 0750 || fmt.Sprint(stat.Uid) != current.Uid || fmt.Sprint(stat.Gid) != current.Gid {
				t.Fatal("wrong installed metadata", info.Mode())
			}
		}
		var cleared bool
		if err := db.QueryRow("SELECT payload IS NULL FROM liveops_basic_jobs WHERE job=$1", id).Scan(&cleared); err != nil || !cleared {
			t.Fatal("temporary payload retained", err)
		}
	}
}

func TestIACFileComponentLeaseAndRevocationPostgres(t *testing.T) {
	db := environmentTestDB(t)
	contents := []byte("immutable fixture\n")
	local := filepath.Join(t.TempDir(), "fixture.cfg")
	if err := os.WriteFile(local, contents, 0600); err != nil {
		t.Fatal(err)
	}
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	digest := releaseHash(contents)
	rule := legacyappmodel.IACFileRule{Environment: "main", App: "main", User: current.Username, Source: "local", Reference: "registered.cfg", LocalFile: local, Destination: "/liveops/files/landed.cfg", Mode: "0750", SHA256: digest}
	raw, _ := json.Marshal([]legacyappmodel.IACFileRule{rule})
	rules, err := legacyappmodel.ParseIACFileRegistry(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, IACFileRules: rules})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)
	actor := loginProjectionUser(t, h, "admin")
	const node = "receipt-node"
	token := strings.Repeat("bd", 24)
	if _, err = db.Exec("INSERT INTO nodes(id,project_id,name,environment,address,token_hash,last_seen) VALUES($1,'main',$1,'staging','192.0.2.23',$2,clock_timestamp())", node, tokenDigest(token)); err != nil {
		t.Fatal(err)
	}
	agentCall := func(method, path, lease string, payload any, want int) []byte {
		t.Helper()
		in, _ := json.Marshal(payload)
		req := httptest.NewRequest(method, nodeoperation.Prefix+path, bytes.NewReader(in))
		req.Header.Set("X-Node-ID", node)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Lease-Token", lease)
		req.Header.Set(nodeoperation.FileReceiptHeader, nodeoperation.FileReceiptVersion)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s HTTP %d, expected %d", path, rec.Code, want)
		}
		return rec.Body.Bytes()
	}
	admit := func() string {
		t.Helper()
		var accepted struct {
			Code, Msg string
			Data      struct{ JobID string }
		}
		input := map[string]any{"type": "file", "appid": "main", "agent": "go", "execUser": current.Username, "sourceType": "local", "filePath": rule.Reference, "targetPath": rule.Destination, "hosts": []string{node}, "timeout": 60}
		identityRequest(t, h, "POST", legacyappmodel.IACJobPrefix+"/create", input, actor, 200, &accepted)
		if accepted.Code != "200" || accepted.Data.JobID == "" {
			t.Fatal(accepted)
		}
		return accepted.Data.JobID
	}
	claim := func() *nodeoperation.Work {
		t.Helper()
		var q struct{ Work *nodeoperation.Work }
		if err := json.Unmarshal(agentCall("POST", "claim", "", nil, 200), &q); err != nil {
			t.Fatal(err)
		}
		return q.Work
	}
	observe := func(id string) string {
		t.Helper()
		if err := s.ReconcileLegacyAppDeploy(t.Context()); err != nil {
			t.Fatal(err)
		}
		var result struct {
			Code string
			Data struct{ Status string }
		}
		identityRequest(t, h, "GET", legacyappmodel.IACJobPrefix+"/logs/"+id, nil, actor, 200, &result)
		if result.Code != "200" {
			t.Fatal(result)
		}
		return result.Data.Status
	}
	// An installation registry change between acceptance and the agent poll
	// closes the queued job. Re-enabling the registration cannot resend it.
	first := admit()
	old := httptest.NewRequest("POST", nodeoperation.Prefix+"claim", nil)
	old.Header.Set("X-Node-ID", node)
	old.Header.Set("Authorization", "Bearer "+token)
	reply := httptest.NewRecorder()
	h.ServeHTTP(reply, old)
	var legacy struct{ Work *nodeoperation.Work }
	if reply.Code != 200 || json.Unmarshal(reply.Body.Bytes(), &legacy) != nil || legacy.Work != nil {
		t.Fatal("older agent claimed a file operation requiring a metadata receipt")
	}
	s.options.IACFileRules = nil
	if claim() != nil {
		t.Fatal("removed registration issued a lease")
	}
	s.options.IACFileRules = rules
	if observe(first) != "fail" || claim() != nil {
		t.Fatal("revoked job was not terminal")
	}
	second := admit()
	w := claim()
	if w == nil || claim() != nil {
		t.Fatal("durable lease not exclusive")
	}
	// A second service with the same DB is the ordinary restart path.
	restarted, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, IACFileRules: rules})
	if err != nil {
		t.Fatal(err)
	}
	s = restarted
	h = s.Handler(nil)
	if claim() != nil {
		t.Fatal("running target claimed again after restart")
	}
	if _, err = db.Exec("UPDATE memberships SET role='viewer' WHERE user_id='initial-admin' AND project_id='main'"); err != nil {
		t.Fatal(err)
	}
	agentCall("GET", w.ID+"/file", w.Lease, nil, 403)
	if _, err = db.Exec("UPDATE memberships SET role='admin' WHERE user_id='initial-admin' AND project_id='main'"); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(agentCall("GET", w.ID+"/file", w.Lease, nil, 200), contents) {
		t.Fatal("claimed bytes differ")
	}
	receipt := nodeoperation.Result{Success: true, Message: rule.Destination, SHA256: digest, FileUser: current.Username, FileMode: "0750", OwnerPrimaryGroup: true}
	wrong := receipt
	wrong.FileMode = "0777"
	agentCall("POST", w.ID+"/result", w.Lease, wrong, 422)
	if observe(second) != "running" {
		t.Fatal("unverified result advanced job")
	}
	agentCall("POST", w.ID+"/result", w.Lease, receipt, 200)
	agentCall("POST", w.ID+"/result", w.Lease, receipt, 200)
	if observe(second) != "success" {
		t.Fatal("matching receipt did not complete job")
	}
	third := admit()
	w = claim()
	if w == nil {
		t.Fatal("missing deadline test job")
	}
	if _, err = db.Exec("UPDATE liveops_basic_jobs SET deadline=clock_timestamp()-interval '1 second' WHERE job=$1", third); err != nil {
		t.Fatal(err)
	}
	agentCall("POST", w.ID+"/result", w.Lease, receipt, 409)
	if observe(third) != "timeout" || claim() != nil {
		t.Fatal("expired lease was retried or accepted")
	}
}
