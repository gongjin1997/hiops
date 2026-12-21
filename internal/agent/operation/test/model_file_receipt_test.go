package operation_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/agentproto"
)

func TestModelFilePauseAndRestartReplaysReceiptWithoutAnotherDelivery(t *testing.T) {
	for _, restartPhase := range []string{"savedReceipt", "afterRename"} {
		t.Run(restartPhase, func(t *testing.T) {
			root := t.TempDir()
			account, err := user.Current()
			if err != nil {
				t.Fatal(err)
			}
			wanted := []byte("registered model fixture\n")
			digest := sha256.Sum256(wanted)
			work := agentproto.OperationWork{
				ID: "target-fixture", Lease: strings.Repeat("1", 64), Kind: "sendfile", Application: "fixture-app", Environment: "fixture-zone",
				Path: "/opt/hiops/files/model-fixture.txt", Size: int64(len(wanted)), SHA256: hex.EncodeToString(digest[:]), Mode: 0600,
				OwnerPrimaryGroup: true, User: account.Uid, Timeout: 60,
				ModelFile: &agentproto.ModelFileWork{Deadline: time.Now().Add(time.Minute).UTC()},
			}
			var paused, loseReceipt atomic.Bool
			paused.Store(true)
			loseReceipt.Store(true)
			var claimed, requests, downloaded, reported atomic.Int32
			file := filepath.Join(root, "exchange", work.Application, work.Environment, "model-fixture.txt")
			if restartPhase == "afterRename" {
				file = filepath.Join(root, "absolute", "model-fixture.txt")
				work.Path = file
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case agentproto.OperationPrefix + "claim":
					if r.Header.Get(agentproto.ModelFileHeader) == agentproto.ModelFileVersion && claimed.CompareAndSwap(0, 1) {
						json.NewEncoder(w).Encode(map[string]any{"work": work})
						return
					}
					json.NewEncoder(w).Encode(map[string]any{"work": nil})
				case agentproto.OperationPrefix + work.ID + "/file":
					if r.Header.Get("X-Lease-Token") != work.Lease {
						http.Error(w, "wrong lease", http.StatusForbidden)
						return
					}
					requests.Add(1)
					if paused.Load() {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					downloaded.Add(1)
					w.Write(wanted)
				case agentproto.OperationPrefix + work.ID + "/result":
					var got agentproto.OperationResult
					data, err := os.ReadFile(file)
					if err != nil || !bytes.Equal(data, wanted) || r.Header.Get("X-Lease-Token") != work.Lease ||
						json.NewDecoder(r.Body).Decode(&got) != nil || !got.Equal(modelFileSuccess(&work)) {
						t.Error("model receipt did not correspond to the original lease and real local file")
						w.WriteHeader(http.StatusUnprocessableEntity)
						return
					}
					reported.Add(1)
					if loseReceipt.Load() {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					json.NewEncoder(w).Encode(got)
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			opts := Options{Root: root, NodeID: "fixture-node", Token: "fixture-credential"}
			step := func(a *agent) {
				t.Helper()
				if err := a.ServeBasicOperation(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			agentBeforeRestart := newTestAgent(opts, server.URL, server.Client())
			step(agentBeforeRestart)
			if _, err := os.Stat(file); !os.IsNotExist(err) || requests.Load() != 1 || downloaded.Load() != 0 || reported.Load() != 0 {
				t.Fatal("paused model leaked bytes or sent a terminal receipt")
			}
			dir := filepath.Join(root, modelFileDirectory)
			record, err := agentBeforeRestart.LoadPendingModelFile(dir)
			if err != nil || record == nil || record.Work.Lease != work.Lease || record.Result != nil {
				t.Fatal("pause lost the original private lease")
			}

			paused.Store(false)
			step(newTestAgent(opts, server.URL, server.Client()))
			if downloaded.Load() != 1 || reported.Load() != 1 {
				t.Fatal("resuming did not use the checked original file download")
			}
			record, err = agentBeforeRestart.LoadPendingModelFile(dir)
			if err != nil || record == nil || !record.Prepared || record.Result == nil {
				t.Fatal("lost response discarded the node's durable result")
			}
			if restartPhase == "afterRename" {
				// Reproduce a stop between the verified atomic rename and
				// persistence of the receipt. The bytes on disk remain real.
				record.Result = nil
				if err := savePendingModelFile(dir, record); err != nil {
					t.Fatal(err)
				}
			}
			loseReceipt.Store(false)
			step(newTestAgent(opts, server.URL, server.Client()))
			if claimed.Load() != 1 || downloaded.Load() != 1 || reported.Load() != 2 {
				t.Fatal("restart did not replay exactly one receipt for the original delivery")
			}
			if pending, err := agentBeforeRestart.LoadPendingModelFile(dir); err != nil || pending != nil {
				t.Fatal("acknowledged model file lease was not cleared")
			}
		})
	}
}

func TestAbsoluteFileDispatch(t *testing.T) {
	dir := t.TempDir()
	// D62 preserves existing directories. Set a private mode distinct from
	// newly created parents, independent of the test runner's umask.
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	data := []byte("new file\n")
	sum := sha256.Sum256(data)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(data) }))
	defer server.Close()
	a := newTestAgent(Options{Root: dir, NodeID: "node", Token: "fixture"}, server.URL, server.Client())
	file := filepath.Join(dir, "delivery", "sub", "file.txt")
	work := agentproto.OperationWork{Kind: "sendfile", Application: "demo", Environment: "stage", ID: "job", Path: file, Mode: 0640, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:]), Lease: strings.Repeat("x", 64)}
	run := func(ok bool) {
		t.Helper()
		result, _ := a.ApplyBasicOperation(t.Context(), &work)
		if result.Success != ok {
			t.Fatalf("result success=%v, %s", result.Success, result.Message)
		}
	}
	run(true)
	for path, mode := range map[string]os.FileMode{dir: 0700, filepath.Dir(file): 0755, filepath.Join(dir, "delivery"): 0755, file: 0640} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != mode {
			t.Fatalf("mode for %s: got %04o, want %04o", path, got, mode)
		}
	}
	if raw, err := os.ReadFile(file); err != nil || !bytes.Equal(raw, data) {
		t.Fatal("file missing or incorrect")
	}
	if err := os.WriteFile(file, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	digest := work.SHA256
	work.SHA256 = strings.Repeat("0", 64)
	run(false)
	work.SHA256 = digest
	if b, err := os.ReadFile(file); err != nil || string(b) != "keep" {
		t.Fatal("digest failure overwrote destination")
	}
	if matches, _ := filepath.Glob(filepath.Join(filepath.Dir(file), ".hiops-*")); len(matches) > 0 {
		t.Fatal("temporary file left behind")
	}
	// Links in the path are followed like cp and mkdir -p: an absolute link
	// to a directory (/opt/app/current), a relative one, and a linked file,
	// which is replaced where it points and stays a link. A link to nowhere
	// fails and says so.
	reset := func() {
		t.Helper()
		if err := os.WriteFile(file, []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, link := range []struct{ name, target string }{
		{"current", filepath.Dir(file)}, {"relative", filepath.Join("delivery", "sub")}, {"file-link.txt", file},
	} {
		if err := os.Symlink(link.target, filepath.Join(dir, link.name)); err != nil {
			t.Fatal(err)
		}
		reset()
		work.Path = filepath.Join(dir, link.name)
		if link.name != "file-link.txt" {
			work.Path = filepath.Join(work.Path, "file.txt")
		}
		run(true)
		if b, err := os.ReadFile(file); err != nil || !bytes.Equal(b, data) {
			t.Fatalf("write through %s did not reach the linked file", link.name)
		}
		if info, err := os.Lstat(filepath.Join(dir, link.name)); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("link %s was replaced", link.name)
		}
	}
	if err := os.Symlink(filepath.Join(dir, "absent"), filepath.Join(dir, "dangling")); err != nil {
		t.Fatal(err)
	}
	work.Path = filepath.Join(dir, "dangling", "file.txt")
	if result, _ := a.ApplyBasicOperation(t.Context(), &work); result.Success || result.Message != "目标路径里的链接指向不存在的位置" {
		t.Fatalf("link to nowhere: %v %s", result.Success, result.Message)
	}
	work.Path = file
	work.Kind = "pushfile"
	run(false)
	if os.Geteuid() != 0 {
		locked := filepath.Join(dir, "locked")
		if err := os.Mkdir(locked, 0500); err != nil {
			t.Fatal(err)
		}
		work.Path = filepath.Join(locked, "file.txt")
		work.Kind = "sendfile"
		result, _ := a.ApplyBasicOperation(t.Context(), &work)
		if result.Success || !strings.Contains(result.Message, "没有写权限") || strings.Contains(result.Message, dir) {
			t.Fatal("missing safe permission error")
		}
	}
}
