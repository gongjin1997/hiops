package app

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/delivery"
	"hiops/internal/httpx"
	nodesalt "hiops/internal/node/salt"
	"hiops/internal/store"
)

func TestFoundationSaltSendfileAdmissionPostgres(t *testing.T) {
	const mainApp = "foundation-app"
	server, handler := projectionServer(t, Options{
		LegacyAppID: mainApp,
		Delivery:    delivery.Options{CredentialKey: strings.Repeat("38", 32)},
	})
	db := server.DB
	admin := loginProjectionUser(t, handler, "admin")
	approver := loginProjectionUser(t, handler, grantProjectionUser(t, handler, admin, "main", "foundation-approver", "admin").Username)
	operator := loginProjectionUser(t, handler, grantProjectionUser(t, handler, admin, "main", "foundation-operator", "operator").Username)
	child := createProjectionEnvironment(t, handler, admin, "Foundation 另一环境")
	sibling, err := server.legacyEnvironment(t.Context(), child)
	if err != nil {
		t.Fatal(err)
	}
	const route = httpx.LegacyPrefix + "/foundation/api/basicom/sendfile/start"
	const destination = "/opt/hiops/files/foundation/runtime.json"
	const prefix = httpx.LegacyPrefix + "/foundation/api"
	contents := []byte("{\"fixedConfig\":true}\n")
	actualSHA := releaseHash(contents)
	control := func(db *sql.DB, query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	call := func(cookie *http.Cookie, method, path, environment string, input any, want int) *httptest.ResponseRecorder {
		t.Helper()
		payload, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(method, path, bytes.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-HiOPS-Environment", environment)
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s in %s: got HTTP %d, want %d: %s", method, path, environment, w.Code, want, w.Body)
		}
		return w
	}
	decode := func(w *httptest.ResponseRecorder) portalInput {
		t.Helper()
		var out portalInput
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	upload := func(environment string, n int) (id, key string) {
		t.Helper()
		var data bytes.Buffer
		form := multipart.NewWriter(&data)
		part, err := form.CreateFormFile("file", strconv.FormatInt(1730000000000+int64(n), 10)+"runtime.json")
		if err == nil {
			_, err = part.Write(contents)
		}
		if err != nil {
			t.Fatal(err)
		}
		if err = form.Close(); err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", prefix+"/file/upLoadFileToS3", &data)
		r.AddCookie(admin)
		r.Header.Set("X-HiOPS-Environment", environment)
		r.Header.Set("Content-Type", form.FormDataContentType())
		r.Header.Set("originname", "runtime.json")
		r.Header.Set("version", "foundation-fixture")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		result := decode(w)
		if w.Code != 200 || result["code"] != "200" {
			t.Fatalf("upload HTTP %d: %s", w.Code, w.Body)
		}
		file := result["data"].(map[string]any)
		return file["id"].(string), "/" + file["fileUrl"].(string)
	}
	file, object := upload("main", 1)
	otherFile, _ := upload(child, 2)

	type registeredHost struct {
		host           basicServer
		asset, binding string
		master         int64
	}
	registerMaster := func(environment string) int64 {
		t.Helper()
		out := decode(call(admin, "POST", nodesalt.MasterConfigPath+"/saveSaltMaster", environment,
			portalInput{"masterApi": "https://127.0.0.1:1", "masterIp": "127.0.0.1", "username": "fixture", "password": "local-only-fixture"}, 200))
		if out["status"] != "0000" {
			t.Fatal(out)
		}
		return int64(out["data"].(map[string]any)["id"].(float64))
	}
	register := func(environment string, master int64, host basicServer) registeredHost {
		t.Helper()
		out := decode(call(admin, "POST", httpx.LegacyPrefix+"/cmdb/api/host/report", environment, portalInput{
			"host_name": host.HostName, "host_innerip": host.Address, "pip": strconv.FormatInt(master, 10),
		}, 200))
		if out["status"] != float64(200) {
			t.Fatal(out)
		}
		asset := out["data"].([]any)[0].(map[string]any)["id"].(string)
		reply := decode(call(admin, "PUT", nodesalt.SaltMinionBindingPath, environment,
			portalInput{"assetId": asset, "masterId": master, "minionId": host.HostName + "-minion", "expectedVersion": ""}, 200))
		if reply["status"] != "0000" {
			t.Fatal(reply)
		}
		return registeredHost{host, asset, reply["data"].(map[string]any)["bindingVersion"].(string), master}
	}
	rule := func(environment string, host registeredHost, source, destination, digest string) string {
		t.Helper()
		out := decode(call(admin, "PUT", nodesalt.SaltMinionFilesPath, environment, portalInput{
			"assetId": host.asset, "bindingVersion": host.binding, "source": source, "destination": destination, "sha256": digest, "expectedVersion": "",
		}, 200))
		if out["status"] != "0000" {
			t.Fatal(out)
		}
		return out["data"].(map[string]any)["ruleVersion"].(string)
	}
	mainMaster := registerMaster("main")
	salt := register("main", mainMaster, basicServer{HostName: "foundation-salt", Address: "192.0.2.241"})
	withoutRule := register("main", mainMaster, basicServer{HostName: "foundation-no-rule", Address: "192.0.2.242"})
	childMaster := registerMaster(child)
	foreign := register(child, childMaster, basicServer{HostName: "foundation-foreign", Address: "192.0.2.243"})
	otherOnly := register(child, childMaster, basicServer{HostName: "child-only-salt", Address: "192.0.2.247"})
	wrongSHA := register("main", mainMaster, basicServer{HostName: "foundation-wrong-digest", Address: "192.0.2.244"})
	conflict := register("main", mainMaster, basicServer{HostName: "foundation-conflict", Address: "192.0.2.245"})
	native := basicServer{HostName: "foundation-agent", Address: "192.0.2.246"}
	addNode := func(environment string, host basicServer) catalogNodeCredential {
		t.Helper()
		w := identityRequest(t, handler, "POST", testNativeAPI+"/environments/"+environment+"/nodes",
			portalInput{"name": host.HostName, "environment": "staging", "address": host.Address}, admin, 201, nil)
		var registered catalogNodeCredential
		if err := json.NewDecoder(w.Body).Decode(&registered); err != nil || registered.Token == "" {
			t.Fatalf("native fixture was not registered: %v", err)
		}
		return registered
	}
	node := addNode("main", native)
	rule("main", salt, "salt://file/z/runtime.json", destination, actualSHA)
	const selectedSource = "salt://file/a/a-different-name.yml"
	selectedRule := rule("main", salt, selectedSource, destination, actualSHA)
	rule(child, foreign, "salt://file/child/runtime.json", destination, actualSHA)
	rule(child, otherOnly, "salt://file/child/runtime.json", destination, actualSHA)
	rule("main", wrongSHA, "salt://file/wrong/runtime.json", destination, strings.Repeat("b", 64))
	rule("main", conflict, "salt://file/conflict/runtime.json", destination, actualSHA)
	addNode("main", basicServer{HostName: conflict.host.HostName, Address: "192.0.2.249"})
	// An identical native host in a different environment has no claim on the
	// child environment's Salt target.
	addNode("main", foreign.host)

	endpoint := testNativeAPI + "/environments/main/operation-risk"
	call(admin, "PUT", endpoint+"/policy/"+riskSendFile, "main", portalInput{"enabled": true}, 200)
	makeGrant := func(cookie *http.Cookie, reason string) (string, string, *http.Cookie) {
		t.Helper()
		input := riskOrderInput{Operation: riskSendFile, Resource: mainApp, RuleID: 2, Reason: reason}
		out := decode(call(cookie, "POST", endpoint, "main", input, 201))
		order := out["processNumber"].(string)
		call(approver, "POST", endpoint+"/"+order+"/decision", "main", riskDecision{Status: "approved", Reason: "reviewed fixture"}, 200)
		init := call(cookie, "POST", legacyRiskAPI+"/initialization", "main",
			portalInput{"data": portalInput{"attributes": portalInput{"invokingMethod": riskLegacyFileMethod, "objectList": []string{mainApp}, "projectId": mainApp}}}, 200)
		var method *http.Cookie
		for _, c := range init.Result().Cookies() {
			if c.Name == httpx.LegacyRiskAPICodeCookie {
				method = c
			}
		}
		if method == nil {
			t.Fatal("risk method cookie missing")
		}
		payload, err := json.Marshal(portalInput{"data": portalInput{"attributes": portalInput{
			"processNumber": order, "resourcesObjects": []string{mainApp}, "rulesId": "2",
		}}})
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", legacyRiskAPI+"/"+httpx.LegacyRiskCheckSegment, bytes.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-HiOPS-Environment", "main")
		r.AddCookie(cookie)
		r.AddCookie(method)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		token := w.Header().Get(httpx.LegacyRiskTokenHeader)
		if w.Code != 200 || token == "" || decode(w)["data"] != "Success" {
			t.Fatalf("risk credential not issued: %s", w.Body)
		}
		return order, token, method
	}
	order, grant, method := makeGrant(admin, "verify exact Foundation file scope")
	operatorOrder, operatorGrant, operatorMethod := makeGrant(operator, "operator without Salt permission")
	parallel, serial, backup := 0, 1, true
	base := basicJobInput{Name: "normal-distribution", Type: "file", Mode: &serial, Timeout: 300, ApplyType: 2, Reference: order,
		Parameters: basicParameters{Mode: "0640", Name: "runtime.json", Destination: destination, Replace: &backup, Source: "ManualUpload", Package: file}}
	request := func(cookie, method *http.Cookie, token, environment, route, key string, input basicJobInput) *httptest.ResponseRecorder {
		payload, _ := json.Marshal(input)
		r := httptest.NewRequest("POST", route, bytes.NewReader(payload))
		r.AddCookie(cookie)
		if method != nil {
			r.AddCookie(method)
			r.Header.Set("fourNum", input.Reference)
			r.Header.Set("fourNumType", "2")
			r.Header.Set(httpx.LegacyRiskTokenHeader, token)
		}
		r.Header.Set("Idempotency-Key", key)
		r.Header.Set("X-HiOPS-Environment", environment)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	checkRejected := func(label, wantMessage string, in basicJobInput) {
		t.Helper()
		w := request(admin, method, grant, "main", route, label, in)
		out := decode(w)
		if w.Code != 200 || out["code"] != "201" || out["message"] != wantMessage || out["data"] != nil {
			t.Fatalf("%s: HTTP %d %s", label, w.Code, w.Body)
		}
	}
	const notRegistered = "目标主机未唯一登记在当前环境"
	const noMatchingRule = "目标主机未批准该 Salt 文件路径与上传摘要"
	for _, fixture := range []struct {
		detail string
		host   basicServer
		msg    string
	}{
		{"unapproved-second-host", withoutRule.host, noMatchingRule},
		{"incorrect-upload-digest", wrongSHA.host, noMatchingRule},
		{"foreign-environment", otherOnly.host, notRegistered},
		{"native-identity-conflict", conflict.host, notRegistered},
		{"wrong-exact-address", basicServer{HostName: salt.host.HostName, Address: "192.0.2.248"}, notRegistered},
	} {
		in := base
		in.Servers = []basicServer{native, fixture.host}
		checkRejected(fixture.detail, fixture.msg, in)
	}
	in := base
	in.Servers = []basicServer{salt.host}
	in.Parameters.Destination = "/opt/hiops/files/foundation/other.json"
	checkRejected("unapproved-path", noMatchingRule, in)
	in.Parameters = base.Parameters
	in.Parameters.Package = otherFile
	checkRejected("foreign-upload-id", "当前环境没有登记该源文件", in)
	in.Parameters = base.Parameters
	in.Parameters.Mode = "0755"
	checkRejected("executing-bits", "Salt 配置文件的属主、组或读写权限无效", in)
	in.Parameters = base.Parameters
	in.AgentTag = 1
	checkRejected("old-special-agent-tag", notRegistered, in)
	in.AgentTag = 0
	control(db, `UPDATE `+store.LegacyTablePrefix+`transfer_file SET sha256=decode(repeat('a',64),'hex') WHERE appid=$1 AND pathname=$2`, mainApp, object)
	checkRejected("forged-upload-digest", "当前环境的源文件摘要与实际上传字节不符", in)
	control(db, `UPDATE `+store.LegacyTablePrefix+`transfer_file SET sha256=sha256(contents) WHERE appid=$1 AND pathname=$2`, mainApp, object)
	control(db, `WITH permission AS (
 INSERT INTO `+store.LegacyTablePrefix+`access_permissions(env,code,name,creator,updater) VALUES('main','fixture.salt','Fixture Salt','initial-admin','initial-admin') RETURNING id
 ) INSERT INTO `+store.LegacyTablePrefix+`access_rules(env,method,uri,perm_id,creator,updater) SELECT 'main','POST',$1,id,'initial-admin','initial-admin' FROM permission`, originalSaltAPI)
	in.Reference = operatorOrder
	w := request(operator, operatorMethod, operatorGrant, "main", route, "missing-salt-route", in)
	if w.Code != 403 || decode(w)["error"] != "当前账号没有此环境应用的 Salt 文件分发权限" {
		t.Fatalf("missing Salt route permission: HTTP %d %s", w.Code, w.Body)
	}

	var count int
	var consumed bool
	err = db.QueryRow(`SELECT (SELECT count(*) FROM ops_job_t) + (SELECT count(*) FROM `+store.LegacyTablePrefix+`basic_targets) +
 (SELECT count(*) FROM `+store.LegacyTablePrefix+`basic_salt_targets) + (SELECT count(*) FROM audit_env_events WHERE action='basicom.sendfile'),
 EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`operation_risk_orders WHERE id IN ($1,$2) AND consumed_at IS NOT NULL)`, order, operatorOrder).
		Scan(&count, &consumed)
	if err != nil || count != 0 || consumed {
		t.Fatalf("failed all-target admission left business records or consumed approval: %d %t %v", count, consumed, err)
	}

	in = base
	in.Servers = []basicServer{salt.host, native}
	var attempts [2]*httptest.ResponseRecorder
	var wg sync.WaitGroup
	for i := range attempts {
		wg.Go(func() { attempts[i] = request(admin, method, grant, "main", route, "serial-salt-first", in) })
	}
	wg.Wait()
	var job string
	for _, result := range attempts {
		value := decode(result)
		if result.Code != 200 || value["code"] != "200" {
			t.Fatalf("same-key concurrent submit: HTTP %d %s", result.Code, result.Body)
		}
		id := value["data"].(string)
		if id == "" || job != "" && id != job {
			t.Fatal("same-key concurrent submits did not reuse one job")
		}
		job = id
	}
	changed := in
	changed.Servers = []basicServer{native, salt.host}
	w = request(admin, method, grant, "main", route, "serial-salt-first", changed)
	if w.Code != 409 {
		t.Fatalf("same key accepted a different target order: HTTP %d %s", w.Code, w.Body)
	}
	var (
		saltTargetID, binding, source, pinnedRule, minion, phase, backupPath string
		app, asset, calculated, environment                                  string
		targetPath, attributesStep                                           string
		master, revision                                                     int64
		ordinal                                                              int
		started, noNativeIdentity                                            bool
	)
	err = db.QueryRow(`SELECT t.id,b.app_id,b.asset_id,b.grant_id::text,b.master_id,b.master_revision,b.minion_id,b.rule_version::text,
 b.source,b.destination,b.sha256,b.backup_path,b.phase,b.attributes_started,b.attributes_step,t.ordinal,t.environment,
 t.node_id IS NULL AND t.credential_hash IS NULL AND b.salt_job IS NULL AND b.claim_id IS NULL AND b.claim_until IS NULL
 AND b.effective_owner IS NULL AND b.effective_group IS NULL
 FROM `+store.LegacyTablePrefix+`basic_targets t JOIN `+store.LegacyTablePrefix+`basic_salt_targets b ON b.target=t.id WHERE t.job=$1 AND t.transport='salt'`, job).
		Scan(&saltTargetID, &app, &asset, &binding, &master, &revision, &minion, &pinnedRule, &source, &targetPath,
			&calculated, &backupPath, &phase, &started, &attributesStep, &ordinal, &environment, &noNativeIdentity)
	if err != nil || app != mainApp || asset != salt.asset || binding != salt.binding || master != salt.master || revision != 1 ||
		minion != salt.host.HostName+"-minion" || pinnedRule != selectedRule || source != selectedSource || targetPath != destination ||
		calculated != actualSHA || !nodesalt.ValidSaltFileBackup(destination, backupPath) || phase != "queued" ||
		started || attributesStep != "owner" || ordinal != 1 || environment != "main" || !noNativeIdentity {
		t.Fatalf("queued snapshot differs: target=%s app=%s asset=%s grant=%s master=%d revision=%d minion=%s rule=%s source=%s targetPath=%s digest=%s backup=%s phase=%s attributesStarted=%t step=%s ordinal=%d environment=%s noNativeIdentity=%t: %v",
			saltTargetID, app, asset, binding, master, revision, minion, pinnedRule, source, targetPath, calculated, backupPath, phase, started, attributesStep, ordinal, environment, noNativeIdentity, err)
	}
	err = db.QueryRow(`SELECT t.ordinal,t.environment FROM `+store.LegacyTablePrefix+`basic_targets t
 JOIN ops_task_t native ON native.id=t.task JOIN `+store.LegacyTablePrefix+`basic_targets salt ON salt.id=$2 AND salt.task=native.parent_oid
 WHERE t.job=$1 AND t.transport='agent' AND t.node_id=$3 AND t.credential_hash=$4`, job, saltTargetID, node.ID, tokenDigest(node.Token)).
		Scan(&ordinal, &environment)
	if err != nil || ordinal != 3 || environment != "staging" {
		t.Fatalf("native did not follow the Salt task in the original serial order: %d %q %v", ordinal, environment, err)
	}
	agentRequest := func(method, path string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, agentproto.OperationPrefix+path, nil)
		req.Header.Set("X-Node-ID", node.ID)
		req.Header.Set("Authorization", "Bearer "+node.Token)
		req.Header.Set("X-Lease-Token", strings.Repeat("f", 64))
		reply := httptest.NewRecorder()
		handler.ServeHTTP(reply, req)
		return reply
	}
	if got := agentRequest("POST", "claim"); got.Code != 200 || decode(got)["work"] != nil {
		t.Fatalf("native Agent bypassed the earlier Salt target: %s", got.Body)
	}
	if got := agentRequest("GET", saltTargetID+"/file"); got.Code != 404 {
		t.Fatalf("native Agent read a Salt target: HTTP %d %s", got.Code, got.Body)
	}
	if got := agentRequest("POST", saltTargetID+"/result"); got.Code != 404 {
		t.Fatalf("native Agent reported a Salt target: HTTP %d %s", got.Code, got.Body)
	}
	if err = db.QueryRow("SELECT consumed_at IS NOT NULL FROM "+store.LegacyTablePrefix+"operation_risk_orders WHERE id=$1", order).Scan(&consumed); err != nil || !consumed {
		t.Fatalf("accepted job did not consume the one approval: %v", err)
	}

	in = base
	in.Reference = "0"
	in.Parameters.Replace = new(bool)
	in.Parameters.Package = otherFile
	in.Mode = &parallel
	in.Servers = []basicServer{foreign.host}
	out := request(admin, nil, "", child, route, "child-only", in)
	if out.Code != 200 || decode(out)["code"] != "200" {
		t.Fatalf("authorized child request was not accepted: HTTP %d %s", out.Code, out.Body)
	}
	if err = sibling.db.QueryRow(`SELECT count(*) FROM `+store.LegacyTablePrefix+`basic_salt_targets WHERE app_id=$1 AND asset_id=$2 AND backup_path IS NULL`, child, foreign.asset).
		Scan(&count); err != nil || count != 1 {
		t.Fatalf("child target was not stored independently: %d %v", count, err)
	}

	call(admin, "PUT", endpoint+"/policy/"+riskSendFile, "main", portalInput{"enabled": false}, 200)
	in.Reference = "0"
	in.Parameters = base.Parameters
	in.Servers = []basicServer{native, salt.host}
	var parallelJobs [2]*httptest.ResponseRecorder
	for i := range parallelJobs {
		wg.Go(func() { parallelJobs[i] = request(admin, nil, "", "main", route, "parallel-"+strconv.Itoa(i), in) })
	}
	wg.Wait()
	for _, result := range parallelJobs {
		if result.Code != 200 || decode(result)["code"] != "200" {
			t.Fatalf("parallel mixed job not accepted: HTTP %d %s", result.Code, result.Body)
		}
	}
	err = db.QueryRow(`SELECT count(*) FROM `+store.LegacyTablePrefix+`basic_salt_targets b JOIN `+store.LegacyTablePrefix+`basic_targets t ON t.id=b.target
 JOIN `+store.LegacyTablePrefix+`basic_targets n ON n.job=t.job AND n.task=t.task AND n.ordinal=t.ordinal AND n.transport='agent'
 WHERE b.asset_id=$1 AND b.backup_path<>$2`, salt.asset, backupPath).Scan(&count)
	if err != nil || count != 2 {
		t.Fatalf("parallel targets did not share tasks or reserve distinct backup versions: %d %v", count, err)
	}
	control(db, "UPDATE "+store.LegacyTablePrefix+"master_configs SET revision=revision+1 WHERE id=$1", mainMaster)
	w = request(admin, nil, "", "main", route, "master-rotated", in)
	if w.Code != 200 || decode(w)["message"] != noMatchingRule {
		t.Fatalf("old rule survived a master revision change: HTTP %d %s", w.Code, w.Body)
	}
	// A plain legacy Go task with a mode outside the Salt-only subset continues
	// through the native route with agentTag 1.
	in.AgentTag = 1
	in.Servers = []basicServer{native}
	in.Parameters.Mode = "0755"
	if w := request(admin, nil, "", "main", route, "native-agent-tag", in); w.Code != 200 || decode(w)["code"] != "200" {
		t.Fatalf("original native task changed: HTTP %d %s", w.Code, w.Body)
	}
	in.AgentTag = 1
	in.Servers = []basicServer{salt.host}
	in.Parameters = basicParameters{Path: destination}
	if w := request(admin, nil, "", "main", prefix+"/basicom/pushfile/start", "native-only-collection", in); w.Code != 200 || decode(w)["message"] != notRegistered {
		t.Fatalf("agentTag=1 pushfile selected a Salt target: HTTP %d %s", w.Code, w.Body)
	}
	in.AgentTag = 0
	if w := request(admin, nil, "", "main", prefix+"/basicom/pushfile/start", "salt-collection-admitted", in); w.Code != 200 || decode(w)["code"] != "200" {
		t.Fatalf("agentTag=0 pushfile did not admit Salt target: HTTP %d %s", w.Code, w.Body)
	}
}

func TestFoundationSaltMigrationPreservesNativeRowsPostgres(t *testing.T) {
	db := environmentTestDB(t)
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword})
	if err != nil {
		t.Fatal(err)
	}
	defer closeProjectionScopes(s)
	_, err = db.Exec(`DROP TABLE ` + store.LegacyTablePrefix + `basic_salt_targets;
 ALTER TABLE ` + store.LegacyTablePrefix + `basic_targets DROP CONSTRAINT ` + store.LegacyTablePrefix + `basic_target_transport_identity, DROP COLUMN transport,
 ALTER COLUMN node_id SET NOT NULL, ALTER COLUMN credential_hash SET NOT NULL;
 DELETE FROM relay_schema_versions WHERE version IN (94, 112);
 CREATE TABLE sys_data_dictionary_t (
  dic_id integer GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
  dic_code varchar(512) NOT NULL UNIQUE, dic_name varchar(64) NOT NULL,
  dic_parent_code varchar(512) NOT NULL DEFAULT '0', dic_order_num integer,
  dic_desc varchar(2048), dic_ext_value1 varchar(512), dic_ext_value2 varchar(512),
  dic_ext_value3 varchar(512), dic_ext_value4 varchar(512), dic_remark varchar(512),
  last_updated_date timestamptz NOT NULL DEFAULT now(), last_updated_by text,
  created_by text, created_date timestamptz NOT NULL DEFAULT now()
 );
 INSERT INTO sys_data_dictionary_t(dic_code,dic_name,dic_parent_code,dic_order_num,dic_desc,dic_ext_value1,dic_ext_value2,dic_ext_value3,dic_ext_value4,dic_remark,created_by,last_updated_by)
  SELECT code,name,parent_code,order_num,description,ext_value1,ext_value2,ext_value3,ext_value4,remark,created_by,updated_by
  FROM config_dictionaries WHERE namespace='platform';
 DROP TABLE config_dictionaries;
 DELETE FROM sys_data_dictionary_t WHERE dic_parent_code='filePermission' AND dic_code IN ('0600','0644');
 UPDATE sys_data_dictionary_t SET dic_name='existing-mode-label',dic_order_num=65 WHERE dic_code='0640' AND dic_parent_code='filePermission';
 INSERT INTO ops_job_t(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,four_name,created_by,last_updated_by,created_date,last_updated_date)
 VALUES('historical-file','历史文件','main','file','running','{}',300,0,'0','initial-admin','initial-admin',clock_timestamp(),clock_timestamp());
 INSERT INTO ` + store.LegacyTablePrefix + `basic_jobs(job,kind,parameters,requester,fingerprint,deadline)
 VALUES('historical-file','sendfile','{}','initial-admin','v93',clock_timestamp()+interval '10 minutes');
 INSERT INTO ops_task_t(id,job_oid,task_type,status) VALUES('historical-task','historical-file','file','running');
 INSERT INTO ` + store.LegacyTablePrefix + `basic_targets(id,job,task,node_id,node_name,address,environment,credential_hash,ordinal,status,lease_hash,receipt)
 VALUES('historical-target','historical-file','historical-task','known-node','known-host','192.0.2.190','staging','known-hash',1,'running','old-lease','{"message":"keep"}');`)
	if err != nil {
		t.Fatal(err)
	}
	upgraded, err := New(t.Context(), db, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer closeProjectionScopes(upgraded)
	var preserved bool
	err = db.QueryRow(`SELECT EXISTS(SELECT 1 FROM ` + store.LegacyTablePrefix + `basic_targets WHERE id='historical-target'
 AND transport='agent' AND node_id='known-node' AND credential_hash='known-hash' AND lease_hash='old-lease'
 AND receipt='{"message":"keep"}' AND status='running') AND NOT EXISTS(SELECT 1 FROM ` + store.LegacyTablePrefix + `basic_salt_targets)`).Scan(&preserved)
	if err != nil || !preserved {
		t.Fatalf("v94 changed native identity or in-flight receipt: %t %v", preserved, err)
	}
	var modes bool
	err = db.QueryRow(`SELECT count(*)=3 AND bool_and(CASE code
 WHEN '0640' THEN name='existing-mode-label' AND order_num=65
 WHEN '0600' THEN name='-rw-------' WHEN '0644' THEN name='-rw-r--r--' END)
 FROM config_dictionaries WHERE namespace='platform' AND parent_code='filePermission' AND code IN ('0600','0640','0644')`).Scan(&modes)
	if err != nil || !modes {
		t.Fatalf("default plain file modes or site override missing after upgrade: %t %v", modes, err)
	}
}
