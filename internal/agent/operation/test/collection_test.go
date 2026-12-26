//go:build linux

package operation_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"hiops/internal/agent/operation"
	"hiops/internal/agentproto"

	"golang.org/x/sys/unix"
)

// Every Linux node announces its own account, root included. The exchange
// area is optional: it only serves workspace paths. Nothing is created.
func TestCollectionCapabilityAnnouncesAccount(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "exchange")
	if os.Mkdir(dir, 0700) != nil || os.Symlink(dir, filepath.Join(base, "alias")) != nil {
		t.Fatal("workspace fixture failed")
	}
	a, err := user.Current()
	if err != nil {
		t.Fatal("identity unavailable")
	}
	for _, tc := range []struct{ name, path, prefix string }{
		{"private", dir, agentproto.CollectionRoot},
		{"absent", filepath.Join(base, "absent"), ""},
		{"symlink", filepath.Join(base, "alias"), ""},
		{"other-prefix", dir, "/other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Header.Get(agentproto.CollectionHeader) != agentproto.CollectionVersion || r.Header.Get(agentproto.CollectionUserHeader) != a.Username ||
					r.Header.Get(agentproto.CollectionStreamHeader) != agentproto.CollectionStreamVersion || r.Header.Get(agentproto.CollectionScopeHeader) != agentproto.CollectionScopeVersion {
					t.Error("account declaration missing")
				}
				w.Write([]byte(`{"work":null}`))
			}))
			defer server.Close()
			node := newTestAgent(Options{Root: base, ExchangeRoot: tc.path, ExchangePrefix: tc.prefix}, server.URL, server.Client())
			if err := node.ServeBasicOperation(t.Context()); err != nil || calls.Load() != 1 {
				t.Fatal("claim flow failed")
			}
		})
	}
	if _, err := os.Stat(filepath.Join(base, "absent")); !os.IsNotExist(err) {
		t.Fatal("claim created a workspace")
	}
}

// collectionServer answers the read check with the exact binding and keeps
// the upload body. It never negotiates streaming, like a v1 server.
func collectionServer(t *testing.T, work *agentproto.OperationWork, deny string, uploaded *[]byte) (*httptest.Server, *atomic.Int32, *atomic.Int32) {
	var checks, uploads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != agentproto.OperationPrefix+work.ID+"/heartbeat" {
			uploads.Add(1)
			if uploaded == nil || r.Method != "PUT" {
				w.WriteHeader(403)
				return
			}
			*uploaded, _ = io.ReadAll(r.Body)
			w.WriteHeader(200)
			return
		}
		checks.Add(1)
		if r.Header.Get("X-Lease-Token") != work.Lease || r.Header.Get(agentproto.CollectionHeader) != agentproto.CollectionVersion || r.Header.Get(agentproto.CollectionUserHeader) != work.User {
			t.Error("authorization missing on read check")
			w.WriteHeader(403)
			return
		}
		reply := agentproto.OperationHeartbeatResponse{Status: "running", CollectionBinding: agentproto.CollectionBinding(work.ID, work.Application, work.Environment, work.User, work.Path)}
		switch deny {
		case "revoked":
			w.WriteHeader(403)
			return
		case "old-server":
			reply.CollectionBinding = ""
		case "wrong-path":
			reply.CollectionBinding = agentproto.CollectionBinding(work.ID, work.Application, work.Environment, work.User, work.Path+"-changed")
		case "canceled":
			reply.Status = "canceled"
		}
		json.NewEncoder(w).Encode(reply)
	}))
	return server, &checks, &uploads
}

