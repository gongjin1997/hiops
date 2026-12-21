package app

import (
	"context"
	"hiops/internal/software"
	delivery "hiops/internal/testkit/trackone"
	"net/http"
	"os"
	"strings"
	"testing"

	auditpkg "hiops/internal/audit"
	"hiops/internal/configcenter"
	"hiops/internal/delivery/parameter"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/ops"
)

func TestSystemDataDictionaryAndOperationHistory(t *testing.T) {
	db := environmentTestDB(t)
	srv, err := New(context.Background(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeProjectionScopes(srv) })
	handler := historicalHandler(t, srv, nil)
	admin := identityRequest(t, handler, "POST", testNativeAPI+"/login", map[string]string{"username": "admin", "password": testEnvironmentPassword}, nil, 200, nil).Result().Cookies()[0]
	call := func(method, path string, body any, cookie *http.Cookie, status int) map[string]any {
		t.Helper()
		var result map[string]any
		identityRequest(t, handler, method, path, body, cookie, status, &result)
		return result
	}
	const dict = configcenter.DictionaryPath
	const logs = auditpkg.OperationLogPath
	add := func(code, parent string) map[string]any {
		t.Helper()
		return call("POST", dict, map[string]any{"dicCode": code, "dicName": code, "dicParentCode": parent, "dicExtValue1": "v", "createdBy": "client"}, admin, 200)
	}
	if seed := call("GET", dict+"?pageNum=1&pageSize=2&dicParentCode=taskStatus", nil, admin, 200); seed["total"] != float64(9) || len(seed["list"].([]any)) != 2 {
		t.Fatal(seed)
	}
	create := add("test_root", "0")["data"].(map[string]any)
	if create["createdBy"] != "initial-admin" {
		t.Fatal(create)
	}
	if add("test_root", "0")["status"] != "1001" || add("bad_parent", "missing")["status"] != "1001" {
		t.Fatal("an invalid dictionary entry was saved")
	}
	child := add("test_child", "test_root")["data"].(map[string]any)
	add("test_leaf", "test_child")
	modified := call("PUT", dict, map[string]any{"dicId": child["dicId"], "dicCode": "forged", "dicName": "新子类", "dicParentCode": "0", "dicExtValue1": "  edited "}, admin, 200)["data"].(map[string]any)
	if modified["dicCode"] != "test_child" || modified["dicParentCode"] != "test_root" || modified["dicExtValue1"] != "edited" {
		t.Fatal(modified)
	}
	page := call("GET", dict+"?pageNum=1&pageSize=9&keyword=test_(root%7Cleaf)", nil, admin, 200)
	if page["total"] != float64(2) {
		t.Fatal(page)
	}
	env := call("POST", testSystemEnvironments, map[string]string{"name": "独立字典", "class": "development"}, admin, 201)
	defer func() { _ = srv.scopes[env["id"].(string)].db.Close() }()
	call("POST", testNativeAPI+"/session/environment", map[string]any{"environmentId": env["id"]}, admin, 200)
	lookup := dict + "?pageNum=1&pageSize=10&dicCode=test_root"
	if result := call("GET", lookup, nil, admin, 200); result["total"] != float64(0) {
		t.Fatal(result)
	}
	if seed := call("GET", dict+"?pageNum=1&pageSize=10&dicParentCode=taskStatus", nil, admin, 200); seed["total"] != float64(9) {
		t.Fatal(seed)
	}
	if add("test_root", "0")["status"] != "0000" {
		t.Fatal("independent environment dictionary")
	}
	call("POST", testNativeAPI+"/session/environment", map[string]string{"environmentId": "main"}, admin, 200)
	if call("DELETE", dict, map[string]any{"id": create["dicId"]}, admin, 200)["status"] != "0000" {
		t.Fatal("delete root")
	}
	page = call("GET", dict+"?pageNum=1&pageSize=10&keyword=test_", nil, admin, 200)
	if page["total"] != float64(0) {
		t.Fatal("orphan dictionary children", page)
	}
	if _, err = db.Exec(`SELECT hiops_ensure_audit_month_partition('audit_platform_logs', '2020-01-02T12:00:00Z'::timestamptz);
INSERT INTO audit_platform_logs(id,occurred_at,actor_id,actor_name,action,resource_type,resource_id,source_ip,detail)
 VALUES(777,'2020-01-02T12:00:00Z','initial-admin','admin','oplog.原安装操作','oplog','导出','127.0.0.1','{"method":"导出","params":"工程编号"}')`); err != nil {
		t.Fatal(err)
	}
	old := call("GET", logs+"?operation=原安装操作&startTime=2020-01-01&endTime=2020-01-03", nil, admin, 200)
	if old["total"] != float64(1) || old["list"].([]any)[0].(map[string]any)["id"] != float64(1554) {
		t.Fatal(old)
	}
	history := call("GET", logs+"?operation=system.dictionary.POST&pageNum=2&pageSize=3", nil, admin, 200)
	if history["total"] != float64(4) || len(history["list"].([]any)) != 1 {
		t.Fatal(history)
	}
	projects := call("GET", logs+"?operation=system.dictionary.POST&pageNum=3&pageSize=3", nil, admin, 200)
	if projects["total"] != float64(4) || len(projects["list"].([]any)) != 0 {
		t.Fatal(projects)
	}
	call("GET", logs, nil, nil, 401)
	setTestPlatformAdmin(t, db, "initial-admin", false)
	setTestEnvRole(t, db, "main", "initial-admin", "viewer")
	call("GET", lookup, nil, admin, 200)
	call("POST", dict, map[string]any{}, admin, 403)
	call("GET", logs, nil, admin, 403)
}

