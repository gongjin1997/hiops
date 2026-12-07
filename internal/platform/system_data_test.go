package platform

import (
	"context"
	"encoding/json"
	"liveops/internal/legacydelivery"
	"liveops/internal/legacysoftware"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"liveops/internal/legacysystem"
)

func TestSystemDataDictionaryAndOperationHistory(t *testing.T) {
	db := environmentTestDB(t)
	srv, err := New(context.Background(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("LIVEOPS_TEST_DATABASE_URL")})
	if err != nil {
		t.Fatal(err)
	}
	handler := srv.Handler(nil)
	admin := identityRequest(t, handler, "POST", testNativeAPI+"/login", map[string]string{"username": "admin", "password": testEnvironmentPassword}, nil, 200, nil).Result().Cookies()[0]
	call := func(method, path string, body any, cookie *http.Cookie, status int) map[string]any {
		t.Helper()
		var result map[string]any
		identityRequest(t, handler, method, path, body, cookie, status, &result)
		return result
	}
	const dict = legacysystem.DictionaryPath
	const logs = legacysystem.OperationLogPath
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
	if _, err = db.Exec(`INSERT INTO sys_operationlog_t(id,operation,method,params,ip,created_date) VALUES(777,'原安装操作','导出','工程编号','127.0.0.1','2020-01-02T12:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	old := call("GET", logs+"?operation=原安装操作&startTime=2020-01-01&endTime=2020-01-03", nil, admin, 200)
	if old["total"] != float64(1) || old["list"].([]any)[0].(map[string]any)["id"] != float64(777) {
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
	if _, err = db.Exec("UPDATE users SET is_admin=false WHERE id='initial-admin'; UPDATE memberships SET role='viewer' WHERE user_id='initial-admin'"); err != nil {
		t.Fatal(err)
	}
	call("GET", lookup, nil, admin, 200)
	call("POST", dict, map[string]any{}, admin, 403)
	call("GET", logs, nil, admin, 403)
}

func TestEnvironmentParametersSnapshotAndPermissions(t *testing.T) {
	db := environmentTestDB(t)
	srv, err := New(context.Background(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("LIVEOPS_TEST_DATABASE_URL"), Delivery: legacydelivery.Options{CredentialKey: strings.Repeat("12", 32)}})
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler(nil)
	admin := identityRequest(t, h, "POST", testNativeAPI+"/login", map[string]string{"username": "admin", "password": testEnvironmentPassword}, nil, 200, nil).Result().Cookies()[0]
	hit := func(verb, path string, body any, status int) map[string]any {
		t.Helper()
		var out map[string]any
		identityRequest(t, h, verb, path, body, admin, status, &out)
		return out
	}
	const param = legacydelivery.GlobalParameterPath
	if hit("GET", param, nil, 200)["code"] == "200" {
		t.Fatal("missing application filter")
	}
	entry := map[string]any{"key": "env.port", "appid": "svc", "value": "8080", "description": "端口"}
	if hit("PUT", param, entry, 200)["code"] != "200" {
		t.Fatal("save")
	}
	secret := map[string]any{"key": "env.token", "appid": "svc", "encrypt": true, "value": "synthetic-parameter-secret"}
	if hit("PUT", param, secret, 200)["code"] != "200" {
		t.Fatal("encrypt")
	}
	values := hit("GET", param+"?extAppids=ALL", nil, 200)["data"].([]any)
	if len(values) != 2 {
		t.Fatal(values)
	}
	if hit("GET", param+"?extAppids=svc&key=env.token", nil, 200)["data"].([]any)[0].(map[string]any)["value"] != "********" {
		t.Fatal("unmasked read")
	}
	create := hit("POST", legacydelivery.Prefix, map[string]string{"name": "参数验收", "type": "deploy", "version": "1.0"}, 200)
	if create["code"] != "200" {
		t.Fatal(create)
	}
	if _, err = db.Exec("INSERT INTO legacy_deploy_service_list(id,service_name,template_match,app_id,deploy_type,test_type) VALUES('param-template','服务','service','svc','iac','0')"); err != nil {
		t.Fatal(err)
	}
	step := map[string]any{"templateList": []map[string]string{{"id": "install", "name": "服务", "appid": "svc", "deployType": "iac", "serviceName": "服务", "mapping": "service"}}}
	hit("POST", legacydelivery.Prefix+"/progress/preparation", map[string]any{"id": create["data"], "stage": "9", "stageStatus": "ok", "stageProperties": step}, 200)
	if prepared := hit("POST", legacydelivery.ServicePrefix+"/init?projectId="+create["data"].(string), nil, 200); prepared["code"] != "200" {
		t.Fatal(prepared)
	}
	var count int
	if err = db.QueryRow(`SELECT count(*) FROM legacy_deploy_parameter_version WHERE version_tag='project' AND parameter_type='global' AND batch_id=$1 AND key_name='env.token' AND encrypt_tag='1' AND key_value LIKE 'liveops:v1:%'`, create["data"]).Scan(&count); err != nil || count != 1 {
		t.Fatal("frozen encrypted snapshot", count, err)
	}
	secret["value"] = "********"
	hit("PUT", param, secret, 200)
	if v := hit("GET", param+"?extAppids=svc&key=env.token&decrypt=true", nil, 200)["data"].([]any)[0].(map[string]any)["value"]; v != "synthetic-parameter-secret" {
		t.Fatal("decrypt after masked edit")
	}
	if _, err = db.Exec("UPDATE memberships SET role='viewer' WHERE project_id='main' AND user_id='initial-admin'"); err != nil {
		t.Fatal(err)
	}
	hit("GET", param+"?extAppids=svc&decrypt=true", nil, 403)
	hit("PUT", param, entry, 403)
	if _, err = db.Exec("UPDATE memberships SET role='admin' WHERE project_id='main' AND user_id='initial-admin'"); err != nil {
		t.Fatal(err)
	}
	if hit("DELETE", param, secret, 200)["code"] != "200" {
		t.Fatal("delete")
	}
	if len(hit("GET", param+"?extAppids=svc&key=env.token", nil, 200)["data"].([]any)) != 0 {
		t.Fatal("still current")
	}
	if err = db.QueryRow(`SELECT count(*) FROM legacy_deploy_parameter_version WHERE version_tag='project' AND batch_id=$1 AND key_name='env.token'`, create["data"]).Scan(&count); err != nil || count != 1 {
		t.Fatal("removed fixed history", err)
	}
}

func TestBasicScriptLibraryAndJobLogs(t *testing.T) {
	db := environmentTestDB(t)
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)
	actor := identityRequest(t, h, "POST", testNativeAPI+"/login", map[string]string{"username": "admin", "password": testEnvironmentPassword}, nil, 200, nil).Result().Cookies()[0]
	call := func(method, path string, body any) map[string]any {
		t.Helper()
		var out map[string]any
		identityRequest(t, h, method, path, body, actor, 200, &out)
		return out
	}
	const prefix = legacysystem.BasicPrefix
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
	if v := ok(call("POST", "/liveops/foundation/api/file/getFileTypes", nil)).([]any); len(v) != 1 {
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
	_, err = db.Exec(`INSERT INTO ops_job_t(job_oid,appid,job_name,status,timeout,apply_type) VALUES('j','main','交付','fail',20,0),('other','foreign','其他','running',20,0);
 INSERT INTO ops_job_log_t(id,job_oid,running_log) VALUES ('log','j','["开始"]');
 INSERT INTO ops_task_t(id,job_oid,status,task_type,order_by_task) VALUES('task','j','running','deploy',2),('start','j','succeeded','start',1);
 INSERT INTO ops_task_host_t(task_oid,host_name) VALUES('task','node-1');
 INSERT INTO ops_task_log_t(task_oid,status,executed_result) VALUES('task','running','["回执"]')`)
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
	if _, err = db.Exec("UPDATE memberships SET role='viewer' WHERE project_id='main' AND user_id='initial-admin'"); err != nil {
		t.Fatal(err)
	}
	identityRequest(t, h, "POST", prefix+"/script", entry, actor, 403, nil)
}

func TestSoftwareArchitectureAndExternalRegistry(t *testing.T) {
	db := environmentTestDB(t)
	var tokenCalls, listCalls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			if r.Method != "POST" {
				t.Errorf("unexpected token method %s", r.Method)
			}
			var doc map[string]any
			if err := json.NewDecoder(r.Body).Decode(&doc); err != nil {
				t.Error(err)
				return
			}
			data := doc["data"].(map[string]any)
			attrs := data["attributes"].(map[string]any)
			if data["type"] != "JWT-Token" || attrs["method"] != "CREATE" || attrs["account"] != "local" || attrs["secret"] != "test-secret" {
				t.Error("token body")
			}
			tokenCalls.Add(1)
			json.NewEncoder(w).Encode(map[string]any{"access_token": "fixture-authorization"})
		case "/apps/app-a/services":
			if r.Header.Get("Authorization") != "fixture-authorization" || r.URL.Query().Get("page") != "2" || r.URL.Query().Get("size") != "3" {
				t.Error("registry request")
			}
			listCalls.Add(1)
			json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"rows": []string{"网关"}, "total": 4}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer provider.Close()
	opts := Options{AdminPassword: testEnvironmentPassword, Software: legacysoftware.Options{Registry: legacysoftware.MicroserviceRegistry{URL: provider.URL + "/apps/{appid}/services", TokenURL: provider.URL + "/token", Account: "local", Secret: "test-secret"}}}
	srv, err := New(t.Context(), db, opts)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler(nil)
	cookie := identityRequest(t, h, "POST", testNativeAPI+"/login", map[string]string{"username": "admin", "password": testEnvironmentPassword}, nil, 200, nil).Result().Cookies()[0]
	req := func(method, path string, body any, status int) map[string]any {
		t.Helper()
		var out map[string]any
		identityRequest(t, h, method, path, body, cookie, status, &out)
		return out
	}
	_, err = db.Exec(`INSERT INTO application_architecture_t(name_cn,prod_name_cn,sub_prod_name_cn,app_name_cn,appid) VALUES('业务','运维','研发','服务甲','app-a'),('业务','运维','研发','服务乙','app-b');
 INSERT INTO ops_softversion_release_operarecord_t(id,appid,status_update_time) VALUES('op1','app-a',now()),('op2','app-a',now()),('op3','app-b',now())`)
	if err != nil {
		t.Fatal(err)
	}
	const app = legacysoftware.ApplicationPrefix
	roots := req("POST", app+"/query", map[string]string{}, 200)["data"].([]any)
	if len(roots) != 1 || roots[0].(map[string]any)["name_cn"] != "业务" {
		t.Fatal(roots)
	}
	products := req("POST", app+"/query", map[string]string{"name_cn": "业务"}, 200)["data"].([]any)
	if len(products) != 1 || products[0].(map[string]any)["prod_name_cn"] != "运维" {
		t.Fatal(products)
	}
	if dest := req("POST", app+"/getAppTreePath", map[string]string{"appid": "app-a"}, 200)["data"].(map[string]any); dest["app_name_cn"] != "服务甲" {
		t.Fatal(dest)
	}
	tree := req("GET", app+"/getMenuTree?nameCn=业务", nil, 200)["data"].([]any)[0].(map[string]any)
	for i := 0; i < 2; i++ {
		tree = tree["trees"].([]any)[0].(map[string]any)
	}
	if len(tree["trees"].([]any)) != 2 {
		t.Fatal(tree)
	}
	rank := req("GET", legacysoftware.SoftwareRankPath+"?top=1&nameCn=业务", nil, 200)["data"].([]any)
	if len(rank) != 1 || rank[0].(map[string]any)["versionCount"] != "2" {
		t.Fatal(rank)
	}
	info := req("POST", app+"/queryMicroServices", map[string]any{"appid": "app-a", "page": 2, "size": 3}, 200)
	if info["data"].(map[string]any)["total"] != float64(4) || tokenCalls.Load() != 1 || listCalls.Load() != 1 {
		t.Fatal(info)
	}
	if req("POST", app+"/queryMicroServices", map[string]string{"appid": "unknown"}, 200)["code"] == "200" || tokenCalls.Load() != 1 {
		t.Fatal("unregistered external lookup")
	}
	// A local installation reads real microservice names already in the version catalog.
	srv.options.Software.Registry = legacysoftware.MicroserviceRegistry{}
	h = srv.Handler(nil)
	_, err = db.Exec("INSERT INTO ops_soft_version_manager_t(id,appid,micro_service) VALUES('v1','app-a','service-1'),('v2','app-a','service-1'),('v3','app-b','service-2')")
	if err != nil {
		t.Fatal(err)
	}
	page := req("POST", app+"/queryMicroServices", map[string]string{"appid": "app-a"}, 200)["data"].(map[string]any)
	if page["total"] != float64(1) {
		t.Fatal(page)
	}
	if _, err = db.Exec("UPDATE memberships SET role='viewer' WHERE project_id='main' AND user_id='initial-admin'"); err != nil {
		t.Fatal(err)
	}
	req("GET", legacysoftware.SoftwareRankPath, nil, 403)
	req("POST", app+"/getAppTreePath", map[string]string{"appid": "app-b"}, 200)
}

func TestReleasedSoftwareFileRepository(t *testing.T) {
	db := environmentTestDB(t)
	var removals int
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, Software: legacysoftware.Options{AllowManualUpload: true, DeleteObject: func(ctx context.Context, app, key string) error {
		if app != "main" || key != "main/ops/one.tgz" {
			t.Errorf("unexpected delete: %s", key)
		}
		removals++
		return nil
	}}})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)
	cookie := identityRequest(t, h, "POST", testNativeAPI+"/login", map[string]string{"username": "admin", "password": testEnvironmentPassword}, nil, 200, nil).Result().Cookies()[0]
	hit := func(method, path string, in any, status int) map[string]any {
		t.Helper()
		var out map[string]any
		identityRequest(t, h, method, path, in, cookie, status, &out)
		return out
	}
	if _, err = db.Exec(`INSERT INTO ops_file_t(id,file_name,file_url,appid,file_size,type,source,created_date) VALUES
 ('x','应用甲','main/ops/one.tgz','main','2048','archive','ops',now()),('y','应用乙','main/ops/used.tgz','main','120','archive','ops',now()),('z','其他应用','other/ops/other.tgz','other','1','archive','ops',now());
 INSERT INTO ops_softversion_package_relations_t(id,file_id,external_id,type) VALUES('r','y','version','software')`); err != nil {
		t.Fatal(err)
	}
	const base = legacysoftware.RepositoryPrefix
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
	if e := db.QueryRow("SELECT count(*) FROM ops_file_t WHERE id IN ('y','z')").Scan(&preserved); e != nil || preserved != 2 {
		t.Fatal(e, preserved)
	}
}
