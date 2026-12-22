package salt_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/node/salt"
)

const relocateLegacyRoot = "/srv/previous-files"

type fakeMinionEntry struct {
	kind     string // "dir" | "file" | "link"
	mode     string
	user     string
	group    string
	content  []byte
	hardlink bool
}

type relocateFixture struct {
	mu           sync.Mutex
	entries      map[string]*fakeMinionEntry
	calls        []string
	failRemove   bool
	failCopy     bool
	copySetsMode string
	copySetsUser string
}

func newRelocateFixture() *relocateFixture {
	return &relocateFixture{
		entries: map[string]*fakeMinionEntry{
			managedRoot:        {kind: "dir", mode: "0755", user: "root", group: "root"},
			relocateLegacyRoot: {kind: "dir", mode: "0755", user: "root", group: "root"},
		},
		copySetsMode: "0600",
		copySetsUser: "root",
	}
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func (f *relocateFixture) listDir(dir string) []string {
	out := []string{".", ".."}
	prefix := dir + "/"
	names := []string{}
	for k := range f.entries {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		rest := strings.TrimPrefix(k, prefix)
		if !strings.Contains(rest, "/") && rest != "" {
			names = append(names, rest)
		}
	}
	sort.Strings(names)
	return append(out, names...)
}

func (f *relocateFixture) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/login" {
		_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{map[string]any{
			"token": "relocate-fixture-token", "expire": time.Now().Add(time.Minute).Unix(),
		}}})
		return
	}
	var calls []lowstate
	if r.URL.Path != "/" || r.Header.Get("X-Auth-Token") != "relocate-fixture-token" ||
		json.NewDecoder(r.Body).Decode(&calls) != nil || len(calls) != 1 {
		w.WriteHeader(http.StatusUnprocessableEntity)
		return
	}
	call := calls[0]
	if call.Client != "local" || call.TargetType != "list" || !slices.Equal(call.Target, []string{fileTestMinion}) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		return
	}
	f.calls = append(f.calls, call.Function+":"+strings.Join(call.Args, ","))
	var answer any
	switch call.Function {
	case "file.stats":
		p := call.Args[0]
		e, ok := f.entries[p]
		if !ok {
			answer = "ERROR: Path not found: " + p
		} else {
			st := map[string]any{
				"type":   e.kind,
				"target": p,
				"mode":   e.mode,
				"user":   e.user,
				"group":  e.group,
				"size":   len(e.content),
			}
			if call.Kwargs["hash_type"] == "sha256" && e.kind == "file" {
				st["sum"] = sha256Hex(e.content)
			}
			answer = st
		}
	case "file.readdir":
		p := call.Args[0]
		e, ok := f.entries[p]
		if !ok || e.kind != "dir" {
			answer = "ERROR: not a directory"
		} else {
			answer = f.listDir(p)
		}
	case "file.is_hardlink":
		p := call.Args[0]
		e, ok := f.entries[p]
		answer = ok && e.hardlink
	case "file.mkdir":
		p := call.Args[0]
		mode := "0755"
		if m, ok := call.Kwargs["mode"].(string); ok && m != "" {
			mode = m
		}
		f.entries[p] = &fakeMinionEntry{kind: "dir", mode: mode, user: "root", group: "root"}
		answer = nil
	case "file.copy":
		if f.failCopy {
			answer = false
		} else {
			src, dst := call.Args[0], call.Args[1]
			se, ok := f.entries[src]
			if !ok || se.kind != "file" {
				answer = false
			} else {
				cp := append([]byte(nil), se.content...)
				mode := se.mode
				if f.copySetsMode != "" {
					mode = f.copySetsMode
				}
				user := se.user
				if f.copySetsUser != "" {
					user = f.copySetsUser
				}
				f.entries[dst] = &fakeMinionEntry{
					kind:    "file",
					mode:    mode,
					user:    user,
					group:   se.group,
					content: cp,
				}
				answer = true
			}
		}
	case "file.chown":
		p, user, group := call.Args[0], call.Args[1], call.Args[2]
		if e, ok := f.entries[p]; ok {
			e.user, e.group = user, group
		}
		answer = nil
	case "file.set_mode":
		p, mode := call.Args[0], call.Args[1]
		if e, ok := f.entries[p]; ok {
			e.mode = mode
		}
		answer = mode
	case "file.remove":
		p := call.Args[0]
		if f.failRemove {
			answer = false
		} else {
			delete(f.entries, p)
			answer = true
		}
	default:
		t.Errorf("unexpected Salt call %s", call.Function)
		w.WriteHeader(http.StatusUnprocessableEntity)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{map[string]any{fileTestMinion: answer}}})
}

func newRelocateBackend(t *testing.T, f *relocateFixture) (*salt.SaltBackend, salt.SaltTarget) {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.serve(t, w, r)
	}))
	t.Cleanup(srv.Close)
	return fileTestTarget(t, srv.URL, "saltproof", "secret-pass", salt.WithHTTPClient(srv.Client()))
}

