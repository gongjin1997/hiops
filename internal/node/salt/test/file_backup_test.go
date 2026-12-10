package salt_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/node/salt"
)

const backupSource = "/opt/hiops/files/salt-jid/fixture.conf"
const backupVersion = backupSource + ".20261205132030"

func TestValidSaltFileBackup(t *testing.T) {
	for _, row := range []struct {
		source, version string
		want            bool
	}{
		{backupSource, backupVersion, true},
		{backupSource, backupSource + ".20240229010203", true},
		{backupSource, backupSource + ".20260229010203", false},
		{backupSource, backupSource + ".20261205244000", false},
		{backupSource, backupSource + ".00000101000000", false},
		{backupSource, backupSource + ".2026120513203", false},
		{backupSource, "/opt/hiops/files/other.conf.20261205132030", false},
		{"/tmp/fixture", "/tmp/fixture.20261205132030", false},
		{"/opt/hiops/files/../fixture", "/opt/hiops/files/../fixture.20261205132030", false},
	} {
		if got := salt.ValidSaltFileBackup(row.source, row.version); got != row.want {
			t.Errorf("ValidSaltFileBackup(%q, %q) = %t, want %t", row.source, row.version, got, row.want)
		}
	}
}

type saltBackupFixture struct {
	source, versionPath                                 string
	mu                                                  sync.Mutex
	current, version, link                              string
	reply                                               any
	http, copies                                        int
	changedAfter, missingReadback, unconfirmedDirectory bool
	copiedDigest                                        string
}

func (f *saltBackupFixture) handler(t *testing.T, w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodPost {
		t.Error("unexpected method")
		w.WriteHeader(422)
		return
	}
	if r.URL.Path == "/login" {
		_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{map[string]any{"token": "backup-test-token", "expire": time.Now().Add(time.Minute).Unix()}}})
		return
	}
	var calls []lowstate
	if r.URL.Path != "/" || r.Header.Get("X-Auth-Token") != "backup-test-token" ||
		json.NewDecoder(r.Body).Decode(&calls) != nil || len(calls) != 1 {
		t.Error("unexpected request envelope")
		w.WriteHeader(422)
		return
	}
	call := calls[0]
	if call.Client != "local" || call.TargetType != "list" || !slices.Equal(call.Target, []string{fileTestMinion}) {
		t.Errorf("unexpected Minion or client: %+v", call)
		w.WriteHeader(422)
		return
	}
	var result any
	switch call.Function {
	case "file.stats":
		if len(call.Args) != 1 {
			t.Error("unexpected stats arguments")
			w.WriteHeader(422)
			return
		}
		name := call.Args[0]
		follow, ok := call.Kwargs["follow_symlinks"].(bool)
		if !ok || follow != (name == managedRoot) || len(call.Kwargs) > 2 ||
			(len(call.Kwargs) == 2 && (call.Kwargs["hash_type"] != "sha256" || name == managedRoot || name == path.Dir(f.source))) {
			t.Errorf("wrong stat options: %+v", call)
			w.WriteHeader(422)
			return
		}
		switch {
		case name == f.link:
			result = map[string]any{"type": "link", "target": name, "mode": "0777"}
		case name == managedRoot || strings.HasPrefix(path.Dir(f.source)+"/", name+"/"):
			result = map[string]any{"type": "dir", "target": name, "mode": "0755"}
		case name == f.source && f.current != "":
			result = map[string]any{"type": "file", "target": name, "mode": "0644", "sum": f.current}
		case name == f.versionPath && f.version != "":
			result = map[string]any{"type": "file", "target": name, "mode": "0644", "sum": f.version}
		case name == f.source || name == f.versionPath:
			result = "ERROR: Path not found: " + name
		default:
			t.Errorf("unexpected file location %q", name)
			w.WriteHeader(422)
			return
		}
	case "file.readdir":
		if !slices.Equal(call.Args, []string{path.Dir(f.source)}) || len(call.Kwargs) != 0 {
			t.Error("unexpected directory arguments")
			w.WriteHeader(422)
			return
		}
		if f.unconfirmedDirectory {
			result = map[string]any{"unconfirmed": true}
		} else {
			entries := []string{".", ".."}
			if f.current != "" {
				entries = append(entries, path.Base(f.source))
			}
			if f.version != "" {
				entries = append(entries, path.Base(f.versionPath))
			}
			result = entries
		}
	case "file.copy":
		f.copies++
		if !slices.Equal(call.Args, []string{f.source, f.versionPath}) || len(call.Kwargs) != 0 {
			t.Errorf("copy accepted extra arguments: %+v", call)
			w.WriteHeader(422)
			return
		}
		if f.http != 0 {
			w.WriteHeader(f.http)
			return
		}
		if f.reply == true && !f.missingReadback {
			f.version = f.current
			if f.copiedDigest != "" {
				f.version = f.copiedDigest
			}
		}
		if f.changedAfter {
			f.current = strings.Repeat("c", 64)
		}
		result = f.reply
	default:
		t.Errorf("unexpected method %q", call.Function)
		w.WriteHeader(422)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{map[string]any{fileTestMinion: result}}})
}

