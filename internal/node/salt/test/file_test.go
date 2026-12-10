package salt_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/node/salt"
	"hiops/internal/objectstore"
)

const (
	fileTestSource = "salt://file/salt-jid/fixture.conf"
	fileTestDest   = "/opt/hiops/files/salt-jid/fixture.conf"
	fileTestJID    = "20261205114900123456"
	fileTestMinion = "hiops-salt-proof-minion"
	fileTestDigest = "e562cb9d2b4af33f57a716a2d666145e9f8a94f907d3959f3d6aa6e214857c10"
)

func fileTestTarget(t *testing.T, endpoint, username, password string, options ...salt.BackendOption) (*salt.SaltBackend, salt.SaltTarget) {
	t.Helper()
	key := strings.Repeat("39", 32)
	sealed, err := objectstore.SealCredential(key, "master/main/12", password)
	if err != nil {
		t.Fatal(err)
	}
	return salt.NewSaltBackend("main", key, options...), salt.SaltTarget{AssetID: "asset", Name: "fixed-host", IP: "192.0.2.71", Minion: fileTestMinion,
		Grant: "2d10da63-fdf5-49bf-8c25-f31aa6455770", Master: salt.NewSaltMaster(12, 1, endpoint, "127.0.0.1", username, "pam", sealed)}
}

func TestRegisteredSaltFileRuleBounds(t *testing.T) {
	if !salt.ValidSaltFileRule(fileTestSource, fileTestDest, fileTestDigest) {
		t.Fatal("approved file rule refused")
	}
	for _, example := range [][3]string{
		{"https://files.invalid/file/fixture.conf", fileTestDest, fileTestDigest},
		{"salt://file/sub/../fixture.conf", fileTestDest, fileTestDigest},
		{"salt://file/fixture.conf?saltenv=other", fileTestDest, fileTestDigest},
		{"salt://file/%2e%2e/fixture.conf", fileTestDest, fileTestDigest},
		{fileTestSource, "/etc/fixture.conf", fileTestDigest},
		{fileTestSource, "/opt/hiops/files/link/*", fileTestDigest},
		{fileTestSource, "/opt/hiops/files/./fixture.conf", fileTestDigest},
		{fileTestSource, "/opt/hiops/files/relative/", fileTestDigest},
		{fileTestSource, "/opt/hiops/files//fixture.conf", fileTestDigest},
		{fileTestSource, fileTestDest, strings.ToUpper(fileTestDigest)},
	} {
		if salt.ValidSaltFileRule(example[0], example[1], example[2]) {
			t.Errorf("out-of-scope path or digest accepted: %q", example)
		}
	}
}

