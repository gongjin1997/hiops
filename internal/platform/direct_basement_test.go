package platform

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDirectBasementOriginalScopePostgres(t *testing.T) {
	f := newLifecycleDBFixture(t)
	keyFile := filepath.Join(t.TempDir(), "basement-auth")
	if err := os.WriteFile(keyFile, []byte("fixture-first\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var calls []string
	var latest, pingURL string
	var failPing, stale, rejectBoth bool
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("userid") != "" ||
			r.Header.Get("appid") != "" || r.Header.Get("appKey") != "" {
			t.Errorf("unexpected original outbound headers")
		}
		w.Header().Set("Content-Type", "application/json")
		var input map[string]any
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Errorf("invalid wire body: %v", err)
			return
		}
		switch r.URL.Path {
		case "/basement/login":
			calls = append(calls, "login")
			if r.Header.Get("X-Auth-Token") != "" || len(input) != 2 || input["eauth"] != "privetkey" ||
				(input["auth"] != "fixture-first" && input["auth"] != "fixture-second") {
				t.Error("login did not match fixed Java wire")
			}
			latest = fmt.Sprintf("fixture-upstream-token-%d", len(calls))
			fmt.Fprintf(w, `{"return":[{"token":%q,"expire":%d}]}`, latest, time.Now().Add(time.Minute).Unix())
		case "/basement/ping":
			calls = append(calls, "ping")
			expected, _ := json.Marshal(basementPingRequest("fixed-fixture", pingURL))
			got, _ := json.Marshal(input)
			if string(got) != string(expected) {
				t.Errorf("health request was not fixed: %v", input)
			}
			if r.Header.Get("X-Auth-Token") != latest {
				t.Error("forwarded an incorrect remote token")
			}
			if stale || rejectBoth {
				stale = false
				w.WriteHeader(401)
			} else if failPing {
				io.WriteString(w, `{"status":0,"data":{"another-minion":true}}`)
			} else {
				io.WriteString(w, `{"status":0,"data":{"fixed-fixture":true}}`)
			}
		default:
			t.Errorf("unexpected endpoint %q", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	pingURL = upstream.URL + "/basement/ping"
	app := f.server.legacyAppID()
	settings := fmt.Sprintf(`{"main":{"appId":%q,"loginUrl":%q,"pingUrl":%q,"credentialFile":%q,
"targets":[{"assetId":"fixture-basement-asset","hostName":"basement-host","hostIp":"192.0.2.231","minionId":"fixed-fixture"}]}}`,
		app, upstream.URL+"/basement/login", upstream.URL+"/basement/ping", keyFile)
	providers, err := DecodeDirectBasement(settings)
	if err != nil {
		t.Fatal(err)
	}
	providers["main"].client = upstream.Client()
	f.server.options.DirectBasement = providers
	handler := f.server.Handler(nil)
	f.exec(`INSERT INTO legacy_cmdb_documents(kind,id,payload) VALUES ('cmdb_host_t','fixture-basement-asset',
jsonb_build_object('id','fixture-basement-asset','appid',$1::text,'host_name','basement-host','host_innerip','192.0.2.231'))`, app)

	run := func(path, input, environment string, cookie *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("POST", originalSaltAPI+path, strings.NewReader(input))
		r.Header.Set("X-LiveOps-Environment", environment)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, r)
		if strings.Contains(out.Body.String(), "fixture-upstream-token") || strings.Contains(out.Body.String(), "fixture-second") {
			t.Fatal("upstream credential escaped the controller")
		}
		return out
	}
	expect := func(out *httptest.ResponseRecorder, status int) {
		t.Helper()
		if out.Code != status {
			t.Fatalf("HTTP %d, want %d: %s", out.Code, status, out.Body.String())
		}
	}
	ticket := func(out *httptest.ResponseRecorder) string {
		t.Helper()
		expect(out, 200)
		var value struct {
			Return []struct{ Token string }
		}
		if err := json.Unmarshal(out.Body.Bytes(), &value); err != nil || len(value.Return) != 1 || value.Return[0].Token == "" {
			t.Fatalf("invalid local ticket: %v", err)
		}
		return value.Return[0].Token
	}
	events := func(want string) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if strings.Join(calls, ",") != want {
			t.Fatalf("upstream operations %v, want %q", calls, want)
		}
		calls = nil
	}
	ping := func(typ, token, target string) *httptest.ResponseRecorder {
		return run("", fmt.Sprintf(`{"type":%q,"client":"local","fun":"test.ping","tgt":[%q],"token":%q}`, typ, target, token), "main", f.cookie)
	}

	login := `{"type":"BaSeMeNt","hostList":["basement-host"]}`
	local := ticket(run("/login", login, "main", f.cookie))
	events("login")
	all := ticket(run("/login", `{"type":"basement","hostList":[]}`, "main", f.cookie))
	events("")
	if all == "" || !strings.Contains(local, ".basement:") {
		t.Fatal("a domain-separated Basement ticket is required")
	}
	now := time.Now().Add(-time.Second)
	provider := providers["main"]
	provider.mu.Lock()
	provider.cached.expiry = now
	provider.mu.Unlock()
	_ = ticket(run("/login", login, "main", f.cookie))
	events("login")
	ok := ping("basement", local, "basement-host")
	expect(ok, 200)
	if !strings.Contains(ok.Body.String(), `"return":[{"basement-host":true}]`) {
		t.Fatal(ok.Body.String())
	}
	events("ping")

	expect(ping("salt", local, "basement-host"), 401)
	native := ticket(run("/login", `{}`, "main", f.cookie))
	expect(ping("basement", native, "basement-host"), 401)
	otherSession := httptest.NewRequest("POST", originalSaltAPI, strings.NewReader(fmt.Sprintf(
		`{"type":"basement","client":"local","fun":"test.ping","tgt":"basement-host","token":%q}`, local)))
	otherSession.AddCookie(loginProjectionUser(t, handler, "admin"))
	outsideSession := httptest.NewRecorder()
	handler.ServeHTTP(outsideSession, otherSession)
	expect(outsideSession, 401)
	expect(ping("basement", local, "*"), 403)
	expect(run("", fmt.Sprintf(`{"type":"basement","client":"local_async","fun":"test.ping","tgt":"basement-host","token":%q}`, local), "main", f.cookie), 422)
	expect(run("", fmt.Sprintf(`{"type":"basement","client":"local","fun":"not-approved","tgt":"basement-host","token":%q}`, local), "main", f.cookie), 422)
	expect(run("/login", login, "not-authorized", f.cookie), 403)
	expect(run("/login", login, "main", nil), 401)
	events("")

	if err := os.WriteFile(keyFile+".new", []byte("fixture-second\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(keyFile+".new", keyFile); err != nil {
		t.Fatal(err)
	}
	expect(ping("basement", local, "basement-host"), 200)
	events("login,ping")
	mu.Lock()
	stale = true
	mu.Unlock()
	expect(ping("basement", local, "basement-host"), 200)
	events("ping,login,ping")
	mu.Lock()
	rejectBoth = true
	mu.Unlock()
	expect(ping("basement", local, "basement-host"), 502)
	events("ping,login,ping")
	mu.Lock()
	rejectBoth = false
	failPing = true
	mu.Unlock()
	out := ping("basement", local, "basement-host")
	expect(out, 502)
	if strings.Contains(out.Body.String(), "another-minion") || strings.Contains(out.Body.String(), "basement-host") {
		t.Fatal("unknown response appeared as an observed host")
	}
	events("login,ping")

	// A same-identity asset update advances its local revision. An earlier
	// ticket may no longer publish a result for that record.
	f.exec(`UPDATE legacy_cmdb_documents SET payload=jsonb_set(payload,'{description}','"fixture-updated"')
 WHERE id='fixture-basement-asset'`)
	expect(ping("basement", local, "basement-host"), 409)
	events("")
	local = ticket(run("/login", login, "main", f.cookie))
	events("")

	f.exec(`UPDATE legacy_cmdb_documents SET payload=jsonb_set(payload,'{host_innerip}','"192.0.2.239"')
WHERE id='fixture-basement-asset'`)
	expect(ping("basement", local, "basement-host"), 409)
	events("")
}

func TestDirectBasementRejectsUnsafeConfiguration(t *testing.T) {
	for _, raw := range []string{
		`{"main":{},"main":{}}`,
		`{"main":{"appId":"app","loginUrl":"http://127.0.0.1/login","pingUrl":"http://127.0.0.1/ping","credentialFile":"/tmp/fixture","targets":[{"assetId":"a","hostName":"a","hostIp":"192.0.2.1","minionId":"m"}]}}`,
		`{"main":{"appId":"app","loginUrl":"https://first.invalid/login","pingUrl":"https://second.invalid/ping","credentialFile":"/tmp/fixture","targets":[{"assetId":"a","hostName":"a","hostIp":"192.0.2.1","minionId":"m"}]}}`,
		`{"main":{"appId":"app","loginUrl":"https://first.invalid/login","pingUrl":"https://first.invalid/ping","credentialFile":"/tmp/fixture","targets":[{"assetId":"a","hostName":"a","hostIp":"192.0.2.1","minionId":"*"}]}}`,
	} {
		if _, err := DecodeDirectBasement(raw); err == nil {
			t.Fatal("unsafe direct Basement registration was accepted")
		}
	}
}

func TestDirectBasementHealthWireRejectsUnconfirmed(t *testing.T) {
	for _, input := range []string{
		`{"status":1,"data":{"minion":true}}`, `{"status":0,"data":{"minion":"true"}}`,
		`{"status":0,"data":{"other":true}}`, `{"return":[{"minion":true}]}`, `{"status":0,"data":{"minion":true,"other":false}}`,
	} {
		if online, err := basementPingResult([]byte(input), "minion"); online || err == nil {
			t.Fatal("unconfirmed health accepted")
		}
	}
	if online, err := basementPingResult([]byte(`{"status":"0","data":{"minion":false}}`), "minion"); online || err != nil {
		t.Fatal("explicit offline was not preserved", online, err)
	}
}