func TestCollectionRejectsInvalidScopeBeforeUpload(t *testing.T) {
	u, err := user.Current()
	if err != nil {
		t.Fatal("agent identity unavailable")
	}
	root := t.TempDir()
	dir := filepath.Join(root, "sample", "staging")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal("cannot prepare isolated sample")
		}
	}
	must(os.MkdirAll(dir, 0700))
	sample := func(name string) string { return filepath.Join(dir, name) }
	must(os.WriteFile(sample("ok"), []byte("sample"), 0600))
	must(os.WriteFile(sample("empty"), nil, 0600))
	must(os.Mkdir(sample("folder"), 0700))
	must(unix.Mkfifo(sample("fifo"), 0600))
	must(os.Symlink("loop-b", sample("loop-a")))
	must(os.Symlink("loop-a", sample("loop-b")))
	must(os.WriteFile(sample("large"), nil, 0600))
	must(os.Truncate(sample("large"), agentproto.CollectionMaxBytes+1))
	must(os.WriteFile(sample("locked"), []byte("sample"), 0))

	for _, tc := range []struct {
		name, file, message string
		readCheck           bool
	}{
		{"other-identity", "ok", "", false}, {"missing-user", "ok", "", false}, {"mixed-action", "ok", "", false},
		{"traversal", "../ok", "", false}, {"invalid-lease", "ok", "", false}, {"revoked", "ok", "", true}, {"old-server", "ok", "", true},
		{"wrong-path", "ok", "", true}, {"canceled", "ok", "", true}, {"missing", "missing", "文件不存在", true}, {"empty", "empty", "文件为空", true},
		{"directory", "folder", "不是普通文件", true}, {"fifo", "fifo", "不是普通文件", true}, {"link-loop", "loop-a", "成环", true},
		{"oversize", "large", "超过大小上限", true}, {"no-permission", "locked", "节点程序账号 " + u.Username + " 没有读权限", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "no-permission" && os.Geteuid() == 0 {
				t.Skip("root reads files without read permission bits")
			}
			work := agentproto.OperationWork{Kind: agentproto.CollectionKind, ID: "target", Lease: strings.Repeat("a", 64), Application: "sample", Environment: "staging", Path: agentproto.CollectionRoot + "/" + tc.file, User: u.Username, Timeout: 120}
			switch tc.name {
			case "other-identity":
				work.User = "different-test-account"
			case "missing-user":
				work.User = ""
			case "mixed-action":
				work.StageArtifact = &agentproto.StageArtifactWork{}
			case "invalid-lease":
				work.Lease = "invalid"
			}
			server, checks, uploads := collectionServer(t, &work, tc.name, nil)
			defer server.Close()
			node := newTestAgent(Options{ExchangeRoot: root}, server.URL, server.Client())
			out, uploaded := node.ApplyBasicOperation(t.Context(), &work)
			if out.Success || uploaded || out.Message == "" || strings.Contains(out.Message, root) || uploads.Load() != 0 || (checks.Load() == 1) != tc.readCheck {
				t.Fatalf("invalid handoff, upload, or error disclosure: %q", out.Message)
			}
			if !strings.Contains(out.Message, tc.message) {
				t.Fatalf("message %q does not name the reason %q", out.Message, tc.message)
			}
		})
	}
}

// Files are read like any ordinary open: links, hard links, hidden names,
// group or world writable files and directories are all collected, and a
// link may point anywhere on the host (2026-12-15).
func TestCollectionReadsAnyReadableFile(t *testing.T) {
	u, err := user.Current()
	if err != nil {
		t.Fatal("agent identity unavailable")
	}
	root, outside := t.TempDir(), t.TempDir()
	dir := filepath.Join(root, "sample", "staging")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal("cannot prepare isolated sample")
		}
	}
	must(os.MkdirAll(dir, 0700))
	sample := func(name string) string { return filepath.Join(dir, name) }
	must(os.WriteFile(sample("ok"), []byte("sample"), 0600))
	must(os.Symlink("ok", sample("link")))
	must(os.Symlink(".", sample("alias")))
	must(os.WriteFile(filepath.Join(outside, "elsewhere"), []byte("outside"), 0600))
	must(os.Symlink(filepath.Join(outside, "elsewhere"), sample("absolute-link")))
	must(os.Link(sample("ok"), sample("hard")))
	must(os.Mkdir(sample("shared"), 0777))
	must(os.Chmod(sample("shared"), 0777))
	must(os.WriteFile(sample("shared/file"), []byte("shared"), 0666))
	must(os.Chmod(sample("shared/file"), 0666))
	must(os.WriteFile(sample(".hidden"), []byte("hidden"), 0600))
	must(os.WriteFile(sample("gc-10:00.log"), []byte("colon"), 0600))

	for _, tc := range []struct{ name, file, want string }{
		{"symlink", "link", "sample"}, {"intermediate-link", "alias/ok", "sample"}, {"link-outside", "absolute-link", "outside"},
		{"hardlink", "hard", "sample"}, {"writable-dir-and-file", "shared/file", "shared"}, {"hidden", ".hidden", "hidden"},
		{"colon", "gc-10:00.log", "colon"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := agentproto.OperationWork{Kind: agentproto.CollectionKind, ID: "target", Lease: strings.Repeat("d", 64), Application: "sample", Environment: "staging", Path: agentproto.CollectionRoot + "/" + tc.file, User: u.Username, Timeout: 120}
			var body []byte
			server, checks, uploads := collectionServer(t, &work, "", &body)
			defer server.Close()
			node := newTestAgent(Options{ExchangeRoot: root}, server.URL, server.Client())
			out, uploaded := node.ApplyBasicOperation(t.Context(), &work)
			if !uploaded || checks.Load() != 1 || uploads.Load() != 1 || string(body) != tc.want {
				t.Fatalf("not collected: %q uploaded=%t body=%q", out.Message, uploaded, body)
			}
		})
	}
}