func TestRegisteredSaltFileBoundedAsyncReceipt(t *testing.T) {
	var mu sync.Mutex
	var events []string
	issued := 0
	submitMode := "accept"
	lookup := `{}`
	installedDigest := fileTestDigest
	leafMessage := ""
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("Accept") != "application/json" {
			t.Error("incorrect upstream transport")
			w.WriteHeader(400)
			return
		}
		if r.URL.Path == "/login" {
			var in map[string]string
			if json.NewDecoder(r.Body).Decode(&in) != nil || !reflect.DeepEqual(in, map[string]string{"username": "test-user", "password": "test-secret", "eauth": "pam"}) {
				t.Error("incorrect registered login")
				w.WriteHeader(400)
				return
			}
			events = append(events, "login")
			issued++
			_, _ = fmt.Fprintf(w, `{"return":[{"token":"token-%d","expire":%d}]}`, issued, time.Now().Add(time.Minute).Unix())
			return
		}
		var in []lowstate
		if r.URL.Path != "/" || r.Header.Get("X-Auth-Token") != fmt.Sprintf("token-%d", issued) || json.NewDecoder(r.Body).Decode(&in) != nil || len(in) != 1 {
			t.Error("incorrect registered request")
			w.WriteHeader(400)
			return
		}
		call := in[0]
		events = append(events, call.Function)
		if call.Client != "runner" && (call.TargetType != "list" || !slices.Equal(call.Target, []string{fileTestMinion})) {
			t.Error("wrong exact Minion target")
			w.WriteHeader(400)
			return
		}
		switch call.Function {
		case "cp.hash_file":
			if call.Client != "local" || !slices.Equal(call.Args, []string{fileTestSource}) || !reflect.DeepEqual(call.Kwargs, map[string]any{"saltenv": "base"}) {
				t.Error("incorrect source check")
			}
			_, _ = fmt.Fprintf(w, `{"return":[{%q:{"hash_type":"sha256","hsum":%q}}]}`, fileTestMinion, fileTestDigest)
		case "file.stats":
			if call.Client != "local" || len(call.Args) != 1 {
				t.Error("incorrect file stat")
				w.WriteHeader(400)
				return
			}
			dir := path.Dir(fileTestDest)
			switch call.Args[0] {
			case dir:
				if !reflect.DeepEqual(call.Kwargs, map[string]any{"follow_symlinks": true}) {
					t.Error("expected canonical check of the approved immediate parent")
				}
				_, _ = fmt.Fprintf(w, `{"return":[{%q:{"type":"dir","target":%q,"mode":"0755"}}]}`, fileTestMinion, call.Args[0])
			case fileTestDest:
				if call.Kwargs["follow_symlinks"] != false || len(call.Kwargs) > 2 || len(call.Kwargs) == 2 && call.Kwargs["hash_type"] != "sha256" {
					t.Error("expected exact file stat and SHA-256")
				}
				if leafMessage != "" {
					_, _ = fmt.Fprintf(w, `{"return":[{%q:%q}]}`, fileTestMinion, leafMessage)
					return
				}
				_, _ = fmt.Fprintf(w, `{"return":[{%q:{"type":"file","target":%q,"mode":"0644","sum":%q}}]}`, fileTestMinion, fileTestDest, installedDigest)
			default:
				t.Error("unexpected file location")
				w.WriteHeader(400)
			}
		case "cp.get_file":
			if call.Client != "local_async" || !slices.Equal(call.Args, []string{fileTestSource, fileTestDest}) ||
				!reflect.DeepEqual(call.Kwargs, map[string]any{"saltenv": "base", "makedirs": false}) {
				t.Error("copy was not the fixed lowstate")
			}
			switch submitMode {
			case "transport lost":
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error("could not simulate a lost receipt")
					return
				}
				_ = conn.Close()
			case "unauthorized once":
				submitMode = "accept"
				w.WriteHeader(401)
			case "denied":
				w.WriteHeader(403)
			case "no minions":
				_, _ = fmt.Fprint(w, `{"return":[{}]}`)
			default:
				_, _ = fmt.Fprintf(w, `{"return":[{"jid":%q,"minions":[%q],"opaque":"unrelated"}]}`, fileTestJID, fileTestMinion)
			}
		case "jobs.lookup_jid":
			if call.Client != "runner" || call.JID != fileTestJID || call.TargetType != "" || len(call.Target)+len(call.Args)+len(call.Kwargs) != 0 {
				t.Error("runner was not the exact accepted JID")
			}
			_, _ = fmt.Fprintf(w, `{"return":[%s]}`, lookup)
		default:
			t.Error("unexpected action")
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	backend, target := fileTestTarget(t, server.URL, "test-user", "test-secret", salt.WithHTTPClient(server.Client()))
	var allowedCalls int
	stale := errors.New("registration changed")
	discardEventLog := func() []string {
		mu.Lock()
		defer mu.Unlock()
		observed := events
		events = nil
		return observed
	}
	setMode := func(mode string) {
		mu.Lock()
		defer mu.Unlock()
		submitMode = mode
	}
	setReadback := func(result, digest string) {
		mu.Lock()
		defer mu.Unlock()
		lookup, installedDigest = result, digest
	}
	check := func(want ...string) {
		t.Helper()
		if got := discardEventLog(); !slices.Equal(got, want) {
			t.Fatalf("expected fixed requests %q, observed %q", want, got)
		}
	}
	setMode("unauthorized once")
	_, err := backend.SubmitRegisteredFile(t.Context(), target, fileTestSource, fileTestDest, fileTestDigest, false,
		func(context.Context) error {
			allowedCalls++
			if allowedCalls == 2 {
				return stale
			}
			return nil
		})
	if !errors.Is(err, salt.ErrSaltFileNotSent) || !errors.Is(err, stale) || allowedCalls != 2 {
		t.Fatalf("401 retry opened a revoked stream: %v", err)
	}
	check("login", "file.stats", "file.stats", "cp.hash_file", "cp.get_file", "login", "file.stats", "file.stats", "cp.hash_file")

	setMode("transport lost")
	job, err := backend.SubmitRegisteredFile(t.Context(), target, fileTestSource, fileTestDest, fileTestDigest, false)
	if !errors.Is(err, salt.ErrSaltFileUnconfirmed) || job != (salt.SaltFileJob{}) {
		t.Fatalf("lost response was not classified as uncertain: %v", err)
	}
	check("file.stats", "file.stats", "cp.hash_file", "cp.get_file")
	setMode("denied")
	_, err = backend.SubmitRegisteredFile(t.Context(), target, fileTestSource, fileTestDest, fileTestDigest, false)
	if !errors.Is(err, salt.ErrSaltFileRejected) {
		t.Fatalf("explicit 403 did not produce rejection: %v", err)
	}
	check("file.stats", "file.stats", "cp.hash_file", "cp.get_file")
	setMode("no minions")
	_, err = backend.SubmitRegisteredFile(t.Context(), target, fileTestSource, fileTestDest, fileTestDigest, false)
	if !errors.Is(err, salt.ErrSaltFileRejected) {
		t.Fatalf("Salt's empty publication did not produce rejection: %v", err)
	}
	check("file.stats", "file.stats", "cp.hash_file", "cp.get_file")
	_, err = backend.SubmitRegisteredFile(t.Context(), target, fileTestSource, fileTestDest, strings.Repeat("0", 64), false)
	if !errors.Is(err, salt.ErrSaltFileSourceMismatch) || !errors.Is(err, salt.ErrSaltFileNotSent) {
		t.Fatalf("source digest failure reached the write path: %v", err)
	}
	check("file.stats", "file.stats", "cp.hash_file")

	setMode("accept")
	setLeaf := func(message string) {
		mu.Lock()
		leafMessage = message
		mu.Unlock()
	}
	setLeaf("permission denied")
	if _, err := backend.SubmitRegisteredFile(t.Context(), target, fileTestSource, fileTestDest, fileTestDigest, false); !errors.Is(err, salt.ErrSaltFileNotSent) {
		t.Fatalf("uncertain or denied leaf was admitted for delivery: %v", err)
	}
	check("file.stats", "file.stats")
	setLeaf("ERROR: Path not found: " + fileTestDest)
	job, err = backend.SubmitRegisteredFile(t.Context(), target, fileTestSource, fileTestDest, fileTestDigest, false)
	if err != nil || job.JID != fileTestJID || len(job.Proof) != 64 {
		t.Fatalf("valid receipt not sealed: %v", err)
	}
	check("file.stats", "file.stats", "cp.hash_file", "cp.get_file")
	setReadback(fmt.Sprintf(`{%q:%q}`, fileTestMinion, fileTestDest), fileTestDigest)
	if _, err := backend.LookupRegisteredFile(t.Context(), target, job, fileTestDest, fileTestDigest); !errors.Is(err, salt.ErrSaltFileLookupUnavailable) {
		t.Fatalf("signed JID reported success without a present regular leaf: %v", err)
	}
	check("jobs.lookup_jid", "file.stats", "file.stats")
	setLeaf("")
	for _, rejected := range []struct {
		job         salt.SaltFileJob
		target      salt.SaltTarget
		destination string
		digest      string
	}{
		{salt.SaltFileJob{JID: fileTestJID, Proof: strings.Repeat("0", 64)}, target, fileTestDest, fileTestDigest},
		{salt.SaltFileJob{JID: "20261205114900123457", Proof: job.Proof}, target, fileTestDest, fileTestDigest},
		{job, target, fileTestDest + ".ini", fileTestDigest},
		{job, target, fileTestDest, strings.Repeat("0", 64)},
	} {
		if _, err := backend.LookupRegisteredFile(t.Context(), rejected.target, rejected.job, rejected.destination, rejected.digest); !errors.Is(err, salt.ErrSaltFileInvalid) {
			t.Fatalf("altered receipt used for a runner query: %v", err)
		}
	}
	rebound := target
	rebound.Master.Revision++
	if _, err := backend.LookupRegisteredFile(t.Context(), rebound, job, fileTestDest, fileTestDigest); !errors.Is(err, salt.ErrSaltFileInvalid) {
		t.Fatalf("changed Master revision used for a runner query: %v", err)
	}
	check()
	for _, test := range []struct {
		raw, digest string
		want        salt.SaltFileResult
		wantErr     error
	}{
		{`{}`, fileTestDigest, salt.SaltFilePending, nil},
		{fmt.Sprintf(`{%q:false}`, fileTestMinion), fileTestDigest, salt.SaltFileFailed, nil},
		{fmt.Sprintf(`{%q:""}`, fileTestMinion), fileTestDigest, salt.SaltFileFailed, nil},
		{fmt.Sprintf(`{%q:null}`, fileTestMinion), fileTestDigest, "", salt.ErrSaltFileLookupUnavailable},
		{`{"other-minion":true}`, fileTestDigest, "", salt.ErrSaltFileLookupUnavailable},
		{fmt.Sprintf(`{%q:true}`, fileTestMinion), fileTestDigest, "", salt.ErrSaltFileLookupUnavailable},
		{fmt.Sprintf(`{%q:"/unexpected"}`, fileTestMinion), fileTestDigest, "", salt.ErrSaltFileLookupUnavailable},
		{fmt.Sprintf(`{%q:%q}`, fileTestMinion, fileTestDest), strings.Repeat("a", 64), salt.SaltFileDigestMismatch, nil},
		{fmt.Sprintf(`{%q:%q}`, fileTestMinion, fileTestDest), fileTestDigest, salt.SaltFileSucceeded, nil},
	} {
		setReadback(test.raw, test.digest)
		result, err := backend.LookupRegisteredFile(t.Context(), target, job, fileTestDest, fileTestDigest)
		if !errors.Is(err, test.wantErr) || result != test.want {
			t.Errorf("expected normalized %q / %v, got %q / %v", test.want, test.wantErr, result, err)
		}
	}
}