func TestEnvironmentParametersSnapshotAndPermissions(t *testing.T) {
	db := environmentTestDB(t)
	srv, err := New(context.Background(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL"), Delivery: wire.Options{CredentialKey: strings.Repeat("12", 32)}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeProjectionScopes(srv) })
	envDB := mainEnvDB(t, srv)
	h := historicalHandler(t, srv, nil)
	admin := identityRequest(t, h, "POST", testNativeAPI+"/login", map[string]string{"username": "admin", "password": testEnvironmentPassword}, nil, 200, nil).Result().Cookies()[0]
	hit := func(verb, path string, body any, status int) map[string]any {
		t.Helper()
		var out map[string]any
		identityRequest(t, h, verb, path, body, admin, status, &out)
		return out
	}
	const param = parameter.GlobalParameterPath
	if hit("GET", param, nil, 200)["code"] == "200" {
		t.Fatal("missing application filter")
	}
	// K02: foreign appid not belonging to the active environment or ALL must be rejected with 422.
	hit("PUT", param, map[string]any{"key": "env.orphan", "appid": "foreign-svc", "value": "x"}, 422)
	entry := map[string]any{"key": "env.port", "appid": "main", "value": "8080", "description": "端口"}
	if hit("PUT", param, entry, 200)["code"] != "200" {
		t.Fatal("save")
	}
	secret := map[string]any{"key": "env.token", "appid": "main", "encrypt": true, "value": "synthetic-parameter-secret"}
	if hit("PUT", param, secret, 200)["code"] != "200" {
		t.Fatal("encrypt")
	}
	values := hit("GET", param+"?extAppids=ALL", nil, 200)["data"].([]any)
	if len(values) != 2 {
		t.Fatal(values)
	}
	if hit("GET", param+"?extAppids=main&key=env.token", nil, 200)["data"].([]any)[0].(map[string]any)["value"] != "********" {
		t.Fatal("unmasked read")
	}
	create := hit("POST", wire.Prefix, map[string]string{"name": "参数验收", "type": "deploy", "version": "1.0"}, 200)
	if create["code"] != "200" {
		t.Fatal(create)
	}
	if _, err = envDB.Exec("INSERT INTO delivery_services(id,service_name,template_match,app_id,deploy_type,test_type) VALUES('param-template','服务','service','main','iac','0')"); err != nil {
		t.Fatal(err)
	}
	step := map[string]any{"templateList": []map[string]string{{"id": "install", "name": "服务", "appid": "main", "deployType": "iac", "serviceName": "服务", "mapping": "service"}}}
	hit("POST", wire.Prefix+"/progress/preparation", map[string]any{"id": create["data"], "stage": "9", "stageStatus": "ok", "stageProperties": step}, 200)
	if prepared := hit("POST", delivery.ServicePrefix+"/init?projectId="+create["data"].(string), nil, 200); prepared["code"] != "200" {
		t.Fatal(prepared)
	}
	var count int
	if err = envDB.QueryRow(`SELECT count(*) FROM delivery_parameter_versions WHERE version_tag='project' AND parameter_type='global' AND batch_id=$1 AND key_name='env.token' AND encrypt_tag='1' AND key_value LIKE '`+httpx.LegacySecretPrefix+`%'`, create["data"]).Scan(&count); err != nil || count != 1 {
		t.Fatal("frozen encrypted snapshot", count, err)
	}
	secret["value"] = "********"
	hit("PUT", param, secret, 200)
	if v := hit("GET", param+"?extAppids=main&key=env.token&decrypt=true", nil, 200)["data"].([]any)[0].(map[string]any)["value"]; v != "synthetic-parameter-secret" {
		t.Fatal("decrypt after masked edit")
	}
	setTestPlatformAdmin(t, db, "initial-admin", false)
	setTestEnvRole(t, db, "main", "initial-admin", "viewer")
	hit("GET", param+"?extAppids=main&decrypt=true", nil, 403)
	hit("PUT", param, entry, 403)
	setTestPlatformAdmin(t, db, "initial-admin", true)
	setTestEnvRole(t, db, "main", "initial-admin", "admin")
	if hit("DELETE", param, secret, 200)["code"] != "200" {
		t.Fatal("delete")
	}
	if len(hit("GET", param+"?extAppids=svc&key=env.token", nil, 200)["data"].([]any)) != 0 {
		t.Fatal("still current")
	}
	if err = envDB.QueryRow(`SELECT count(*) FROM delivery_parameter_versions WHERE version_tag='project' AND batch_id=$1 AND key_name='env.token'`, create["data"]).Scan(&count); err != nil || count != 1 {
		t.Fatal("removed fixed history", err)
	}
}

func TestBasicScriptLibraryAndJobLogs(t *testing.T) {
	db := environmentTestDB(t)
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeProjectionScopes(s) })
	envDB := mainEnvDB(t, s)
	h := historicalHandler(t, s, nil)
	actor := identityRequest(t, h, "POST", testNativeAPI+"/login", map[string]string{"username": "admin", "password": testEnvironmentPassword}, nil, 200, nil).Result().Cookies()[0]
	call := func(method, path string, body any) map[string]any {
		t.Helper()
		var out map[string]any
		identityRequest(t, h, method, path, body, actor, 200, &out)
		return out
	}
	const prefix = ops.BasicPrefix
	ok := func(v map[string]any) any {
		t.Helper()
		if v["code"] != "200" {
			t.Fatal(v)
		}
		return v["data"]
	}
	if v := ok(call("POST", prefix+"/job/getProdConfig", nil)).([]any); len(v) != 0 {
		t.Fatalf("retired product catalog should be empty, got %d rows", len(v))
	}
	if v := ok(call("POST", httpx.LegacyPrefix+"/foundation/api/file/getFileTypes", nil)).([]any); len(v) != 1 {
		t.Fatal(v)
	}
	entry := map[string]any{"scriptName": "只读状态", "content": "printf ready", "grade": "ordinary", "type": "shell", "parameterList": []map[string]string{{"key": "service", "value": "api"}}}
	id := ok(call("POST", prefix+"/script", entry)).(string)
	if call("POST", prefix+"/script", entry)["code"] == "200" {
		t.Fatal("duplicate script")
	}
	entry["id"] = id
	entry["content"] = "printf updated"
	ok(call("PUT", prefix+"/script", entry))
	read := ok(call("GET", prefix+"/script?pageNum=1&pageSize=10&scriptName=状态", nil)).(map[string]any)
	first := read["list"].([]any)[0].(map[string]any)
	if read["total"] != float64(1) || first["content"] != "printf updated" || first["appid"] != "main" || !strings.Contains(first["parameters"].(string), "service") {
		t.Fatal(read)
	}
	if call("DELETE", prefix+"/script", []string{id, "missing"})["code"] == "200" {
		t.Fatal("partial delete accepted")
	}
	ok(call("DELETE", prefix+"/script", []string{id}))
	if data := ok(call("GET", prefix+"/script?pageNum=1&pageSize=10", nil)).(map[string]any); data["total"] != float64(0) {
		t.Fatal(data)
	}
	_, err = envDB.Exec(`INSERT INTO ops_jobs(job_oid,appid,job_name,status,timeout,apply_type) VALUES('j','main','交付','fail',20,0),('other','foreign','其他','running',20,0);
 INSERT INTO ops_job_logs(id,job_oid,running_log) VALUES ('log','j','["开始"]');
 INSERT INTO ops_tasks(id,job_oid,status,task_type,order_by_task) VALUES('task','j','running','deploy',2),('start','j','succeeded','start',1);
 INSERT INTO ops_task_hosts(task_oid,host_name) VALUES('task','node-1');
 INSERT INTO ops_task_logs(task_oid,status,executed_result) VALUES('task','running','["回执"]')`)
	if err != nil {
		t.Fatal(err)
	}
	details := ok(call("GET", prefix+"/job/log?jobOid=j", nil)).(map[string]any)
	tasks := details["taskList"].([]any)
	if len(tasks) != 1 || details["runningLog"].([]any)[0] != "开始" {
		t.Fatal(details)
	}
	step := tasks[0].(map[string]any)
	log := step["taskLogList"].([]any)[0].(map[string]any)
	if step["status"] != "fail" || log["status"] != "fail" || step["taskHostList"].([]any)[0].(map[string]any)["hostName"] != "node-1" || log["executedResult"].([]any)[0] != "回执" {
		t.Fatal(step)
	}
	if call("GET", prefix+"/job/log?jobOid=other", nil)["code"] == "200" {
		t.Fatal("foreign job leaked")
	}
	setTestPlatformAdmin(t, db, "initial-admin", false)
	setTestEnvRole(t, db, "main", "initial-admin", "viewer")
	identityRequest(t, h, "POST", prefix+"/script", entry, actor, 403, nil)
}

