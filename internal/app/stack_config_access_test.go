package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/configcenter"

	delivwire "hiops/internal/delivery/wire"

	"hiops/internal/approval"
	"hiops/internal/delivery/engineering"
	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/ops"
	"hiops/internal/release"
)

func TestStackConfigRealPoliciesAndRiskPostgres(t *testing.T) {
	const env, app, host, address = "main", "main", "stack-access-fixture", "192.0.2.95"
	const dir, name = "/opt/hiops/files/access-fixture", "settings.yml"
	const selector = contract.StackPrefix + "/querAppConfig"
	const deploy = contract.StackStatusDeployPath
	const iac = contract.DeployPrefix + "/deployApp"
	const source = configcenter.ConfigPrefix + "queryAppConfig"
	const writeSource = configcenter.ConfigPrefix + "manAppConfig"
	const original = "fixture: owned-synthetic-content\n"

	ctx := t.Context()
	registered := contract.IACFileRegistry{}
	fixtureKey := strings.Repeat("71", 32)
	s, handler := projectionServer(t, Options{IACFileRules: registered, Delivery: delivwire.Options{CredentialKey: fixtureKey}})
	admin := loginProjectionUser(t, handler, "admin")
	operator := grantProjectionUser(t, handler, admin, env, "config-publication-fixture", "operator")
	owner := loginProjectionUser(t, handler, operator.Username)
	reader := grantProjectionUser(t, handler, admin, env, "config-reader-fixture", "admin")
	readerSession := loginProjectionUser(t, handler, reader.Username)
	root, owners, readers := []*http.Cookie{admin}, []*http.Cookie{owner}, []*http.Cookie{readerSession}
	call := func(method, route string, body any, cookies []*http.Cookie, headers map[string]string, status int) (*httptest.ResponseRecorder, httpx.PortalInput) {
		t.Helper()
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(method, route, bytes.NewReader(payload)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		for _, cookie := range cookies {
			req.AddCookie(cookie)
		}
		for name, value := range headers {
			req.Header.Set(name, value)
		}
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		var bodyOut httpx.PortalInput
		var responseError error
		if method != http.MethodHead {
			responseError = json.Unmarshal(res.Body.Bytes(), &bodyOut)
		}
		if res.Code != status || responseError != nil {
			t.Fatalf("%s %s gave HTTP %d, wanted %d (%v)", method, route, res.Code, status, responseError)
		}
		return res, bodyOut
	}
	ok := func(method, route string, body any, cookies []*http.Cookie) httpx.PortalInput {
		t.Helper()
		_, result := call(method, route, body, cookies, nil, 200)
		if result["code"] != "200" {
			t.Fatalf("%s %s rejected: %v", method, route, result["code"])
		}
		return result
	}
	policy := func(path string, body httpx.PortalInput) httpx.PortalInput {
		t.Helper()
		_, result := call(http.MethodPost, testSystemEnvironments+"/main/policies/"+path, body, root, nil, 200)
		if result["status"] != "0000" {
			t.Fatalf("system policy %s failed: %v", path, result["status"])
		}
		return result
	}
	envDB := mainEnvDB(t, s)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.DB.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	execEnv := func(q string, args ...any) {
		t.Helper()
		if _, err := envDB.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	selectEnv := func(id string) {
		t.Helper()
		call(http.MethodPost, testNativeAPI+"/session/environment", httpx.PortalInput{"environmentId": id}, root, nil, 200)
	}
	newConfig := func(group, value string) string {
		t.Helper()
		out := ok(http.MethodPost, writeSource, httpx.PortalInput{"groupName": group, "fileName": name, "currFileText": value}, root)
		return httpx.PortalText(out["data"].(map[string]any), "confId")
	}
	selectEnv(env)
	conf := newConfig("fixture-main", original)
	unregistered := newConfig("fixture-unregistered", "fixture: unregistered\n")
	other := createProjectionEnvironment(t, handler, admin, "Foreign Stack Source Fixture")
	selectEnv(other)
	foreign := newConfig("fixture-foreign", "fixture: foreign\n")
	selectEnv(env)
	const sameSchemaForeign = "foreign-app-fixture-config"
	foreignContents, err := keyring.SealCredential(fixtureKey, "config/"+sameSchemaForeign, "fixture: foreign-application\n")
	if err != nil {
		t.Fatal(err)
	}
	execEnv("INSERT INTO config_files(id,appid,group_name,file_name,current_version) VALUES($1,'another-application','fixture', $2,0)", sameSchemaForeign, name)
	execEnv("INSERT INTO config_file_revisions(file_id,revision,contents) VALUES($1,0,$2)", sameSchemaForeign, foreignContents)

	raw, err := json.Marshal([]contract.IACFileRule{
		{Environment: env, App: app, User: "fixture", Source: "stack-config", Reference: conf, Destination: dir + "/" + name, Mode: "0640"},
		{Environment: env, App: app, User: "fixture", Source: "stack-config", Reference: foreign, Destination: dir + "/" + name, Mode: "0640"},
		{Environment: env, App: app, User: "fixture", Source: "stack-config", Reference: sameSchemaForeign, Destination: dir + "/" + name, Mode: "0640"},
	})
	if err != nil {
		t.Fatal(err)
	}
	files, err := contract.ParseIACFileRegistry(string(raw))
	if err != nil {
		t.Fatal(err)
	}
	for id, rule := range files {
		registered[id] = rule
	}

	type grant struct{ id any }
	operatorRole := policy("rolesmanager", httpx.PortalInput{"roleCode": "fixture.stack.config.write", "roleName": "Fixture publication"})["id"]
	readerRole := policy("rolesmanager", httpx.PortalInput{"roleCode": "fixture.stack.config.read", "roleName": "Fixture source read"})["id"]
	perms := map[string]grant{}
	for _, route := range []struct{ key, method, path string }{
		{"stack", http.MethodPost, deploy}, {"iac", http.MethodPost, iac}, {"source", http.MethodGet, source},
	} {
		id := policy("permmanager", httpx.PortalInput{"permCode": "fixture.stack.config." + route.key, "permName": "Fixture " + route.key})["id"]
		policy("authManager/add", httpx.PortalInput{"uriPattern": route.path, "method": route.method, "permId": id})
		perms[route.key] = grant{id}
	}
	assign := func(role any, keys ...string) {
		t.Helper()
		entries := make([]httpx.PortalInput, 0, len(keys))
		for _, key := range keys {
			entries = append(entries, httpx.PortalInput{"permId": perms[key].id})
		}
		policy("rolepermmanager/updatePermListForRole", httpx.PortalInput{"id": role, "rolePermList": entries})
	}
	policy("userrolemanager", httpx.PortalInput{"roleId": operatorRole, "userId": operator.ID})
	policy("userrolemanager", httpx.PortalInput{"roleId": readerRole, "userId": reader.ID})
	assign(operatorRole, "stack", "iac", "source")
	assign(readerRole, "source")

	inspectSelector := func(cookies []*http.Cookie, filter httpx.PortalInput, n, expectedContent int) {
		t.Helper()
		result := ok(http.MethodPost, selector, filter, cookies)
		page := result["data"].(map[string]any)
		rows, found := page["list"].([]any)
		if !found || len(rows) != n {
			t.Fatalf("incorrect local selection size: %d", len(rows))
		}
		contentCount := 0
		for _, item := range rows {
			row := item.(map[string]any)
			if row["confId"] == foreign || row["appId"] != app || row["fileName"] == nil || row["currVersion"] == nil {
				t.Fatal("selector lost its metadata or exposed another application")
			}
			if _, has := row["currFileText"]; has {
				contentCount++
			}
			for _, item := range row["files"].([]any) {
				if _, has := item.(map[string]any)["fileText"]; has {
					t.Fatal("selector exposed a historical file body")
				}
			}
		}
		if contentCount != expectedContent {
			t.Fatalf("selector exposed %d contents, expected %d", contentCount, expectedContent)
		}
	}
	inspectSelector(owners, httpx.PortalInput{}, 2, 0)
	inspectSelector(owners, httpx.PortalInput{"groupName": "fixture-main"}, 1, 0)
	inspectSelector(owners, httpx.PortalInput{"confId": foreign}, 0, 0)
	inspectSelector(owners, httpx.PortalInput{"confId": sameSchemaForeign}, 0, 0)
	_, deniedSource := call(http.MethodGet, source+"?confId="+conf, nil, owners, nil, 403)
	if strings.Contains(engineering.Marshal(deniedSource), "owned-synthetic-content") {
		t.Fatal("operator read the configuration body by way of system API")
	}
	inspectSelector(readers, httpx.PortalInput{}, 2, 2)
	if result := ok(http.MethodGet, source+"?confId="+conf, nil, readers); !strings.Contains(engineering.Marshal(result), "owned-synthetic-content") {
		t.Fatal("authorized environment administrator did not receive the current configuration")
	}
	call(http.MethodHead, source+"?confId="+conf, nil, readers, nil, 200)
	assign(readerRole)
	inspectSelector(readers, httpx.PortalInput{"groupName": "fixture-main"}, 1, 0)
	_, deniedSource = call(http.MethodGet, source+"?confId="+conf, nil, readers, nil, 403)
	if strings.Contains(engineering.Marshal(deniedSource), "owned-synthetic-content") {
		t.Fatal("revoked environment administrator could still see the configuration body")
	}
	call(http.MethodHead, source+"?confId="+conf, nil, readers, nil, 403)

	exec("INSERT INTO node_agents(id,project_id,name,environment,address,token_hash,last_seen) VALUES($1,$2,$3,'staging',$4,$5,clock_timestamp())", "test-config-node", env, host, address, release.ReleaseHash([]byte("private-local-fixture-node-token")))
	model := ok(http.MethodPost, contract.Prefix+"/save", httpx.PortalInput{"amName": "Fixture config publication", "amVersion": "1",
		"amType": "app", "share": "N", "steps": []httpx.PortalInput{{"stepType": "startStep", "stepName": "Start"}}}, owners)["data"]
	group := ok(http.MethodPost, contract.StackPrefix+"/addGroup", httpx.PortalInput{"groupName": "StackAccessFixture",
		"appModelId": model, "appStackId": []any{}}, owners)["data"].(map[string]any)["groupId"]
	member := func(conf string, port int) string {
		t.Helper()
		return httpx.PortalText(ok(http.MethodPost, contract.StackPrefix+"/addStack", httpx.PortalInput{"hostName": host, "hostIp": address,
			"port": port, "groupId": group, "processRule": "fixture", "runUser": "fixture", "workPath": dir, "logPath": dir,
			"command": []httpx.PortalInput{{"name": "Publish fixture", "type": "config", "script": conf + " " + name}},
		}, owners), "data")
	}
	target, duplicate := member(conf, 18881), member(conf, 18882)
	unknown, outside := member(unregistered, 18883), member(foreign, 18884)
	outsideApp := member(sameSchemaForeign, 18885)
	submit := func(id string, cookies []*http.Cookie, headers map[string]string, status int, code string) httpx.PortalInput {
		t.Helper()
		_, result := call(http.MethodPost, deploy, httpx.PortalInput{"stackId": id, "exceType": "Publish fixture", "pluginType": "go"}, cookies, headers, status)
		if code != "" && result["code"] != code || status == 200 && code != "200" && result["jobId"] != nil {
			t.Fatalf("stack admission returned unexpected status or job: %v", result["code"])
		}
		return result
	}
	assertJobs := func(n int) {
		t.Helper()
		var queue, work, logs int
		if err := envDB.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM ops_basic_jobs WHERE starts_with(fingerprint,$1)),
 (SELECT count(*) FROM deploy_stack_config_works),
 (SELECT count(*) FROM deploy_stack_logs WHERE family='dp_stack_log_t')`, ops.StackConfigFileFingerprintPrefix).Scan(&queue, &work, &logs); err != nil ||
			queue != n || work != n || logs != n {
			t.Fatalf("unexpected jobs/pending/logs after operation: %d/%d/%d %v", queue, work, logs, err)
		}
	}

	assign(operatorRole, "iac")
	submit(target, owners, nil, 403, "")
	assign(operatorRole, "stack")
	submit(target, owners, nil, 200, "201")
	assign(operatorRole, "stack", "iac")
	submit(unknown, owners, nil, 200, "201")
	submit(outside, owners, nil, 200, "201")
	submit(outsideApp, owners, nil, 200, "201")
	assertJobs(0)

	const riskAPI = httpx.LegacyPrefix + "/api/v1/projects/main/operation-risk"
	call(http.MethodPut, riskAPI+"/policy/"+approval.RiskSendFile, httpx.PortalInput{"enabled": true}, root, nil, 200)
	submit(target, owners, nil, 200, "201")
	_, order := call(http.MethodPost, riskAPI, approval.RiskOrderInput{Operation: approval.RiskSendFile, Resource: app, RuleID: 2,
		Reason: "Fixture positive approval"}, owners, nil, 201)
	number := httpx.PortalText(order, "processNumber")
	call(http.MethodPost, riskAPI+"/"+number+"/decision", approval.RiskDecision{Status: "approved", Reason: "Independent review"}, root, nil, 200)
	wire := func(body httpx.PortalInput) httpx.PortalInput {
		return httpx.PortalInput{"data": httpx.PortalInput{"attributes": body}}
	}
	init, _ := call(http.MethodPost, approval.LegacyRiskAPI+"/initialization", wire(httpx.PortalInput{"invokingMethod": approval.RiskLegacyFileMethod,
		"objectList": []string{app}, "projectId": app}), owners, nil, 200)
	var methodCookie *http.Cookie
	for _, cookie := range init.Result().Cookies() {
		if cookie.Name == httpx.LegacyRiskAPICodeCookie {
			methodCookie = cookie
		}
	}
	if number == "" || methodCookie == nil {
		t.Fatal("legacy risk approval could not be initialized for the fixture")
	}
	authenticated := append(owners, methodCookie)
	validation, approved := call(http.MethodPost, approval.LegacyRiskAPI+"/"+httpx.LegacyRiskCheckSegment, wire(httpx.PortalInput{
		"processNumber": number, "resourcesObjects": []string{app}, "rulesId": "2",
	}), authenticated, nil, 200)
	token := validation.Header().Get(httpx.LegacyRiskTokenHeader)
	if approved["data"] != "Success" || token == "" {
		t.Fatal("originating session did not obtain the approved risk permit")
	}
	headers := map[string]string{"fourNum": number, "fourNumType": "2", httpx.LegacyRiskTokenHeader: token}
	submit(target, []*http.Cookie{loginProjectionUser(t, handler, operator.Username), methodCookie}, headers, 200, "201")
	submit(target, []*http.Cookie{admin, methodCookie}, headers, 200, "201")
	assertJobs(0)
	assertConsumed := func(expected bool) {
		t.Helper()
		var used bool
		if err := s.DB.QueryRowContext(ctx, "SELECT consumed_at IS NOT NULL FROM approval_risk_orders WHERE id=$1", number).Scan(&used); err != nil || used != expected {
			t.Fatalf("unexpected one-time permit state: %t %v", used, err)
		}
	}
	// Fail after consuming the request grant and inserting its native queue,
	// but before persisting the private work row. All changes must roll back.
	execEnv(`CREATE FUNCTION fixture_reject_stack_work() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'fixture work row rejection'; END $$;
 CREATE TRIGGER fixture_reject_stack_work BEFORE INSERT ON deploy_stack_config_works FOR EACH ROW EXECUTE FUNCTION fixture_reject_stack_work()`)
	submit(target, authenticated, headers, 200, "201")
	assertJobs(0)
	assertConsumed(false)
	execEnv("DROP TRIGGER fixture_reject_stack_work ON deploy_stack_config_works")
	id := httpx.PortalText(submit(target, authenticated, headers, 200, "200"), "jobId")
	if id == "" {
		t.Fatal("original approved request did not return a stack log identifier")
	}
	assertJobs(1)
	assertConsumed(true)
	// Another ready stack cannot reuse it. It has no pending job to mask this.
	submit(duplicate, authenticated, headers, 200, "201")
	assertJobs(1)
}
