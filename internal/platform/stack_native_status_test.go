package platform

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"liveops/internal/legacyappmodel"
	"liveops/internal/legacydelivery"
	"liveops/internal/nodeoperation"
)

func TestStackStatusReceiptProjectionPostgres(t *testing.T) {
	const app, node, host, address = "main", "status-node", "status-host", "192.0.2.79"
	const service, rule, token = "registered-service", "local-service-fixture", "local-fixture-node-token"
	const memberPath = testSystemEnvironments + "/main/members/"
	const stackPath = legacyappmodel.StackPrefix
	ctx := t.Context()
	s, h := projectionServer(t, Options{LegacyAppID: app, Delivery: legacydelivery.Options{CredentialKey: strings.Repeat("71", 32)}, StackStatusRules: []StackStatusRegistration{
		{Environment: "main", App: app, Node: node, Host: host, Address: address, Port: 18081, Rule: rule, ID: service},
	}})
	admin := loginProjectionUser(t, h, "admin")
	account := grantProjectionUser(t, h, admin, "main", "status-operator", "operator")
	actor := loginProjectionUser(t, h, account.Username)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := s.DB.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO nodes(id,project_id,name,environment,address,token_hash) VALUES($1,'main',$2,'staging',$3,$4)",
		node, host, address, releaseHash([]byte(token)))
	post := func(path string, input portalInput, want string) portalInput {
		t.Helper()
		var out portalInput
		identityRequest(t, h, http.MethodPost, path, input, actor, 200, &out)
		if out["code"] != want {
			t.Fatalf("%s: got %+v, want %s", path, out, want)
		}
		return out
	}
	row := func(path string, in portalInput) map[string]any {
		t.Helper()
		out := post(stackPath+"/"+path, in, "200")
		rows, ok := out["data"].([]any)
		if !ok || len(rows) != 1 {
			t.Fatalf("%s: got %+v, want one row", path, out)
		}
		return rows[0].(map[string]any)
	}
	model := post(legacyappmodel.Prefix+"/save", portalInput{
		"amName": "Stack status fixture", "amVersion": "1", "amType": "app", "share": "N",
		"steps": []portalInput{{"stepType": "createStack", "stepName": "Register service directory",
			"groupId": "catalog-placeholder", "groupName": "status-fixture", "hostInfos": "${targets}", "port": 18081,
			"processRule": rule, "runUser": "fixture", "workPath": "/fixture/work", "logPath": "/fixture/log",
			"command": []portalInput{{"name": "Display", "script": "metadata-only-fixture"}}}},
	}, "200")
	post(legacyappmodel.DeployPrefix+"/deployApp", portalInput{
		"amId": model["data"], "jobName": "Status fixture", "regions": "default", "timeOut": 120,
		"inputParams": []portalInput{{"key": "targets", "type": "hosts", "value": []portalInput{{"hostName": host, "ip": address, "desc": "true"}}}},
	}, "200")
	for range 4 {
		if err := s.ReconcileLegacyAppDeploy(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var group, stack string
	if err := s.DB.QueryRowContext(ctx, `SELECT payload->>'groupId',id FROM liveops_deployment_doc WHERE family='dp_stack_data_t' AND payload->>'appId'=$1`, app).Scan(&group, &stack); err != nil {
		t.Fatal(err)
	}
	directory := func(status string, state any) {
		t.Helper()
		got := row("queryStack", portalInput{"groupId": group, "stackId": stack})
		if got["runningStatus"] != status || got["serviceStatus"] != state || got["stackStatusPendingId"] != nil || got["stackStatusPrevious"] != nil {
			t.Fatalf("directory got %v/%v, want %v/%v", got["runningStatus"], got["serviceStatus"], status, state)
		}
	}
	log := func(job, status, state string) {
		t.Helper()
		got := row("queryStackLog", portalInput{"stackId": stack, "stackLogId": job})
		if got["status"] != status || got["serviceStatus"] != state {
			t.Fatalf("log got %v/%v, want %v/%v", got["status"], got["serviceStatus"], status, state)
		}
	}
	click := func(code string) string {
		t.Helper()
		return portalText(post(legacyappmodel.StackStatusDeployPath, portalInput{
			"stackId": stack, "exceType": "状态检查", "pluginType": "saltstack",
		}, code), "jobId")
	}
	agent := func(path, version, lease string, payload any, status int) []byte {
		t.Helper()
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, nodeoperation.Prefix+path, bytes.NewReader(raw)).WithContext(ctx)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Node-ID", node)
		req.Header.Set("X-Lease-Token", lease)
		req.Header.Set(nodeoperation.StackStatusHeader, version)
		out := httptest.NewRecorder()
		h.ServeHTTP(out, req)
		if out.Code != status {
			t.Fatalf("agent %s: got %d %s, want %d", path, out.Code, out.Body.String(), status)
		}
		return out.Body.Bytes()
	}
	claim := func(version string, expected bool) *nodeoperation.Work {
		t.Helper()
		raw := agent("claim", version, "", nil, http.StatusOK)
		var reply struct{ Work *nodeoperation.Work }
		if json.Unmarshal(raw, &reply) != nil || (reply.Work != nil) != expected {
			t.Fatalf("unexpected node handoff: %s", raw)
		}
		if work := reply.Work; work != nil && (work.Kind != "stackStatus" || work.StackStatus == nil ||
			work.StackStatus.ServiceID != service || work.StackStatus.EnvironmentID != "main" || work.StackStatus.Deadline.IsZero() ||
			bytes.Contains(raw, []byte(rule)) || bytes.Contains(raw, []byte("metadata-only-fixture")) || bytes.Contains(raw, []byte(address))) {
			t.Fatalf("unexpected status handoff metadata: %s", raw)
		}
		return reply.Work
	}
	result := func(work *nodeoperation.Work, state, selector string, code int) {
		t.Helper()
		agent(work.ID+"/result", "", work.Lease, nodeoperation.Result{Success: state != nodeoperation.StackUnknown,
			StackStatus: &nodeoperation.StackStatusResult{ServiceID: service, Selector: selector, State: state}}, code)
	}

	directory("create", nil)
	first := click("200")
	if first == "" {
		t.Fatal("the original endpoint returned no job identifier")
	}
	directory("running", nil)
	click("201")
	claim("", false)
	work := claim(nodeoperation.StackStatusVersion, true)
	result(work, nodeoperation.StackRunning, strings.Repeat("0", 64), http.StatusUnprocessableEntity)
	result(work, nodeoperation.StackRunning, work.StackStatus.Selector, http.StatusOK)
	directory("success", "running")
	log(first, "success", "running")

	revoked := click("200")
	directory("running", "running")
	revokedWork := claim(nodeoperation.StackStatusVersion, true)
	identityRequest(t, h, http.MethodPut, memberPath+account.ID, portalInput{"role": "viewer"}, admin, 200, nil)
	result(revokedWork, nodeoperation.StackStopped, revokedWork.StackStatus.Selector, http.StatusOK)
	identityRequest(t, h, http.MethodPut, memberPath+account.ID, portalInput{"role": "operator"}, admin, 200, nil)
	directory("success", "running")
	log(revoked, "fail", "unknown")

	unknown := click("200")
	unknownWork := claim(nodeoperation.StackStatusVersion, true)
	result(unknownWork, nodeoperation.StackUnknown, unknownWork.StackStatus.Selector, http.StatusOK)
	directory("fail", "unknown")
	log(unknown, "fail", "unknown")
	result(work, nodeoperation.StackRunning, work.StackStatus.Selector, http.StatusOK)
	directory("fail", "unknown")

	stopped := click("200")
	stoppedWork := claim(nodeoperation.StackStatusVersion, true)
	result(stoppedWork, nodeoperation.StackStopped, stoppedWork.StackStatus.Selector, http.StatusOK)
	directory("fail", "stopped")
	log(stopped, "fail", "stopped")

	expired := click("200")
	exec("UPDATE liveops_basic_jobs SET deadline=clock_timestamp()-interval '1 second' WHERE job=$1", expired)
	if worked, err := s.expireBasicJob(ctx); !worked || err != nil {
		t.Fatalf("expiry did not close the status check: %t %v", worked, err)
	}
	directory("fail", "stopped")
	log(expired, "timeout", "unknown")

	rebound := click("200")
	reboundWork := claim(nodeoperation.StackStatusVersion, true)
	update := func(processRule string) {
		t.Helper()
		post(stackPath+"/addStack", portalInput{"stackId": stack, "groupId": group, "hostName": host,
			"hostIp": address, "port": 18081, "processRule": processRule, "command": []any{}}, "200")
	}
	update("different-service-fixture")
	directory("create", nil)
	click("201")
	update(rule)
	result(reboundWork, nodeoperation.StackRunning, reboundWork.StackStatus.Selector, http.StatusOK)
	directory("create", nil)
	log(rebound, "fail", "unknown")

	unclaimed := click("200")
	identityRequest(t, h, http.MethodPut, memberPath+account.ID, portalInput{"role": "viewer"}, admin, 200, nil)
	claim(nodeoperation.StackStatusVersion, false)
	identityRequest(t, h, http.MethodPut, memberPath+account.ID, portalInput{"role": "operator"}, admin, 200, nil)
	directory("create", nil)
	log(unclaimed, "fail", "unknown")

	removed := click("200")
	removedWork := claim(nodeoperation.StackStatusVersion, true)
	post(stackPath+"/delStack", portalInput{"ids": []any{stack}}, "200")
	result(removedWork, nodeoperation.StackRunning, removedWork.StackStatus.Selector, http.StatusOK)
	if out := post(stackPath+"/queryStack", portalInput{"groupId": group, "stackId": stack}, "200"); len(out["data"].([]any)) != 0 {
		t.Fatalf("a late receipt restored a deleted stack: %v", out)
	}
	log(removed, "fail", "unknown")
}
