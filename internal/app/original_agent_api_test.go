package app

import (
	"bytes"
	"context"
	"encoding/json"
	"hiops/internal/httpx"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"hiops/internal/delivery/wire"
	"hiops/internal/node"
	"hiops/internal/release"
)

func TestOriginalAgentScopedCompatibilityPostgres(t *testing.T) {
	db := environmentTestDB(t)
	const ip, port = "192.0.2.10", 8080
	s, err := New(context.Background(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL"), Delivery: wire.Options{CredentialKey: strings.Repeat("ac", 32)}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeProjectionScopes(s) })
	envDB := mainEnvDB(t, s)
	handler := historicalHandler(t, s)
	admin := loginProjectionUser(t, handler, "admin")
	operator := grantProjectionUser(t, handler, admin, "main", "compat-operator", "operator")
	operatorSession := loginProjectionUser(t, handler, operator.Username)
	if _, err = db.Exec(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash,last_seen)
 VALUES ('compat-node-a','main','node-a','staging','192.0.2.221',$1,clock_timestamp()),
 ('compat-node-b','main','node-b','staging','192.0.2.222',$1,NULL)`, release.ReleaseHash([]byte("local-test-agent-token"))); err != nil {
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
	call(node.OriginalFileCommand, httpx.PortalInput{"ip": "192.0.2.221", "pwd": "invalid-browser-input", "command": "status"}, admin, 422)
	call(node.OriginalFileCommand, httpx.PortalInput{"ip": "192.0.2.221", "command": "status"}, operatorSession, 403)
	call(node.OriginalFileCommand, httpx.PortalInput{"ip": "192.0.2.221", "command": "unregistered"}, admin, 422)
	out := call(node.OriginalFileCommand, httpx.PortalInput{"ip": "192.0.2.221", "command": "status"}, admin, 200)
	if out["data"].(map[string]any)["online"] != true {
		t.Fatal(out)
	}
	out = call(node.OriginalFileCommand, httpx.PortalInput{"nodeId": "compat-node-a", "operation": "service-status"}, admin, 200)
	id, _ := out["data"].(map[string]any)["id"].(string)
	var action, bound, state string
	if err := db.QueryRow(`SELECT action,node_id,status FROM node_service_operations WHERE id=$1`, id).Scan(&action, &bound, &state); err != nil ||
		action != "status" || bound != "compat-node-a" || state != "queued" {
		t.Fatal(action, bound, state, err)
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
	connection("platform", port, 422)
	out = connection("192.0.2.221", port, 200)
	if out["data"].([]any)[0].(map[string]any)["code"] != float64(3) {
		t.Fatal("node-to-node connection was not observed", out)
	}
}
