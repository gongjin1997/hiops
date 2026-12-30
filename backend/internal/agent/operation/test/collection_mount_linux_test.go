package operation_test

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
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
	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"

	"golang.org/x/sys/unix"
)

func TestCollectionRegisteredRoot(t *testing.T) {
	u, err := user.Current()
	if err != nil || !agentproto.ValidCollectionUser(u.Username) {
		t.Fatal("named account required")
	}
	// Keep the registered directory independent of the exchange and of TMPDIR.
	base, err := os.MkdirTemp("/tmp", "collection-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	exchange := t.TempDir()
	root := filepath.Join(base, "logs")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(root+"/app", 0700))
	must(os.WriteFile(root+"/app/file", []byte("fixture"), 0600))
	must(os.Symlink("logs", base+"/alias"))
	must(os.Symlink("file", root+"/app/link"))
	must(os.Symlink("app", root+"/alias"))
	must(os.Mkdir(base+"/wide", 0700))
	must(os.Chmod(base+"/wide", 0770))
	must(os.WriteFile(base+"/wide/file", []byte("fixture"), 0600))

	check := func(name, dir, path, private, want string, tail int64) {
		t.Run(name, func(t *testing.T) {
			w := agentproto.OperationWork{Kind: agentproto.CollectionKind, ID: "target", Lease: strings.Repeat("a", 64), Environment: "zone", User: u.Username, Timeout: 120, Path: path,
				Collection: &agentproto.CollectionOptions{DirectoryID: strings.Repeat("b", 32), Revision: 1, Root: dir, TailBytes: tail}}
			var checks, uploads atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
				if r.Method == "POST" && r.URL.Path == agentproto.OperationPrefix+w.ID+"/heartbeat" {
					checks.Add(1)
					out.Header().Set(agentproto.CollectionHeader, agentproto.CollectionVersion)
					_ = json.NewEncoder(out).Encode(agentproto.OperationHeartbeatResponse{Status: "running", CollectionBinding: agentproto.CollectionReadBinding(w.ID, w.Environment, w.User, w.Path, w.Collection)})
					return
				}
				uploads.Add(1)
				b, err := io.ReadAll(io.LimitReader(r.Body, 16))
				digest := fmt.Sprintf("%x", sha256.Sum256(b))
				if want == "" || r.Method != "PUT" || err != nil || string(b) != want || r.Header.Get(agentproto.CollectionSourceHeader) != "7" || r.Header.Get("X-Content-Sha256") != digest {
					t.Error("unexpected upload")
				}
				_ = json.NewEncoder(out).Encode(agentproto.OperationResult{Success: true, FileUser: w.User, SHA256: digest})
			}))
			defer srv.Close()
			node := operation.NewRunnerForTest(transport.Options{Root: private, ExchangeRoot: exchange}, srv.URL, srv.Client())
			result, uploaded := node.ApplyBasicOperation(t.Context(), &w)
			var expected int32
			if want != "" {
				expected = 1
			} else if result.Message == "" || strings.Contains(result.Message, dir) {
				t.Error("missing or unsafe refusal")
			}
			if checks.Load() != 1 || uploaded != (want != "") || uploads.Load() != expected {
				t.Fatalf("checks=%d uploads=%d uploaded=%t", checks.Load(), uploads.Load(), uploaded)
			}
		})
	}
	// Registered directories are read like any path: links anywhere in the
	// path, writable directories and the node's own directories are fine.
	check("ordinary", root, "app/file", "", "fixture", 0)
	check("root-link", base+"/alias", "app/file", "", "fixture", 0)
	check("ancestor-link", base+"/alias/app", "file", "", "fixture", 0)
	check("file-link", root, "app/link", "", "fixture", 0)
	check("child-link", root, "alias/file", "", "fixture", 0)
	check("writable-root", base+"/wide", "file", "", "fixture", 0)
	check("node-own-directory", root, "app/file", root+"/app", "fixture", 0)
	check("missing", root, "app/absent", "", "", 0)

	// The isolated mount fixture binds a read-only tree at /data/logs, then
	// binds a second directory and a single file inside it. No mount privilege
	// is needed by this process. Verify the fixture really crosses mounts, then
	// collect across them.
	if os.Getenv("HIOPS_TEST_COLLECTION_MOUNTS") == "1" {
		const mounted = "/data/logs"
		assertCross := func(base int, path string) {
			t.Helper()
			fd, err := unix.Openat2(base, path, &unix.OpenHow{Flags: unix.O_PATH | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_XDEV | unix.RESOLVE_NO_SYMLINKS})
			if fd >= 0 {
				unix.Close(fd)
			}
			if !errors.Is(err, unix.EXDEV) {
				t.Fatalf("expected mount crossing for %s: %v", path, err)
			}
		}
		assertCross(unix.AT_FDCWD, mounted)
		d, err := os.Open(mounted)
		must(err)
		defer d.Close()
		for _, rel := range []string{"nested/file", "other"} {
			assertCross(int(d.Fd()), rel)
			b, err := os.ReadFile(mounted + "/" + rel)
			if err != nil || string(b) != "fixture" {
				t.Fatal("nested fixture is not readable")
			}
		}
		check("mounted-root", mounted, "app/file", "", "fixture", 0)
		check("mounted-parent", mounted+"/app", "file", "", "ure", 3)
		check("nested-mount", mounted, "nested/file", "", "fixture", 0)
		check("file-mount", mounted, "other", "", "fixture", 0)
		check("mounted-node-own", mounted, "app/file", mounted+"/app", "fixture", 0)
		check("mounted-link", mounted, "app/link", "", "fixture", 0)
	}
}