func TestRelocateManagedFileSuccessPreservesModeOwnerAndSHA256(t *testing.T) {
	f := newRelocateFixture()
	body := []byte("port=18443\nmode=production\n")
	wantDigest := sha256Hex(body)
	oldPath := relocateLegacyRoot + "/svc/app.conf"
	newPath := managedRoot + "/svc/app.conf"
	f.entries[path.Dir(oldPath)] = &fakeMinionEntry{kind: "dir", mode: "0755", user: "root", group: "root"}
	f.entries[oldPath] = &fakeMinionEntry{kind: "file", mode: "0640", user: "svcuser", group: "svcgroup", content: body}

	backend, target := newRelocateBackend(t, f)
	proof, err := backend.RelocateManagedFile(context.Background(), target, relocateLegacyRoot, oldPath, newPath, wantDigest)
	if err != nil {
		t.Fatalf("RelocateManagedFile failed: %v", err)
	}
	if proof.SourcePath != oldPath || proof.DestinationPath != newPath || proof.SHA256 != wantDigest ||
		proof.Mode != "0640" || proof.Owner != "svcuser" || proof.Group != "svcgroup" ||
		proof.AlreadyMigrated || !proof.RemovedLegacyCopy {
		t.Fatalf("unexpected migration proof: %+v", proof)
	}
	if _, stillOld := f.entries[oldPath]; stillOld {
		t.Fatalf("expected legacy path %s removed after verified move", oldPath)
	}
	moved, ok := f.entries[newPath]
	if !ok || moved.mode != "0640" || moved.user != "svcuser" || moved.group != "svcgroup" || sha256Hex(moved.content) != wantDigest {
		t.Fatalf("unexpected destination entry: %+v", moved)
	}

	// Re-running after completion must be idempotent and report AlreadyMigrated.
	proof2, err := backend.RelocateManagedFile(context.Background(), target, relocateLegacyRoot, oldPath, newPath, wantDigest)
	if err != nil {
		t.Fatalf("idempotent RelocateManagedFile failed: %v", err)
	}
	if !proof2.AlreadyMigrated || !proof2.RemovedLegacyCopy || proof2.SHA256 != wantDigest {
		t.Fatalf("unexpected idempotent proof: %+v", proof2)
	}
}

