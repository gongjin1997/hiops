package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/node/salt"
	"hiops/internal/node/saltjob"
)

func TestSaltMinionBindingSeparateControlSchemaPostgres(t *testing.T) {
	server, handler := projectionServer(t, Options{
		LegacyAppID: "installed-app",
		Delivery:    wire.Options{CredentialKey: strings.Repeat("38", 32)},
	})
	var controlSchema string
	if err := server.DB.QueryRow("SELECT current_schema()").Scan(&controlSchema); err != nil || controlSchema == "public" {
		t.Fatalf("expected a separate control schema: %q %v", controlSchema, err)
	}
	admin := loginProjectionUser(t, handler, "admin")
	child := createProjectionEnvironment(t, handler, admin, "Salt isolated scope")
	fixture := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) }))
	defer fixture.Close()
	call := func(method, path, environment string, payload httpx.PortalInput, want int) httpx.PortalInput {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(method, path, bytes.NewReader(raw))
		request.AddCookie(admin)
		request.Header.Set("X-HiOPS-Environment", environment)
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		var out httpx.PortalInput
		if response.Code != want || json.Unmarshal(response.Body.Bytes(), &out) != nil {
			t.Fatalf("%s %s: want %d, got %d %s", method, path, want, response.Code, response.Body)
		}
		return out
	}
	login := saltjob.OriginalSaltAPI + "/login"
	selection := httpx.PortalInput{"hostList": []string{"salt-record"}}
	call("POST", login, child, selection, 404)
	const hostIP = "192.0.2.82"
	nodePayload := httpx.PortalInput{"name": "salt-record", "environment": "staging", "address": hostIP}
	identityRequest(t, handler, "POST", testNativeAPI+"/environments/main/nodes", nodePayload, admin, 201, nil)
	saved := call("POST", salt.MasterConfigPath+"/saveSaltMaster", child,
		httpx.PortalInput{"masterApi": fixture.URL, "masterIp": "127.0.0.1", "username": "fixture", "password": "sealed-fixture"}, 200)
	id := int64(saved["data"].(map[string]any)["id"].(float64))
	asset := call("POST", httpx.LegacyPrefix+"/cmdb/api/host/report", child,
		httpx.PortalInput{"host_name": "salt-record", "host_innerip": hostIP, "pip": strconv.FormatInt(id, 10)}, 200)
	assetID := asset["data"].([]any)[0].(map[string]any)["id"].(string)
	bind := call("PUT", salt.SaltMinionBindingPath, child,
		httpx.PortalInput{"assetId": assetID, "masterId": id, "minionId": "fixture-minion", "expectedVersion": ""}, 200)
	if bind["status"] != "0000" {
		t.Fatal(bind)
	}
	selection["expectedBindingVersion"] = bind["data"].(map[string]any)["bindingVersion"]
	// The second environment resolves the external host even with a same-name
	// node in the main environment. This private TLS endpoint denies login.
	call("POST", login, child, selection, 502)
	call("POST", login, "main", selection, 409)
	identityRequest(t, handler, "POST", testNativeAPI+"/environments/"+child+"/nodes", nodePayload, admin, 201, nil)
	call("POST", login, child, selection, 409)
}