func TestSoftwareArchitectureAndReleaseRank(t *testing.T) {
	db := environmentTestDB(t)
	srv, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeProjectionScopes(srv) })
	h := historicalHandler(t, srv, nil)
	cookie := identityRequest(t, h, "POST", testNativeAPI+"/login", map[string]string{"username": "admin", "password": testEnvironmentPassword}, nil, 200, nil).Result().Cookies()[0]
	req := func(method, path string, body any, status int) map[string]any {
		t.Helper()
		var out map[string]any
		identityRequest(t, h, method, path, body, cookie, status, &out)
		return out
	}
	// application_architecture_t and ops_softversion_release_operarecord_t were dropped in P4-12;
	// softwareVersionView/top now returns an empty list while preserving role authorization.
	var legacyExists bool
	if err = mainEnvDB(t, srv).QueryRow(`SELECT to_regclass('application_architecture_t') IS NOT NULL OR to_regclass('ops_softversion_release_operarecord_t') IS NOT NULL`).Scan(&legacyExists); err != nil || legacyExists {
		t.Fatalf("expected retired software tables to be dropped, exists=%v err=%v", legacyExists, err)
	}
	rank := req("GET", software.SoftwareRankPath+"?top=1&nameCn=业务", nil, 200)["data"].([]any)
	if len(rank) != 0 {
		t.Fatal(rank)
	}
	// External microservice registry routes (applicationInfo/*) are removed in P3-08.
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/foundation/api/applicationInfo/queryMicroServices", map[string]string{"appid": "app-a"}, cookie, 404, nil)
	setTestPlatformAdmin(t, db, "initial-admin", false)
	setTestEnvRole(t, db, "main", "initial-admin", "viewer")
	req("GET", software.SoftwareRankPath, nil, 403)
}