func TestRelocateManagedFileRejectsConflictHardlinkAndReportsCleanupFailure(t *testing.T) {
	bodyOld := []byte("old-bytes\n")
	bodyNew := []byte("different-new-bytes\n")
	oldPath := relocateLegacyRoot + "/svc/conflict.conf"
	newPath := managedRoot + "/svc/conflict.conf"

	t.Run("ConflictDoesNotOverwrite", func(t *testing.T) {
		f := newRelocateFixture()
		f.entries[path.Dir(oldPath)] = &fakeMinionEntry{kind: "dir", mode: "0755", user: "root", group: "root"}
		f.entries[path.Dir(newPath)] = &fakeMinionEntry{kind: "dir", mode: "0755", user: "root", group: "root"}
		f.entries[oldPath] = &fakeMinionEntry{kind: "file", mode: "0640", user: "root", group: "root", content: bodyOld}
		f.entries[newPath] = &fakeMinionEntry{kind: "file", mode: "0640", user: "root", group: "root", content: bodyNew}
		backend, target := newRelocateBackend(t, f)
		_, err := backend.RelocateManagedFile(context.Background(), target, relocateLegacyRoot, oldPath, newPath, sha256Hex(bodyOld))
		if !errors.Is(err, salt.ErrSaltFileConflict) {
			t.Fatalf("expected ErrSaltFileConflict, got %v", err)
		}
		if string(f.entries[newPath].content) != string(bodyNew) || f.entries[oldPath] == nil {
			t.Fatal("conflict case mutated existing files")
		}
	})

	t.Run("HardlinkRejected", func(t *testing.T) {
		f := newRelocateFixture()
		f.entries[path.Dir(oldPath)] = &fakeMinionEntry{kind: "dir", mode: "0755", user: "root", group: "root"}
		f.entries[oldPath] = &fakeMinionEntry{kind: "file", mode: "0640", user: "root", group: "root", content: bodyOld, hardlink: true}
		backend, target := newRelocateBackend(t, f)
		if _, err := backend.RelocateManagedFile(context.Background(), target, relocateLegacyRoot, oldPath, newPath, sha256Hex(bodyOld)); !errors.Is(err, salt.ErrSaltFileInvalid) {
			t.Fatalf("expected ErrSaltFileInvalid for hardlink, got %v", err)
		}
	})

	t.Run("CleanupFailureReturnsVerifiedProof", func(t *testing.T) {
		f := newRelocateFixture()
		f.failRemove = true
		f.entries[path.Dir(oldPath)] = &fakeMinionEntry{kind: "dir", mode: "0755", user: "root", group: "root"}
		f.entries[oldPath] = &fakeMinionEntry{kind: "file", mode: "0640", user: "root", group: "root", content: bodyOld}
		backend, target := newRelocateBackend(t, f)
		proof, err := backend.RelocateManagedFile(context.Background(), target, relocateLegacyRoot, oldPath, newPath, sha256Hex(bodyOld))
		if !errors.Is(err, salt.ErrSaltFileLegacyCleanup) {
			t.Fatalf("expected ErrSaltFileLegacyCleanup, got %v", err)
		}
		if proof.SHA256 != sha256Hex(bodyOld) || proof.RemovedLegacyCopy {
			t.Fatalf("unexpected partial cleanup proof: %+v", proof)
		}
	})

	t.Run("InvalidPathsAndLegacyMissing", func(t *testing.T) {
		f := newRelocateFixture()
		backend, target := newRelocateBackend(t, f)
		if _, err := backend.RelocateManagedFile(context.Background(), target, "/", "/etc/passwd", newPath, ""); !errors.Is(err, salt.ErrSaltFileInvalid) {
			t.Fatalf("expected ErrSaltFileInvalid for root /, got %v", err)
		}
		if _, err := backend.RelocateManagedFile(context.Background(), target, relocateLegacyRoot, oldPath, newPath, ""); !errors.Is(err, salt.ErrSaltFileLegacyMissing) {
			t.Fatalf("expected ErrSaltFileLegacyMissing, got %v", err)
		}
	})

	t.Run("SourceDigestMismatchPreservesOriginal", func(t *testing.T) {
		f := newRelocateFixture()
		f.entries[path.Dir(oldPath)] = &fakeMinionEntry{kind: "dir", mode: "0755", user: "root", group: "root"}
		f.entries[oldPath] = &fakeMinionEntry{kind: "file", mode: "0640", user: "svcuser", group: "svcgroup", content: bodyOld}
		backend, target := newRelocateBackend(t, f)
		_, err := backend.RelocateManagedFile(context.Background(), target, relocateLegacyRoot, oldPath, newPath, sha256Hex(bodyNew))
		if !errors.Is(err, salt.ErrSaltFileSourceMismatch) {
			t.Fatalf("expected ErrSaltFileSourceMismatch, got %v", err)
		}
		if f.entries[oldPath] == nil || f.entries[newPath] != nil {
			t.Fatal("digest mismatch must leave legacy file untouched and not create destination")
		}
		for _, c := range f.calls {
			if strings.HasPrefix(c, "file.copy:") || strings.HasPrefix(c, "file.remove:") {
				t.Fatalf("must not copy or remove on digest mismatch, saw %s", c)
			}
		}
	})

	t.Run("AlreadyMigratedDigestMismatchRejected", func(t *testing.T) {
		f := newRelocateFixture()
		f.entries[path.Dir(newPath)] = &fakeMinionEntry{kind: "dir", mode: "0755", user: "root", group: "root"}
		f.entries[newPath] = &fakeMinionEntry{kind: "file", mode: "0640", user: "svcuser", group: "svcgroup", content: bodyNew}
		backend, target := newRelocateBackend(t, f)
		if _, err := backend.RelocateManagedFile(context.Background(), target, relocateLegacyRoot, oldPath, newPath, sha256Hex(bodyOld)); !errors.Is(err, salt.ErrSaltFileSourceMismatch) {
			t.Fatalf("expected ErrSaltFileSourceMismatch for drifted destination, got %v", err)
		}
	})

	t.Run("ResumeAfterPartialCopyCompletesCleanup", func(t *testing.T) {
		f := newRelocateFixture()
		f.entries[path.Dir(oldPath)] = &fakeMinionEntry{kind: "dir", mode: "0755", user: "root", group: "root"}
		f.entries[path.Dir(newPath)] = &fakeMinionEntry{kind: "dir", mode: "0755", user: "root", group: "root"}
		f.entries[oldPath] = &fakeMinionEntry{kind: "file", mode: "0640", user: "svcuser", group: "svcgroup", content: bodyOld}
		f.entries[newPath] = &fakeMinionEntry{kind: "file", mode: "0600", user: "root", group: "root", content: bodyOld}
		backend, target := newRelocateBackend(t, f)
		proof, err := backend.RelocateManagedFile(context.Background(), target, relocateLegacyRoot, oldPath, newPath, sha256Hex(bodyOld))
		if err != nil {
			t.Fatalf("expected partial-copy resume to complete cleanly, got %v", err)
		}
		if !proof.RemovedLegacyCopy || proof.Mode != "0640" || proof.Owner != "svcuser" || proof.Group != "svcgroup" {
			t.Fatalf("unexpected resumed proof: %+v", proof)
		}
		if f.entries[oldPath] != nil {
			t.Fatal("expected oldPath removed after partial-copy resume")
		}
	})
}