func TestCollectionWireRejectsAmbiguousFields(t *testing.T) {
	var w = agentproto.OperationWork{Kind: agentproto.CollectionKind, ID: "target", Lease: strings.Repeat("b", 64), Application: "sample", Environment: "staging", Path: agentproto.CollectionRoot + "/collect/report.txt", User: "sample", Timeout: 120}
	raw, _ := json.Marshal(w)
	for _, extra := range []string{`,"modelFile":null`, `,"group":""`, `,"credential":"test"`, `,"extra":true`} {
		body := `{"work":` + strings.TrimSuffix(string(raw), "}") + extra + "}}"
		if _, err := operation.DecodeBasicOperationClaim(strings.NewReader(body)); err == nil {
			t.Fatal("ambiguous collection work accepted")
		}
	}
}

func TestCollectionOldServerKeepsOriginalLimit(t *testing.T) {
	u, err := user.Current()
	if err != nil {
		t.Fatal("missing test identity")
	}
	root := t.TempDir()
	dir := filepath.Join(root, "fixture", "staging")
	if os.MkdirAll(dir, 0700) != nil {
		t.Fatal("workspace fixture")
	}
	file := filepath.Join(dir, "report")
	if os.WriteFile(file, []byte("sample"), 0600) != nil {
		t.Fatal("file fixture")
	}
	w := agentproto.OperationWork{Kind: agentproto.CollectionKind, ID: "target", Lease: strings.Repeat("c", 64), Application: "fixture", Environment: "staging", User: u.Username, Path: agentproto.CollectionRoot + "/report", Timeout: 120}
	var puts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			if r.Header.Get(agentproto.CollectionStreamHeader) != agentproto.CollectionStreamVersion {
				t.Error("missing capability request")
			}
			// Exact v1 binding, but no new server capability.
			_ = json.NewEncoder(out).Encode(agentproto.OperationHeartbeatResponse{Status: "running", CollectionBinding: agentproto.CollectionBinding(w.ID, w.Application, w.Environment, w.User, w.Path)})
			return
		}
		if r.Method != "PUT" || r.Header.Get(agentproto.CollectionStreamHeader) != "" {
			t.Error("unnegotiated stream")
		}
		puts.Add(1)
		out.WriteHeader(200)
	}))
	defer server.Close()
	node := newTestAgent(Options{ExchangeRoot: root}, server.URL, server.Client())
	if _, uploaded := node.ApplyBasicOperation(t.Context(), &w); !uploaded || puts.Load() != 1 {
		t.Fatal("old server small upload rejected")
	}
	if os.Truncate(file, agentproto.CollectionMaxBytes+1) != nil {
		t.Fatal("oversize fixture")
	}
	if out, uploaded := node.ApplyBasicOperation(t.Context(), &w); out.Success || uploaded || puts.Load() != 1 {
		t.Fatal("old server received an oversized upload")
	}
}