func TestRegisteredFileBackup(t *testing.T) {
	good, other := strings.Repeat("a", 64), strings.Repeat("b", 64)
	denied := errors.New("fixture authorization revoked")
	for _, row := range []struct {
		name                                  string
		current, version, link                string
		reply                                 any
		http                                  int
		revoke, changedAfter, missing, opaque bool
		copiedDigest                          string
		want                                  salt.SaltFileResult
		err                                   error
		copies                                int
	}{
		{name: "copy-and-verify", current: good, reply: true, want: salt.SaltFileSucceeded, copies: 1},
		{name: "existing-identical-only-read", current: other, version: good, want: salt.SaltFileSucceeded},
		{name: "existing-different-no-overwrite", current: good, version: other, want: salt.SaltFileDigestMismatch, err: salt.ErrSaltFileNotSent},
		{name: "changed-source", current: other, want: salt.SaltFileDigestMismatch, err: salt.ErrSaltFileSourceMismatch},
		{name: "linked-source", current: good, link: backupSource, want: salt.SaltFileFailed, err: salt.ErrSaltFileNotSent},
		{name: "linked-version", current: good, link: backupVersion, want: salt.SaltFileFailed, err: salt.ErrSaltFileNotSent},
		{name: "linked-parent", current: good, link: path.Dir(backupSource), want: salt.SaltFileFailed, err: salt.ErrSaltFileNotSent},
		{name: "unconfirmed-directory", current: good, opaque: true, want: salt.SaltFileFailed, err: salt.ErrSaltFileNotSent},
		{name: "authorization-revoked-before-send", current: good, revoke: true, want: salt.SaltFileFailed, err: salt.ErrSaltFileNotSent},
		{name: "authorization-revoked-existing-version", current: good, version: good, revoke: true, want: salt.SaltFileFailed, err: salt.ErrSaltFileNotSent},
		{name: "native-false", current: good, reply: false, want: salt.SaltFileFailed, copies: 1},
		{name: "string-true", current: good, reply: "true", want: salt.SaltFilePending, err: salt.ErrSaltFileUnconfirmed, copies: 1},
		{name: "empty-return", current: good, want: salt.SaltFilePending, err: salt.ErrSaltFileUnconfirmed, copies: 1},
		{name: "unconfirmed-http-502", current: good, http: 502, want: salt.SaltFilePending, err: salt.ErrSaltFileUnconfirmed, copies: 1},
		{name: "explicit-rejection", current: good, http: 403, want: salt.SaltFileFailed, err: salt.ErrSaltFileRejected, copies: 1},
		{name: "missing-post-copy", current: good, reply: true, missing: true, want: salt.SaltFilePending, err: salt.ErrSaltFileUnconfirmed, copies: 1},
		{name: "changed-during-copy", current: good, reply: true, changedAfter: true, want: salt.SaltFilePending, err: salt.ErrSaltFileUnconfirmed, copies: 1},
		{name: "wrong-version-after-copy", current: good, reply: true, copiedDigest: other, changedAfter: true, want: salt.SaltFileDigestMismatch, copies: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			fixture := &saltBackupFixture{source: backupSource, versionPath: backupVersion, current: row.current, version: row.version, link: row.link, reply: row.reply, http: row.http,
				changedAfter: row.changedAfter, missingReadback: row.missing, unconfirmedDirectory: row.opaque, copiedDigest: row.copiedDigest}
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fixture.handler(t, w, r) }))
			defer server.Close()
			backend, target := fileTestTarget(t, server.URL, "backup-proof", "fixed-fixture-password", salt.WithHTTPClient(server.Client()))
			checks := 0
			before := func(context.Context) error {
				checks++
				if row.revoke && checks == 1 {
					return denied
				}
				return nil
			}
			if row.name == "copy-and-verify" {
				digest, err := backend.RegisteredFileBackupDigest(t.Context(), target, backupSource)
				if digest != good || err != nil {
					t.Fatalf("current digest = %s, %v", digest, err)
				}
			}
			got, err := backend.BackupRegisteredFile(t.Context(), target, backupSource, backupVersion, good, before)
			if got != row.want || !errors.Is(err, row.err) || row.revoke && !errors.Is(err, denied) {
				t.Fatalf("backup = %s, %v, want %s, %v", got, err, row.want, row.err)
			}
			switch row.name {
			case "copy-and-verify", "existing-identical-only-read", "authorization-revoked-before-send", "authorization-revoked-existing-version":
				if checks != 1 {
					t.Fatalf("authorization checks = %d, want 1", checks)
				}
			}
			switch row.name {
			case "copy-and-verify", "existing-identical-only-read", "changed-during-copy", "wrong-version-after-copy":
				want := salt.SaltFileSucceeded
				if row.name == "wrong-version-after-copy" {
					want = salt.SaltFileDigestMismatch
				}
				verified, err := backend.VerifyRegisteredFileBackup(t.Context(), target, backupSource, backupVersion, good)
				if verified != want || err != nil {
					t.Fatalf("read-only takeover = %s, %v, want %s", verified, err, want)
				}
			}
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			if fixture.copies != row.copies {
				t.Fatalf("copies = %d, want %d", fixture.copies, row.copies)
			}
			if row.name == "existing-different-no-overwrite" && fixture.version != other {
				t.Fatal("version was overwritten")
			}
		})
	}
}

