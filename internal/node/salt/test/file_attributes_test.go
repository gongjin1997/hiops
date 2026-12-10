package salt_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/node/salt"
)

const attributesFixturePath = "/opt/hiops/files/attributes-proof/worker.conf"

func TestValidSaltFileAttributes(t *testing.T) {
	for _, item := range []struct {
		value salt.SaltFileAttributes
		want  bool
	}{
		{salt.SaltFileAttributes{}, true},
		{salt.SaltFileAttributes{Owner: "_fixture-user", Group: "Team.config", Mode: "0640"}, true},
		{salt.SaltFileAttributes{Mode: "0444"}, true},
		{salt.SaltFileAttributes{Owner: "-root"}, false},
		{salt.SaltFileAttributes{Owner: "42"}, false},
		{salt.SaltFileAttributes{Group: "root:root"}, false},
		{salt.SaltFileAttributes{Group: "root\n"}, false},
		{salt.SaltFileAttributes{Mode: "640"}, false},
		{salt.SaltFileAttributes{Mode: "4755"}, false},
		{salt.SaltFileAttributes{Mode: "2640"}, false},
		{salt.SaltFileAttributes{Mode: "1640"}, false},
		{salt.SaltFileAttributes{Mode: "0755"}, false},
		{salt.SaltFileAttributes{Mode: "0660"}, false},
		{salt.SaltFileAttributes{Mode: "0000"}, false},
	} {
		if got := salt.ValidSaltFileAttributes(item.value); got != item.want {
			t.Errorf("ValidSaltFileAttributes(%+v) = %t, want %t", item.value, got, item.want)
		}
	}
}

type attributesFixture struct {
	mu                     sync.Mutex
	actual                 salt.SaltFileAttributes
	digest, leaf, ancestor string
	changedContent         bool
	hardLink               any
	chown, chmod           string
	expectedChown          []string
	writes                 []string
	hashReads              int
	before                 int
}

func (f *attributesFixture) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodPost {
		t.Errorf("unexpected method %s", r.Method)
		w.WriteHeader(422)
		return
	}
	if r.URL.Path == "/login" {
		_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{map[string]any{
			"token": "attributes-fixture-session", "expire": time.Now().Add(time.Minute).Unix(),
		}}})
		return
	}
	var calls []lowstate
	if r.URL.Path != "/" || r.Header.Get("X-Auth-Token") != "attributes-fixture-session" ||
		json.NewDecoder(r.Body).Decode(&calls) != nil || len(calls) != 1 {
		t.Error("unexpected sealed request")
		w.WriteHeader(422)
		return
	}
	call := calls[0]
	if call.Client != "local" || call.TargetType != "list" || !slices.Equal(call.Target, []string{fileTestMinion}) {
		t.Errorf("unexpected Minion selection: %+v", call)
		w.WriteHeader(422)
		return
	}
	var answer any
	switch call.Function {
	case "file.stats":
		if len(call.Args) != 1 {
			t.Errorf("unexpected stat arguments: %+v", call)
			w.WriteHeader(422)
			return
		}
		target := call.Args[0]
		mode, kind := "0755", "dir"
		if target == attributesFixturePath {
			kind, mode = f.leaf, f.actual.Mode
		} else if target == path.Dir(attributesFixturePath) && f.ancestor != "" {
			kind = f.ancestor
		} else if target != managedRoot && target != path.Dir(attributesFixturePath) {
			t.Errorf("path escaped fixed fixture: %s", target)
			w.WriteHeader(422)
			return
		}
		if call.Kwargs["follow_symlinks"] != (target == managedRoot) {
			t.Errorf("unexpected symbolic-link policy: %+v", call)
		}
		stats := map[string]any{"type": kind, "target": target, "mode": mode}
		if call.Kwargs["hash_type"] == "sha256" {
			if target != attributesFixturePath || len(call.Kwargs) != 2 {
				t.Errorf("hash escaped exact leaf: %+v", call)
			}
			f.hashReads++
			stats["sum"], stats["user"], stats["group"] = f.digest, f.actual.Owner, f.actual.Group
		}
		answer = stats
	case "file.is_hardlink":
		if !slices.Equal(call.Args, []string{attributesFixturePath}) || len(call.Kwargs) != 0 {
			t.Errorf("unapproved link check: %+v", call)
			w.WriteHeader(422)
			return
		}
		answer = f.hardLink
		if answer == nil {
			answer = false
		}
	case "file.chown", "file.set_mode":
		expected, behavior := []string{attributesFixturePath, "0640"}, f.chmod
		if call.Function == "file.chown" {
			expected, behavior = f.expectedChown, f.chown
		}
		if !slices.Equal(call.Args, expected) || len(call.Kwargs) != 0 || f.before <= len(f.writes) {
			t.Errorf("unapproved metadata mutation: %+v", call)
			w.WriteHeader(422)
			return
		}
		f.writes = append(f.writes, call.Function)
		switch reply, verbatim := strings.CutPrefix(behavior, "reply:"); {
		case verbatim:
			answer = reply
		case behavior == "false":
			answer = false
		case behavior == "stringFalse":
			answer = "false"
		case behavior == "markedError":
			answer = "error: refused by fixture"
		case behavior == "unappliedTrue":
			answer = true
		case behavior == "lostWithoutChange":
			w.WriteHeader(http.StatusBadGateway)
			return
		case behavior == "empty":
			_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{map[string]any{}}})
			return
		default:
			if call.Function == "file.chown" {
				f.actual.Owner, f.actual.Group = call.Args[1], call.Args[2]
			} else {
				f.actual.Mode = call.Args[1]
			}
			if f.changedContent {
				f.digest = strings.Repeat("c", 64)
			}
			if behavior == "lostAfterChange" {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			// Native Salt chown may use a null result and set_mode returns a
			// mode string. Only the actual readback establishes success.
			if call.Function == "file.set_mode" {
				answer = call.Args[1]
			}
		}
	default:
		t.Errorf("unexpected method %q", call.Function)
		w.WriteHeader(422)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{map[string]any{fileTestMinion: answer}}})
}

