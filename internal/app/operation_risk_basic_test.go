package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"testing"

	"hiops/internal/approval"
	"hiops/internal/httpx"
	"hiops/internal/ops"
	"hiops/internal/release"
)

// TestLegacyRiskGrantProtectsOriginalBasicJob verifies Z4: basic operations
// (pushfile, sendfile, runscript) execute directly without any approval order even if
// legacy risk policies exist, while still rejecting hosts outside the environment.
func TestLegacyRiskGrantProtectsOriginalBasicJob(t *testing.T) {
	db := environmentTestDB(t)
	s, err := New(context.Background(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL"), LegacyAppID: "risk-app"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeProjectionScopes(s) })
	envDB := mainEnvDB(t, s)
	h := historicalHandler(t, s, nil)
	operator := loginProjectionUser(t, h, "admin")
	if _, err = db.Exec(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash)
 VALUES('risk-node','main','risk-node','staging','192.0.2.219',$1)`, release.ReleaseHash([]byte("isolated-node-token"))); err != nil {
		t.Fatal(err)
	}
	request := func(method, path string, body any, want int) httpx.PortalInput {
		t.Helper()
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(method, path, bytes.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(operator)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var result httpx.PortalInput
		if w.Code != want || json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatalf("%s %s: got HTTP %d, want %d: %s", method, path, w.Code, want, w.Body)
		}
		return result
	}
	api := httpx.LegacyPrefix + "/api/v1/projects/main/operation-risk"
	for _, kind := range []string{approval.RiskPushFile, approval.RiskSendFile, approval.RiskRunScript} {
		request("PUT", api+"/policy/"+kind, httpx.PortalInput{"enabled": true}, 404)
	}
	mode := 0
	basicAPI := httpx.LegacyPrefix + "/foundation/api/basicom/"

	// 1. pushfile: unregistered host rejected, registered env host succeeds WITHOUT approval order.
	in := ops.BasicJobInput{
		Name: "risk-push", Type: "pushfile", Mode: &mode, Timeout: 300, ApplyType: 2,
		Servers:    []ops.BasicServer{{HostName: "unregistered-node", Address: "192.0.2.219"}},
		Parameters: ops.BasicParameters{Path: "/collection/receipt.txt"},
	}
	if out := request("POST", basicAPI+"pushfile/start", in, 200); out["code"] != "201" {
		t.Fatalf("expected unregistered host rejection, got %+v", out)
	}
	in.Servers[0].HostName = "risk-node"
	if out := request("POST", basicAPI+"pushfile/start", in, 200); out["code"] != "200" {
		t.Fatalf("expected pushfile without approval order to succeed, got %+v", out)
	}

	// 2. sendfile & runscript succeed WITHOUT approval order.
	if _, err = envDB.Exec(`INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,filename,storage_location,source)
 VALUES('risk-file','risk-app','risk-app','repository','sample.txt','sample.txt','risk/sample.txt','` + httpx.LegacyStoreType + `');
 INSERT INTO software_transfer_files(appid,pathname,contents,sha256,owner_id)
 VALUES('risk-app','/risk/sample.txt',decode('74657374','hex'),sha256(decode('74657374','hex')),'admin');`); err != nil {
		t.Fatal(err)
	}
	backup := false
	sendIn := ops.BasicJobInput{
		Name: "risk-send", Type: "sendfile", Mode: &mode, Timeout: 300, ApplyType: 2,
		Servers: []ops.BasicServer{{HostName: "risk-node", Address: "192.0.2.219"}},
		Parameters: ops.BasicParameters{
			Name: "sample.txt", Destination: "/tmp/sample.txt", Source: httpx.LegacyStoreType,
			Package: "risk-file", Mode: "0644", Replace: &backup,
		},
	}
	if out := request("POST", basicAPI+"sendfile/start", sendIn, 200); out["code"] != "200" {
		t.Fatalf("expected sendfile without approval order to succeed, got %+v", out)
	}

	const scriptText = "echo z4-ok"
	digest := release.ReleaseHash([]byte(scriptText))
	if _, err = envDB.Exec(`INSERT INTO ops_scripts(id,appid,script_name,type,content,sha256,script_status,approved_by,approved_at)
 VALUES('z4-risk-script','risk-app','z4-ok','shell',$1,$2,'approved','initial-admin',now())`, scriptText, digest); err != nil {
		t.Fatal(err)
	}
	if _, err = envDB.Exec(`INSERT INTO ops_node_script_sync(node_id,project_id,node_name,synced_revision,synced_digests)
 VALUES('risk-node','main','risk-node',1,jsonb_build_array($1::text))`, digest); err != nil {
		t.Fatal(err)
	}
	runIn := ops.BasicJobInput{
		Name: "risk-run", Type: "runscript", Mode: &mode, Timeout: 300, ApplyType: 2,
		Servers:    []ops.BasicServer{{HostName: "risk-node", Address: "192.0.2.219"}},
		Parameters: ops.BasicParameters{ScriptType: "shell", Script: scriptText},
	}
	if out := request("POST", basicAPI+"runscript/start", runIn, 200); out["code"] != "200" {
		t.Fatalf("expected runscript without approval order to succeed, got %+v", out)
	}
}
