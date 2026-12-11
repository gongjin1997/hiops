package app

import (
	"bytes"
	"context"
	"encoding/json"
	"hiops/internal/httpx"

	"hiops/internal/approval"
	"hiops/internal/ops"
	"hiops/internal/release"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
)

func TestLegacyRiskGrantProtectsOriginalBasicJob(t *testing.T) {
	db := environmentTestDB(t)
	s, err := New(context.Background(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL"), LegacyAppID: "risk-app"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeProjectionScopes(s) })
	envDB := mainEnvDB(t, s)
	h := s.Handler(nil)
	operator := loginProjectionUser(t, h, "admin")
	approvedBy := grantProjectionUser(t, h, operator, "main", "basic-approver", "admin")
	approver := loginProjectionUser(t, h, approvedBy.Username)
	if _, err = db.Exec(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash)
 VALUES('risk-node','main','risk-node','staging','192.0.2.219',$1)`, release.ReleaseHash([]byte("isolated-node-token"))); err != nil {
		t.Fatal(err)
	}
	request := func(method, path string, body any, cookies []*http.Cookie, headers map[string]string, want int) (*httptest.ResponseRecorder, httpx.PortalInput) {
		t.Helper()
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(method, path, bytes.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		for _, c := range cookies {
			r.AddCookie(c)
		}
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var result httpx.PortalInput
		if w.Code != want || json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatalf("%s %s: got HTTP %d, want %d: %s", method, path, w.Code, want, w.Body)
		}
		return w, result
	}
	adminCookies := []*http.Cookie{operator}
	api := httpx.LegacyPrefix + "/api/v1/projects/main/operation-risk"
	for _, kind := range []string{approval.RiskPushFile, approval.RiskRunScript} {
		request("PUT", api+"/policy/"+kind, httpx.PortalInput{"enabled": true}, adminCookies, nil, 200)
	}
	_, out := request("POST", api, approval.RiskOrderInput{
		Operation: approval.RiskPushFile, Resource: "risk-app", RuleID: 2, Reason: "approved test collect",
	}, adminCookies, nil, 201)
	order := out["processNumber"].(string)
	request("POST", api+"/"+order+"/decision", approval.RiskDecision{Status: "approved", Reason: "independent review"}, []*http.Cookie{approver}, nil, 200)
	wire := func(payload httpx.PortalInput) httpx.PortalInput {
		return httpx.PortalInput{"data": httpx.PortalInput{"attributes": payload}}
	}
	w, out := request("POST", approval.LegacyRiskAPI+"/initialization", wire(httpx.PortalInput{
		"invokingMethod": approval.RiskLegacyScriptMethod, "objectList": []string{"risk-app"}, "projectId": "risk-app",
		"enterpriseId": "test-tenant", "serviceId": "legacy-service", "operator": "spoofed-user",
	}), adminCookies, nil, 200)
	if out["meta"].(map[string]any)["escape"] != false {
		t.Fatal(out)
	}
	var method *http.Cookie
	for _, cookie := range w.Result().Cookies() {
		if cookie.Name == httpx.LegacyRiskAPICodeCookie && cookie.Path == httpx.LegacyPrefix {
			method = cookie
		}
	}
	if method == nil || method.Value != approval.RiskLegacyScriptMethod {
		t.Fatal("missing original SDK operation cookie")
	}
	cookies := []*http.Cookie{operator, method}
	w, out = request("POST", approval.LegacyRiskAPI+"/"+httpx.LegacyRiskCheckSegment, wire(httpx.PortalInput{
		"processNumber": order, "resourcesObjects": []string{"risk-app"}, "rulesId": "2", "processType": "change",
	}), cookies, nil, 200)
	if out["data"] != "Success" || w.Header().Get(httpx.LegacyRiskTokenHeader) == "" {
		t.Fatal(out)
	}
	headers := map[string]string{"fourNum": order, "fourNumType": "2", httpx.LegacyRiskTokenHeader: w.Header().Get(httpx.LegacyRiskTokenHeader)}
	mode := 0
	in := ops.BasicJobInput{
		Name: "risk-push", Type: "pushfile", Mode: &mode, Timeout: 300, ApplyType: 2,
		Servers:    []ops.BasicServer{{HostName: "risk-node", Address: "192.0.2.219"}},
		Parameters: ops.BasicParameters{Path: "/collection/receipt.txt"},
	}
	basicAPI := httpx.LegacyPrefix + "/foundation/api/basicom/"
	request("POST", basicAPI+"pushfile/start", in, cookies, nil, 403)
	request("POST", basicAPI+"runscript/start", in, cookies, headers, 403)
	in.Servers[0].HostName = "unregistered-node"
	_, out = request("POST", basicAPI+"pushfile/start", in, cookies, headers, 200)
	if out["code"] != "201" {
		t.Fatal(out)
	}
	in.Servers[0].HostName = "risk-node"
	_, out = request("POST", basicAPI+"pushfile/start", in, cookies, headers, 200)
	if out["code"] != "200" {
		t.Fatal(out)
	}
	request("POST", basicAPI+"pushfile/start", in, cookies, headers, 403)
	var used bool
	var count int
	if err = envDB.QueryRow(`SELECT consumed_at IS NOT NULL,(SELECT count(*) FROM ops_basic_targets WHERE node_id='risk-node')
 FROM approval_risk_orders WHERE id=$1`, order).Scan(&used, &count); err != nil || !used || count != 1 {
		t.Fatalf("consumed=%v target rows=%d err=%v", used, count, err)
	}

	if _, err = envDB.Exec(`INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,filename,storage_location,source)
 VALUES('risk-file','risk-app','risk-app','repository','sample.txt','sample.txt','risk/sample.txt','` + httpx.LegacyStoreType + `');
 INSERT INTO software_transfer_files(appid,pathname,contents,sha256,owner_id)
 VALUES('risk-app','/risk/sample.txt',decode('74657374','hex'),decode(repeat('a',64),'hex'),'admin');`); err != nil {
		t.Fatal(err)
	}
	backup := false
	for _, item := range []struct {
		kind, operation, method string
		params                  ops.BasicParameters
	}{
		{"sendfile", approval.RiskSendFile, approval.RiskLegacyFileMethod, ops.BasicParameters{
			Name: "sample.txt", Destination: "/deployment/sample.txt", Source: httpx.LegacyStoreType, Package: "risk-file", Mode: "0640", Replace: &backup,
		}},
		{"runscript", approval.RiskRunScript, approval.RiskLegacyScriptMethod, ops.BasicParameters{ScriptType: "shell", Script: "hostname"}},
	} {
		t.Run(item.kind, func(t *testing.T) {
			request("PUT", api+"/policy/"+item.operation, httpx.PortalInput{"enabled": true}, adminCookies, nil, 200)
			_, result := request("POST", api, approval.RiskOrderInput{
				Operation: item.operation, Resource: "risk-app", RuleID: 2, Reason: "test approved " + item.kind,
			}, adminCookies, nil, 201)
			process := result["processNumber"].(string)
			request("POST", api+"/"+process+"/decision", approval.RiskDecision{Status: "approved", Reason: "independent review"}, []*http.Cookie{approver}, nil, 200)
			init, result := request("POST", approval.LegacyRiskAPI+"/initialization", wire(httpx.PortalInput{
				"invokingMethod": item.method, "objectList": []string{"risk-app"}, "projectId": "risk-app",
			}), adminCookies, nil, 200)
			attributes := result["data"].(map[string]any)["attributes"].(map[string]any)
			rules := attributes["dataObject"].(map[string]any)["flowInfo"].([]any)
			if result["meta"].(map[string]any)["escape"] != false || len(rules) != 1 ||
				rules[0].(map[string]any)["ruleId"] != float64(2) {
				t.Fatal(result)
			}
			var cookie *http.Cookie
			for _, c := range init.Result().Cookies() {
				if c.Name == httpx.LegacyRiskAPICodeCookie && c.Path == httpx.LegacyPrefix {
					cookie = c
				}
			}
			if cookie == nil || cookie.Value != item.method {
				t.Fatal("original method cookie missing")
			}
			auth := []*http.Cookie{operator, cookie}
			check, result := request("POST", approval.LegacyRiskAPI+"/"+httpx.LegacyRiskCheckSegment, wire(httpx.PortalInput{
				"processNumber": process, "resourcesObjects": []string{"risk-app"}, "rulesId": "2",
			}), auth, nil, 200)
			if result["data"] != "Success" || check.Header().Get(httpx.LegacyRiskTokenHeader) == "" {
				t.Fatal(result)
			}
			headers := map[string]string{"fourNum": process, "fourNumType": "2", httpx.LegacyRiskTokenHeader: check.Header().Get(httpx.LegacyRiskTokenHeader)}
			input := in
			input.Name, input.Type, input.Parameters = "risk-"+item.kind, item.kind, item.params
			url := basicAPI + item.kind + "/start"
			request("POST", url, input, auth, nil, 403)
			_, result = request("POST", url, input, auth, headers, 200)
			if result["code"] != "200" {
				t.Fatal(result)
			}
			request("POST", url, input, auth, headers, 403)
			if err := envDB.QueryRow(`SELECT o.consumed_at IS NOT NULL,(
 SELECT count(*) FROM ops_basic_targets t JOIN ops_basic_jobs j ON j.job=t.job
 WHERE t.node_id='risk-node' AND j.kind=$2) FROM approval_risk_orders o WHERE o.id=$1`, process, item.kind).
				Scan(&used, &count); err != nil || !used || count != 1 {
				t.Fatalf("consumed=%v target rows=%d err=%v", used, count, err)
			}
			request("PUT", api+"/policy/"+item.operation, httpx.PortalInput{"enabled": false}, adminCookies, nil, 200)
		})
	}
	request("PUT", api+"/policy/"+approval.RiskPushFile, httpx.PortalInput{"enabled": false}, adminCookies, nil, 200)
	for _, method := range []string{approval.RiskLegacyFileMethod, approval.RiskLegacyScriptMethod} {
		w, result := request("POST", approval.LegacyRiskAPI+"/initialization", wire(httpx.PortalInput{
			"invokingMethod": method, "objectList": []string{"risk-app"},
		}), adminCookies, nil, 200)
		if result["meta"].(map[string]any)["escape"] != true || len(w.Result().Cookies()) != 0 {
			t.Fatal(result)
		}
	}
	_, out = request("POST", basicAPI+"pushfile/start", in, adminCookies, nil, 200)
	if out["code"] != "200" {
		t.Fatal(out)
	}
}
