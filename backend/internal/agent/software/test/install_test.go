package software_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hiops/internal/agent/software"
	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

func sum(text string) string {
	h := sha256.Sum256([]byte(text))
	return hex.EncodeToString(h[:])
}

func fixture(task, payload, config string) *agentproto.ReleaseWork {
	return &agentproto.ReleaseWork{ReleaseID: "R" + task, TaskID: task, Attempt: 1, LeaseToken: strings.Repeat("a", 64), LeaseSeconds: 75, Application: "catalog",
		ArtifactID: "a1", Filename: "../ignored.zip", Size: int64(len(payload)), SHA256: sum(payload), ConfigSize: int64(len(config)), ConfigSHA256: sum(config), InstallKey: task}
}

func TestInstallAndReplay(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Node-ID") != "n1" || r.Header.Get("Authorization") != "Bearer test" ||
			r.Header.Get("X-Lease-Token") != strings.Repeat("a", 64) {
			t.Error("missing bound authentication")
		}
		switch r.URL.Path {
		case "/agent/v1/tasks/t1/artifact":
			fmt.Fprint(w, "first")
		case "/agent/v1/tasks/t2/artifact":
			fmt.Fprint(w, "second")
		case "/agent/v1/tasks/t1/config":
			fmt.Fprint(w, "value=1")
		case "/agent/v1/tasks/t2/config":
			fmt.Fprint(w, "value=2")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	a, err := newAgent(transport.Options{ServerURL: server.URL, Root: t.TempDir(), NodeID: "n1", Token: "test"})
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range []*agentproto.ReleaseWork{fixture("t1", "first", "value=1"), fixture("t2", "second", "value=2"), fixture("t1", "first", "value=1")} {
		if err := software.ValidateWork(job); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		dir, err := a.Stage(ctx, job)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		if err = a.Install(context.Background(), job, dir); err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dir)
		if current, err := a.VerifyCurrent(job); err != nil || !current {
			t.Fatalf("current=%t, err=%v", current, err)
		}
		config, err := os.ReadFile(filepath.Join(a.Opts.Root, "catalog", "current", "config"))
		if err != nil || sum(string(config)) != job.ConfigSHA256 {
			t.Fatalf("config=%q, err=%v", config, err)
		}
		job.ConfigSize = 0
		job.Reconcile = true
		if err := software.ValidateWork(job); err != nil {
			t.Fatal(err)
		}
		if current, err := a.VerifyCurrent(job); err != nil || !current {
			t.Fatal("receipt check needs only the digest", err)
		}
		if _, err := a.Stage(t.Context(), job); err == nil {
			t.Fatal("reconciliation may not stage files")
		}
	}
}

func TestRejectArchivePathsAndDigestMismatch(t *testing.T) {
	w := fixture("t1", "first", "value=1")
	w.Application = "../other"
	if software.ValidateWork(w) == nil {
		t.Fatal("accepted invalid application")
	}
	w = fixture("t1", "first", "value=1")
	w.ConfigSHA256 = "changed"
	if software.ValidateWork(w) == nil {
		t.Fatal("accepted invalid configuration digest")
	}
	w = fixture("t1", "first", "value=1")
	w.Size = 10<<30 + 1
	w.ConfigSize = 10<<30 + 2
	if err := software.ValidateWork(w); err != nil {
		t.Fatal(err)
	}

}

func TestRejectOutsideDirectoryLink(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "catalog")); err != nil {
		t.Fatal(err)
	}
	a := software.NewManagerForTest(transport.Options{Root: root}, "", nil, nil, nil, nil)
	if _, _, err := a.Locations(fixture("t1", "first", "value=1")); err == nil {
		t.Fatal("followed installation directory link")
	}
	if children, err := os.ReadDir(outside); err != nil || len(children) != 0 {
		t.Fatalf("outside changed: %v, %v", children, err)
	}
}
