//go:build linux

package operation_test

import (
	"encoding/json"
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
)

func TestCollectionCapabilityNeedsControlledRoot(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "exchange")
	if os.Mkdir(dir, 0700) != nil || os.Symlink(dir, filepath.Join(base, "alias")) != nil {
		t.Fatal("workspace fixture failed")
	}
	a, err := user.Current()
	if err != nil {
		t.Fatal("identity unavailable")
	}
	for _, tc := range []struct {
		name, path, prefix string
		advertise          bool
	}{
		{"private", dir, agentproto.CollectionRoot, true},
		{"absent", filepath.Join(base, "absent"), "", false},
		{"symlink", filepath.Join(base, "alias"), "", false},
		{"relative", "relative", "", false},
		{"other-prefix", dir, "/other", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				version, account := r.Header.Get(agentproto.CollectionHeader), r.Header.Get(agentproto.CollectionUserHeader)
				if tc.advertise {
					if version != agentproto.CollectionVersion || account != a.Username || r.Header.Get(agentproto.CollectionStreamHeader) != agentproto.CollectionStreamVersion {
						t.Error("identity declaration missing")
					}
				} else if version != "" || account != "" || r.Header.Get(agentproto.CollectionStreamHeader) != "" {
					t.Error("advertised unavailable capability")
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
	must(os.WriteFile(sample("hard"), []byte("sample"), 0600))
	must(os.Link(sample("hard"), sample("second")))
	must(os.Symlink("ok", sample("link")))
	must(os.Symlink(".", sample("alias")))
	must(os.Mkdir(sample("untrusted"), 0700))
	must(os.Chmod(sample("untrusted"), 0770))
	must(os.WriteFile(sample("untrusted/file"), []byte("sample"), 0600))
	must(os.WriteFile(sample("wide"), []byte("sample"), 0600))
	must(os.Chmod(sample("wide"), 0660))
	must(os.WriteFile(sample("large"), nil, 0600))
	must(os.Truncate(sample("large"), agentproto.CollectionMaxBytes+1))

	for _, tc := range []struct {
		name, file string
		readCheck  bool
	}{
		{"other-identity", "ok", false}, {"missing-user", "ok", false}, {"root", "ok", false}, {"mixed-action", "ok", false},
		{"traversal", "../ok", false}, {"invalid-lease", "ok", false}, {"revoked", "ok", true}, {"old-server", "ok", true},
		{"wrong-path", "ok", true}, {"canceled", "ok", true}, {"missing", "missing", true}, {"empty", "empty", true},
		{"directory", "untrusted", true}, {"symlink", "link", true}, {"intermediate-link", "alias/ok", true},
		{"hardlink", "hard", true}, {"writable-dir", "untrusted/file", true}, {"writable-file", "wide", true}, {"oversize", "large", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			work := agentproto.OperationWork{Kind: agentproto.CollectionKind, ID: "target", Lease: strings.Repeat("a", 64), Application: "sample", Environment: "staging", Path: agentproto.CollectionRoot + "/" + tc.file, User: u.Username, Timeout: 120}
			switch tc.name {
			case "other-identity":
				work.User = "different-test-account"
			case "missing-user":
				work.User = ""
			case "root":
				work.User = "root"
			case "mixed-action":
				work.StageArtifact = &agentproto.StageArtifactWork{}
			case "invalid-lease":
				work.Lease = "invalid"
			}
			var checks, uploads atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.URL.Path != agentproto.OperationPrefix+work.ID+"/heartbeat" {
					uploads.Add(1)
					w.WriteHeader(403)
					return
				}
				checks.Add(1)
				if r.Header.Get("X-Lease-Token") != work.Lease || r.Header.Get(agentproto.CollectionHeader) != agentproto.CollectionVersion || r.Header.Get(agentproto.CollectionUserHeader) != u.Username {
					t.Error("authorization missing on read check")
					w.WriteHeader(403)
					return
				}
				reply := agentproto.OperationHeartbeatResponse{Status: "running", CollectionBinding: agentproto.CollectionBinding(work.ID, work.Application, work.Environment, work.User, work.Path)}
				switch tc.name {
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
			defer server.Close()
			node := newTestAgent(Options{ExchangeRoot: root}, server.URL, server.Client())
			out, uploaded := node.ApplyBasicOperation(t.Context(), &work)
			if out.Success || uploaded || out.Message == "" || strings.Contains(out.Message, root) || uploads.Load() != 0 || (checks.Load() == 1) != tc.readCheck {
				t.Fatal("invalid handoff, upload, or error disclosure")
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
