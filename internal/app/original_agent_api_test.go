package app

import (
	"bytes"
	"context"
	"encoding/json"
	"hiops/internal/httpx"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"hiops/internal/delivery/wire"
	"hiops/internal/keyring"
	"hiops/internal/node"
	"hiops/internal/node/saltjob"
	"hiops/internal/release"
)

func TestOriginalAgentScopedCompatibilityPostgres(t *testing.T) {
	db := environmentTestDB(t)
	const account = "fixture-user"
	const secret = "fixture-password"
	key := strings.Repeat("ac", 32)
	var masterCalls atomic.Int32
	master := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if r.Method != "POST" || r.URL.Path != "/login" || json.NewDecoder(r.Body).Decode(&body) != nil || body["username"] != account ||
			body["password"] != secret || body["eauth"] != "pam" {
			http.Error(w, "unexpected master receipt", http.StatusBadRequest)
			return
		}
		masterCalls.Add(1)
		httpx.WriteJSON(w, http.StatusOK, httpx.PortalInput{"return": []httpx.PortalInput{{"token": "isolated-master-token"}}})
	}))
	defer master.Close()
	ip, rawPort, err := net.SplitHostPort(strings.TrimPrefix(master.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(rawPort)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(context.Background(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL"), Delivery: wire.Options{CredentialKey: key}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeProjectionScopes(s) })
	envDB := mainEnvDB(t, s)
	handler := historicalHandler(t, s, nil)
	admin := loginProjectionUser(t, handler, "admin")
	otherSession := loginProjectionUser(t, handler, "admin")
	operator := grantProjectionUser(t, handler, admin, "main", "compat-operator", "operator")
	operatorSession := loginProjectionUser(t, handler, operator.Username)
	if _, err = db.Exec(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash,last_seen)
 VALUES ('compat-node-a','main','node-a','staging','192.0.2.221',$1,clock_timestamp()),
 ('compat-node-b','main','node-b','staging','192.0.2.222',$1,NULL)`, release.ReleaseHash([]byte("local-test-agent-token"))); err != nil {
		t.Fatal(err)
	}
	encrypted, err := keyring.SealCredential(key, "master/main/1", secret)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = envDB.Exec(`INSERT INTO node_salt_masters(id,endpoint,address,username,secret,properties,creator,updater)
 OVERRIDING SYSTEM VALUE VALUES(1,$1,$2::inet,$3,$4,'{}','fixture','fixture')`, master.URL, ip, account, encrypted); err != nil {
		t.Fatal(err)
	}
	if _, err = envDB.Exec(`INSERT INTO cmdb_instances(kind,id,payload) VALUES
 ('node_asset_inventory','compat-node-a',jsonb_build_object(
 'id','compat-node-a','appid','main','registeredName','node-a','registeredAddress','192.0.2.221','observedAt',clock_timestamp(),
 'snapshot','{"managedFiles":[{"application":"main","environment":"staging","status":"present","artifactBytes":19}]}'::jsonb))`); err != nil {
		t.Fatal(err)
	}
	call := func(path string, input httpx.PortalInput, cookie *http.Cookie, status int) httpx.PortalInput {
		t.Helper()
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", path, bytes.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		var out httpx.PortalInput
		if w.Code != status || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatalf("%s: expected %d got %d %s", path, status, w.Code, w.Body)
		}
		return out
	}
	login := func(cookie *http.Cookie, target string) string {
		out := call(saltjob.OriginalSaltAPI+"/login", httpx.PortalInput{"type": "salt", "hostList": []string{target}}, cookie, 200)
		payload := out["return"].([]any)[0].(map[string]any)
		proof := payload["token"].(string)
		if proof == "" || payload["eauth"] != httpx.LegacySaltEAuth || strings.Contains(proof, cookie.Value) {
			t.Fatal("token did not preserve session isolation")
		}
		return proof
	}
	call(saltjob.OriginalSaltAPI+"/login", httpx.PortalInput{}, nil, 401)
	token := login(admin, "node-a")
	body := httpx.PortalInput{"fun": "test.ping", "tgt": "compat-node-a", "token": token}
	out := call(saltjob.OriginalSaltAPI, body, admin, 200)
	if out["data"].([]any)[0].(map[string]any)["node-a"] != true {
		t.Fatal(out)
	}
	call(saltjob.OriginalSaltAPI, body, otherSession, 401)
	call(saltjob.OriginalSaltAPI, httpx.PortalInput{"fun": "test.ping", "tgt": "node-b", "token": token}, admin, 403)
	call(saltjob.OriginalSaltAPI, httpx.PortalInput{"fun": "cmd.run", "tgt": "node-a", "token": token, "arg": []string{"hostname"}}, admin, 422)
	nonAdmin := login(operatorSession, "node-a")
	call(saltjob.OriginalSaltAPI, httpx.PortalInput{"fun": "service.status", "tgt": "node-a", "token": nonAdmin}, operatorSession, 403)
	out = call(saltjob.OriginalSaltAPI, httpx.PortalInput{"fun": "service.status", "tgt": "node-a", "token": token}, admin, 200)
	id, ok := out["data"].(map[string]any)["id"].(string)
	if !ok || id == "" {
		t.Fatal(out)
	}
	var action, bound, state string
	if err := db.QueryRow(`SELECT action,node_id,status FROM node_service_operations WHERE id=$1`, id).Scan(&action, &bound, &state); err != nil ||
		action != "status" || bound != "compat-node-a" || state != "queued" {
		t.Fatal(action, bound, state, err)
	}
	call(node.OriginalFileCommand, httpx.PortalInput{"ip": "192.0.2.221", "pwd": "invalid-browser-input", "command": "status"}, admin, 422)
	call(node.OriginalFileCommand, httpx.PortalInput{"ip": "192.0.2.221", "command": "status"}, operatorSession, 403)
	call(node.OriginalFileCommand, httpx.PortalInput{"ip": "192.0.2.221", "command": "unregistered"}, admin, 422)
	out = call(node.OriginalFileCommand, httpx.PortalInput{"ip": "192.0.2.221", "command": "status"}, admin, 200)
	if out["data"].(map[string]any)["online"] != true {
		t.Fatal(out)
	}
	out = call(node.OriginalFileCommand, httpx.PortalInput{"nodeId": "compat-node-a", "operation": "service-status"}, admin, 200)
	if out["data"].(map[string]any)["id"] != id {
		t.Fatal("duplicate service status did not reuse existing operation", out)
	}
	out = call(node.OriginalFileCommand, httpx.PortalInput{"ip": "192.0.2.221", "operation": "managed-files"}, admin, 200)
	if files := out["data"].(map[string]any)["managedFiles"].([]any); len(files) != 1 || files[0].(map[string]any)["artifactBytes"] != float64(19) {
		t.Fatal(out)
	}
	connection := func(source string, port, status int) httpx.PortalInput {
		return call(node.OriginalConnection, httpx.PortalInput{
			"sourceIp": []string{source}, "targetIp": []httpx.PortalInput{{"ip": ip, "port": port}},
		}, admin, status)
	}
	connection("platform", port+1, 404)
	out = connection("192.0.2.221", port, 200)
	if out["data"].([]any)[0].(map[string]any)["code"] != float64(3) || masterCalls.Load() != 0 {
		t.Fatal("node-to-node connection was not observed", out)
	}
	out = connection("platform", port, 200)
	if masterCalls.Load() != 1 || out["data"].([]any)[0].(map[string]any)["targetResult"].([]any)[0].(map[string]any)["code"] != float64(0) {
		t.Fatal("registered master did not receive native probe", out, masterCalls.Load())
	}
	if err := envDB.QueryRow(`SELECT running FROM node_salt_masters WHERE id=1`).Scan(&state); err != nil || state != "ok" {
		t.Fatal("master receipt was not persisted", state, err)
	}
}