func TestReleasedSoftwareFileRepository(t *testing.T) {
	db := environmentTestDB(t)
	var removals int
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL"), Software: software.Options{AllowManualUpload: true, DeleteObject: func(ctx context.Context, app, key string) error {
		if app != "main" || key != "main/ops/one.tgz" {
			t.Errorf("unexpected delete: %s", key)
		}
		removals++
		return nil
	}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeProjectionScopes(s) })
	envDB := mainEnvDB(t, s)
	h := historicalHandler(t, s, nil)
	cookie := identityRequest(t, h, "POST", testNativeAPI+"/login", map[string]string{"username": "admin", "password": testEnvironmentPassword}, nil, 200, nil).Result().Cookies()[0]
	hit := func(method, path string, in any, status int) map[string]any {
		t.Helper()
		var out map[string]any
		identityRequest(t, h, method, path, in, cookie, status, &out)
		return out
	}
	if _, err = envDB.Exec(`INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,filename,storage_location,size_bytes,file_type,source,metadata,created_at) VALUES
 ('x','main','main','repository','应用甲','应用甲','main/ops/one.tgz',2048,'archive','ops','{}'::jsonb,now()),
 ('y','main','main','repository','应用乙','应用乙','main/ops/used.tgz',120,'archive','ops','{"externalRefs":["version"]}'::jsonb,now()),
 ('z','other','other','repository','其他应用','其他应用','other/ops/other.tgz',1,'archive','ops','{}'::jsonb,now())`); err != nil {
		t.Fatal(err)
	}
	const base = software.RepositoryPrefix
	res := hit("GET", base+"/packages?fileName=应用甲&pageNum=1&pageSize=2", nil, 200)
	if res["code"] != "200" {
		t.Fatal(res)
	}
	data := res["data"].(map[string]any)
	if data["total"] != float64(1) || data["list"].([]any)[0].(map[string]any)["fileSize"] != "2.00(KB)" {
		t.Fatal(data)
	}
	items := []map[string]string{{"fileName": "应用甲", "id": "x", "fileUrl": "main/ops/one.tgz"}, {"fileName": "应用乙", "id": "y", "fileUrl": "main/ops/used.tgz"}, {"fileName": "其他应用", "id": "z", "fileUrl": "other/ops/other.tgz"}}
	del := hit("DELETE", base+"/delete", map[string]any{"data": items}, 200)
	if len(del["failRecords"].([]any)) != 2 || removals != 1 {
		t.Fatal(del)
	}
	var preserved int64
	if e := envDB.QueryRow("SELECT count(*) FROM software_artifacts WHERE id IN ('y','z')").Scan(&preserved); e != nil || preserved != 2 {
		t.Fatal(e, preserved)
	}
}