func TestRegisteredFileBackupPathLimits(t *testing.T) {
	const stamp = ".20261205132030"
	base := managedRoot + "/"
	maxLeaf := base + strings.Repeat("f", 128)
	fullPrefix := base + strings.Repeat("a", 128) + "/" + strings.Repeat("b", 128) + "/" +
		strings.Repeat("c", 128) + "/"
	maxPath := fullPrefix + strings.Repeat("d", 512-len(fullPrefix))

	for _, tc := range []struct {
		name, source string
		leaf, length int
	}{
		{name: "128-byte-filename", source: maxLeaf, leaf: 128, length: len(base) + 128},
		{name: "512-byte-path", source: maxPath, leaf: 512 - len(fullPrefix), length: 512},
	} {
		t.Run(tc.name, func(t *testing.T) {
			version := tc.source + stamp
			if len(tc.source) != tc.length || len(path.Base(tc.source)) != tc.leaf {
				t.Fatal("fixture did not exercise the intended path length")
			}
			if !salt.ValidSaltFileBackup(tc.source, version) {
				t.Fatal("valid derived backup path was rejected")
			}
			tooLongSource := tc.source + "x"
			if salt.ValidSaltFileBackup(tooLongSource, tooLongSource+stamp) || salt.ValidSaltFileBackup(tc.source, version+"/extra") {
				t.Fatal("invalid source or derived path was accepted")
			}
			if salt.ValidSaltFileRule("salt://file/fixed.conf", version, strings.Repeat("a", 64)) {
				t.Fatal("ordinary path validation accepted a version beyond the registration limits")
			}

			localSource := filepath.Join(t.TempDir(), strings.TrimPrefix(tc.source, base))
			localVersion := localSource + stamp
			if err := os.MkdirAll(filepath.Dir(localSource), 0755); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{localSource, localVersion} {
				if err := os.WriteFile(name, []byte("fixed backup file\n"), 0600); err != nil {
					t.Fatalf("local filesystem rejected the fixture path: %v", err)
				}
			}
			digest := strings.Repeat("a", 64)
			fixture := &saltBackupFixture{source: tc.source, versionPath: version, current: digest, reply: true}
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fixture.handler(t, w, r)
			}))
			defer server.Close()
			backend, target := fileTestTarget(t, server.URL, "backup-proof", "fixed-fixture-password", salt.WithHTTPClient(server.Client()))
			if result, err := backend.BackupRegisteredFile(t.Context(), target, tc.source, version, digest, nil); result != salt.SaltFileSucceeded || err != nil {
				t.Fatalf("backup = %s, %v", result, err)
			}
			if result, err := backend.VerifyRegisteredFileBackup(t.Context(), target, tc.source, version, digest); result != salt.SaltFileSucceeded || err != nil {
				t.Fatalf("read-only verification = %s, %v", result, err)
			}
			if err := backend.CheckRegisteredFileDeliveryTarget(t.Context(), target, version); !errors.Is(err, salt.ErrSaltFileInvalid) {
				t.Fatalf("ordinary location validation = %v, want ErrSaltFileInvalid", err)
			}
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			if fixture.copies != 1 || fixture.version != digest {
				t.Fatal("derived version was not copied exactly once and verified")
			}
		})
	}
}