func TestRegisteredFileAttributes(t *testing.T) {
	fixed := salt.SaltFileAttributes{Owner: "fixture-owner", Group: "fixture-group", Mode: "0640"}
	current := salt.SaltFileAttributes{Owner: "old-owner", Group: "old-group", Mode: "0644"}
	digest := strings.Repeat("a", 64)
	revoked := errors.New("fixture claim was revoked")
	for _, row := range []struct {
		name, leaf, ancestor, digest, chown, chmod string
		request, initial                           salt.SaltFileAttributes
		want                                       salt.SaltFileResult
		err                                        error
		writes                                     []string
		expectedChown                              []string
		deny                                       int
		changedContent, noAuthority, outOfScope    bool
		hardLink                                   any
	}{
		{name: "owner-then-mode", request: fixed, want: salt.SaltFileSucceeded, writes: []string{"file.chown", "file.set_mode"}},
		{name: "already-matches", request: fixed, initial: fixed, want: salt.SaltFileSucceeded},
		{name: "already-matches-but-revoked", request: fixed, initial: fixed, deny: 1, want: salt.SaltFileFailed, err: salt.ErrSaltFileNotSent},
		{name: "preserve-group", request: salt.SaltFileAttributes{Owner: fixed.Owner}, want: salt.SaltFileSucceeded,
			writes: []string{"file.chown"}, expectedChown: []string{attributesFixturePath, fixed.Owner, current.Group}},
		{name: "preserve-owner", request: salt.SaltFileAttributes{Group: fixed.Group}, want: salt.SaltFileSucceeded,
			writes: []string{"file.chown"}, expectedChown: []string{attributesFixturePath, current.Owner, fixed.Group}},
		{name: "mode-only", request: salt.SaltFileAttributes{Mode: fixed.Mode}, want: salt.SaltFileSucceeded, writes: []string{"file.set_mode"}},
		{name: "revoked-before-owner", request: fixed, deny: 1, want: salt.SaltFileFailed, err: salt.ErrSaltFileNotSent},
		{name: "revoked-before-mode", request: fixed, deny: 2, want: salt.SaltFileFailed, err: salt.ErrSaltFileNotSent, writes: []string{"file.chown"}},
		{name: "authorization-required", request: fixed, noAuthority: true, want: salt.SaltFileFailed, err: salt.ErrSaltFileInvalid},
		{name: "symbolic-link", request: fixed, leaf: "link", want: salt.SaltFileFailed, err: salt.ErrSaltFileNotSent},
		{name: "hard-link", request: fixed, hardLink: true, want: salt.SaltFileFailed, err: salt.ErrSaltFileInvalid},
		{name: "ambiguous-hard-link-check", request: fixed, hardLink: "false", want: salt.SaltFileFailed, err: salt.ErrSaltFileLookupUnavailable},
		{name: "directory", request: fixed, leaf: "dir", want: salt.SaltFileFailed, err: salt.ErrSaltFileNotSent},
		{name: "fifo", request: fixed, leaf: "fifo", want: salt.SaltFileFailed, err: salt.ErrSaltFileNotSent},
		{name: "ancestor-link", request: fixed, ancestor: "link", want: salt.SaltFileFailed, err: salt.ErrSaltFileNotSent},
		{name: "unexpected-digest", request: fixed, digest: strings.Repeat("b", 64), want: salt.SaltFileDigestMismatch, err: salt.ErrSaltFileSourceMismatch},
		{name: "outside-managed-root", request: fixed, outOfScope: true, want: salt.SaltFileFailed, err: salt.ErrSaltFileNotSent},
		{name: "explicit-owner-false", request: fixed, chown: "false", want: salt.SaltFileFailed, writes: []string{"file.chown"}},
		{name: "explicit-owner-error", request: fixed, chown: "markedError", want: salt.SaltFileFailed, writes: []string{"file.chown"}},
		{name: "old-mode-false", request: fixed, chmod: "stringFalse", want: salt.SaltFileFailed, writes: []string{"file.chown", "file.set_mode"}},
		{name: "owner-true-without-change", request: fixed, chown: "unappliedTrue", want: salt.SaltFilePending,
			err: salt.ErrSaltFileUnconfirmed, writes: []string{"file.chown"}},
		{name: "mode-empty-without-change", request: fixed, chmod: "empty", want: salt.SaltFilePending,
			err: salt.ErrSaltFileUnconfirmed, writes: []string{"file.chown", "file.set_mode"}},
		{name: "lost-reply-confirmed-by-state", request: fixed, chown: "lostAfterChange", chmod: "lostAfterChange",
			want: salt.SaltFileSucceeded, writes: []string{"file.chown", "file.set_mode"}},
		{name: "lost-reply-not-confirmed", request: fixed, chown: "lostWithoutChange", want: salt.SaltFilePending,
			err: salt.ErrSaltFileUnconfirmed, writes: []string{"file.chown"}},
		{name: "content-changed-after-owner", request: fixed, changedContent: true, want: salt.SaltFilePending,
			err: salt.ErrSaltFileUnconfirmed, writes: []string{"file.chown"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := &attributesFixture{actual: current, leaf: "file", ancestor: row.ancestor, digest: digest, chown: row.chown,
				chmod: row.chmod, expectedChown: []string{attributesFixturePath, fixed.Owner, fixed.Group}, changedContent: row.changedContent, hardLink: row.hardLink}
			if row.leaf != "" {
				f.leaf = row.leaf
			}
			if row.digest != "" {
				f.digest = row.digest
			}
			if row.initial != (salt.SaltFileAttributes{}) {
				f.actual = row.initial
			}
			if row.expectedChown != nil {
				f.expectedChown = row.expectedChown
			}
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.serve(t, w, r) }))
			defer server.Close()
			backend, target := fileTestTarget(t, server.URL, "fixture-account", "fixed-fixture-password", salt.WithHTTPClient(server.Client()))
			before := func(context.Context) error {
				f.mu.Lock()
				defer f.mu.Unlock()
				f.before++
				if f.before == row.deny {
					return revoked
				}
				return nil
			}
			if row.noAuthority {
				before = nil
			}
			exactPath := attributesFixturePath
			if row.outOfScope {
				exactPath = "/tmp/worker.conf"
			}
			state, err := backend.ApplyRegisteredFileAttributes(t.Context(), target, exactPath, digest, row.request, before)
			if state != row.want || !errors.Is(err, row.err) || row.deny != 0 && !errors.Is(err, revoked) {
				t.Fatalf("attributes = (%s, %v), want (%s, %v)", state, err, row.want, row.err)
			}
			if row.name == "owner-then-mode" || row.name == "already-matches" || row.name == "lost-reply-confirmed-by-state" {
				observed, err := backend.InspectRegisteredFileAttributes(t.Context(), target, exactPath, digest)
				if err != nil || observed != fixed {
					t.Fatalf("attributes readback = (%+v, %v)", observed, err)
				}
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if !slices.Equal(f.writes, row.writes) {
				t.Fatalf("metadata calls = %v, want %v", f.writes, row.writes)
			}
			if len(f.writes) > 0 && f.hashReads < 1+2*len(f.writes) {
				t.Fatalf("performed %d writes after only %d digest readbacks", len(f.writes), f.hashReads)
			}
		})
	}
}
