package transport_test

import (
	"bytes"
	"crypto/sha256"
	"crypto/sha512"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/agent/transport"
)

// Force a real process death after part of an authenticated response, then
// start a client with a fresh lease. No in-memory hash or retry state survives.
func TestReceiveAfterProcessExit(t *testing.T) {
	const first = 5<<20 + 17
	data := bytes.Repeat([]byte("01234567"), 1<<20)
	run := func(dir, base, lease string, archive bool) error {
		client := transport.Client{Base: base, HTTP: http.DefaultClient, Opts: transport.Options{NodeID: "n1", Token: "test"}}
		size, digest := int64(len(data)), fmt.Sprintf("%x", sha256.Sum256(data))
		if archive {
			size, digest = -1, fmt.Sprintf("%x", sha512.Sum512(data))
		}
		return client.DownloadTo(t.Context(), dir, "existing", "/file", lease, size, digest, true)
	}
	if server := os.Getenv("HIOPS_TEST_INTERRUPTED_TRANSFER"); server != "" {
		t.Fatalf("first process should be stopped mid-transfer: %v", run(os.Getenv("HIOPS_TEST_TRANSFER_DIR"), server, "prior", os.Getenv("HIOPS_TEST_ARCHIVE") == "true"))
	}
	for _, archive := range []bool{false, true} {
		t.Run(fmt.Sprintf("archive=%t", archive), func(t *testing.T) {
			dir := t.TempDir()
			existing := filepath.Join(dir, "existing")
			if err := os.WriteFile(existing, []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch calls.Add(1) {
				case 1:
					if r.Header.Get("X-Lease-Token") != "prior" || r.Header.Get("Range") != "" {
						t.Error("invalid initial request")
					}
					w.Header().Set("Content-Length", strconv.Itoa(len(data)))
					w.Write(data[:first])
					w.(http.Flusher).Flush()
					<-r.Context().Done()
				case 2:
					n := first
					if archive {
						n--
					}
					if r.Header.Get("X-Lease-Token") != "new" || r.Header.Get("Range") != fmt.Sprintf("bytes=%d-", n) {
						t.Error("wrong lease or offset", r.Header.Get("Range"))
					}
					http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
				default:
					t.Error("unexpected request")
					w.WriteHeader(409)
				}
			}))
			defer server.Close()
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestReceiveAfterProcessExit$")
			cmd.Env = append(os.Environ(), "HIOPS_TEST_INTERRUPTED_TRANSFER="+server.URL, "HIOPS_TEST_TRANSFER_DIR="+dir, fmt.Sprintf("HIOPS_TEST_ARCHIVE=%t", archive))
			var output bytes.Buffer
			cmd.Stdout = &output
			cmd.Stderr = &output
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if cmd.ProcessState == nil {
					cmd.Process.Kill()
					cmd.Wait()
				}
			}()
			deadline := time.Now().Add(25 * time.Second)
			for {
				matches, _ := filepath.Glob(filepath.Join(dir, ".hiops-incoming", "*"))
				if len(matches) == 1 {
					if stat, err := os.Stat(matches[0]); err == nil && stat.Size() == first && stat.Mode().Perm() == 0600 {
						break
					}
				}
				if time.Now().After(deadline) {
					cmd.Process.Kill()
					cmd.Wait()
					t.Fatal("missing checkpoint", output.String())
				}
				time.Sleep(10 * time.Millisecond)
			}
			if err := cmd.Process.Kill(); err != nil || cmd.Wait() == nil {
				t.Fatal("no child interruption", err)
			}
			if old, err := os.ReadFile(existing); err != nil || string(old) != "keep" {
				t.Fatal("partial file became visible", err)
			}
			if err := run(dir, server.URL, "new", archive); err != nil {
				t.Fatal(err)
			}
			if full, err := os.ReadFile(existing); err != nil || !bytes.Equal(full, data) || calls.Load() != 2 {
				t.Fatal("resume failed", err, len(full), calls.Load())
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
				t.Fatal("checkpoint left over", err, entries)
			}
			t.Logf("recovered after %d bytes, size=%d", first, len(data))
		})
	}
}

func TestReceiveExclusiveAndCorrupt(t *testing.T) {
	data := []byte("123456789")
	var interrupted atomic.Bool
	interrupted.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if interrupted.Load() {
			if r.Header.Get("Range") != "" {
				w.WriteHeader(503)
				return
			}
			w.Header().Set("Content-Length", "9")
			w.Write(data[:4])
			return
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
	}))
	defer server.Close()
	client := transport.Client{Base: server.URL, HTTP: server.Client()}
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	fetch := func() (*transport.Receipt, error) {
		return client.Receive(t.Context(), root, "/immutable", "lease", 9, fmt.Sprintf("%x", sha256.Sum256(data)))
	}
	if _, err := fetch(); !transport.RetryableTransfer(err) {
		t.Fatal(err)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, ".hiops-incoming", "*"))
	if len(matches) != 1 {
		t.Fatal(matches)
	}
	if err := os.WriteFile(matches[0], []byte("oops"), 0600); err != nil {
		t.Fatal(err)
	}
	interrupted.Store(false)
	if _, err := fetch(); !errors.Is(err, transport.ErrDownloadDigest) {
		t.Fatal("bad prefix accepted", err)
	}
	got, err := fetch()
	if err != nil {
		t.Fatal(err)
	}
	defer got.Close()
	if _, err := fetch(); err == nil {
		t.Fatal("two concurrent writers")
	}
	if err := got.Publish(t.Context(), "target", false); err != nil {
		t.Fatal(err)
	}
	if full, err := os.ReadFile(filepath.Join(dir, "target")); err != nil || !bytes.Equal(full, data) {
		t.Fatal("replacement failed", err)
	}
}

// Only old, unlocked agent files may be pruned. User files, other active
// downloads and symlinks must be left alone.
func TestReceivePrune(t *testing.T) {
	dir := t.TempDir()
	incoming := filepath.Join(dir, ".hiops-incoming")
	if err := os.Mkdir(incoming, 0700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(incoming, fmt.Sprintf("%064x", 1))
	other := filepath.Join(incoming, "external")
	link := filepath.Join(incoming, fmt.Sprintf("%064x", 2))
	early := time.Now().Add(-8 * 24 * time.Hour)
	for _, p := range []string{stale, other} {
		if err := os.WriteFile(p, []byte("keep"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, early, early); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(other, link); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ready")) }))
	defer server.Close()
	client := transport.Client{Base: server.URL, HTTP: server.Client()}
	if err := client.DownloadTo(t.Context(), dir, "file", "/file", "lease", 5, fmt.Sprintf("%x", sha256.Sum256([]byte("ready"))), true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	for _, path := range []string{other, link} {
		if b, err := os.ReadFile(path); err != nil || string(b) != "keep" {
			t.Fatal(path, err)
		}
	}
}
