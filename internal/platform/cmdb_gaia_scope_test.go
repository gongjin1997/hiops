package platform

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"liveops/internal/gaiaprovider"
	"liveops/internal/legacycmdb"
)

func TestCMDBGaiaUsesExactEnvironmentAndPreservesLocalHierarchy(t *testing.T) {
	db := environmentTestDB(t)
	opts := Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("LIVEOPS_TEST_DATABASE_URL")}
	root, err := New(t.Context(), db, opts)
	if err != nil {
		t.Fatal(err)
	}
	h := root.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	create := func(name string) string {
		t.Helper()
		var env systemEnvironmentView
		identityRequest(t, h, http.MethodPost, testSystemEnvironments,
			portalInput{"name": name, "class": "staging"}, admin, 201, &env)
		return env.ID
	}
	bound := create("有独立主机读取连接")
	unbound := create("使用本地资产主数据")
	type counters struct{ host, history, dialing atomic.Int32 }
	var installedCalls, boundCalls counters
	mock := func(label, app string, count *counters) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body portalInput
			if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&body) != nil {
				t.Error("unexpected fixture method or body")
				w.WriteHeader(400)
				return
			}
			switch r.URL.Path {
			case "/read-host":
				count.host.Add(1)
				name := portalText(body, "hostname")
				if !strings.HasPrefix(name, label+"-") || len(body) != 1 || r.Header.Get("appid") != app ||
					r.Header.Get("userid") != "initial-admin" || r.Header.Get("appKey") != label+"-app-fixture" ||
					r.Header.Get("X-HW-ID") != label+"-hw-fixture" || r.Header.Get("X-HW-APPKEY") != label+"-hw-key-fixture" {
					t.Error("fixture received a host or credential outside its environment")
					w.WriteHeader(400)
					return
				}
				json.NewEncoder(w).Encode(portalInput{"code": "200", "data": portalInput{"data": []portalInput{{
					"hostname": name, "enterprise_id": "test-tenant", "region_code": "test-region", "security_area": "test-zone",
				}}}})
			case "/old-job":
				count.history.Add(1)
				if portalText(body, "jobId") != label+"-job" || r.Header.Get("Ops-Appid") != app ||
					r.Header.Get("appid") != label+"-history-fixture" || r.Header.Get("appKey") != label+"-model-fixture" {
					t.Error("fixture received a historical lookup outside its environment")
					w.WriteHeader(400)
					return
				}
				json.NewEncoder(w).Encode(portalInput{"code": "200", "data": []portalInput{{"jobId": label + "-job", "status": "success"}}})
			case "/report/stored":
				count.dialing.Add(1)
				json.NewEncoder(w).Encode(portalInput{"code": "200", "data": portalInput{"id": "stored", "state": "1", "totalNum": 1, "totalSuccessNum": 1}})
			default:
				w.WriteHeader(404)
			}
		}))
	}
	installedServer := mock("installed", "main", &installedCalls)
	defer installedServer.Close()
	boundServer := mock("isolated", bound, &boundCalls)
	defer boundServer.Close()
	hostReader := func(server *httptest.Server, label string) gaiaprovider.HostReader {
		return gaiaprovider.HostReader{URL: server.URL + "/read-host", AppKey: label + "-app-fixture", HWID: label + "-hw-fixture", HWKey: label + "-hw-key-fixture"}
	}
	installedReader := hostReader(installedServer, "installed")
	opts.CMDB = legacycmdb.Options{HostIntelligence: installedReader.Lookup, DisableInstancePermissions: true}
	registry, err := json.Marshal(map[string]gaiaprovider.HostReader{bound: hostReader(boundServer, "isolated")})
	if err != nil {
		t.Fatal(err)
	}
	opts.CMDBGaiaProviders, err = gaiaprovider.DecodeHostEnvironments(string(registry))
	if err != nil {
		t.Fatal(err)
	}
	history := func(server *httptest.Server, label string) EngineeringHistoryConfig {
		return EngineeringHistoryConfig{Endpoint: server.URL + "/old-job", AppID: label + "-history-fixture",
			UserID: label + "-user-fixture", ModelKey: label + "-model-fixture", GroupKey: label + "-group-fixture"}
	}
	opts.EngineeringHistory = map[string]EngineeringHistoryConfig{"main": history(installedServer, "installed"), bound: history(boundServer, "isolated")}
	opts.Dialing = gaiaprovider.Reports{DetailURL: installedServer.URL + "/report/{reportId}"}
	root, err = New(t.Context(), db, opts)
	if err != nil {
		t.Fatal(err)
	}
	h = root.Handler(nil)
	var baseSchema string
	if err := db.QueryRow("SELECT current_schema()").Scan(&baseSchema); err != nil {
		t.Fatal(err)
	}
	scopeDB := func(id string) *sql.DB {
		t.Helper()
		scope, err := root.legacyEnvironment(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, err := db.Exec("DROP SCHEMA " + environmentNamespace(baseSchema, id) + " CASCADE")
			if err != nil {
				t.Error(err)
			}
		})
		t.Cleanup(func() { scope.db.Close() })
		return scope.db
	}
	boundDB, unboundDB := scopeDB(bound), scopeDB(unbound)
	selected := func(id string) {
		t.Helper()
		identityRequest(t, h, http.MethodPost, testNativeAPI+"/session/environment", portalInput{"environmentId": id}, admin, 200, nil)
	}
	exec := func(db *sql.DB, q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	seed := func(db *sql.DB, app, label string) {
		t.Helper()
		exec(db, `INSERT INTO legacy_cmdb_documents(kind,id,payload) VALUES
		 ('cmdb_m_tenant_t','test-tenant',jsonb_build_object('id','test-tenant','appid',$1::text,'inst_id','test-tenant')),
		 ('cmdb_m_region_t','test-region',jsonb_build_object('id','test-region','appid',$1::text,'inst_id','test-region','belong','test-tenant')),
		 ('cmdb_m_security_area_t','test-zone',jsonb_build_object('id','test-zone','appid',$1::text,'inst_id','test-zone','belong','test-region','obj_name',$2::text)),
		 ('cmdb_host_t','manual-host',jsonb_build_object('id','manual-host','appid',$1::text,'host_name',$3::text,'host_innerip','192.0.2.34',
		  'enterprise_id','test-tenant','region_code','test-region','security_area','test-zone'))`, app, label+" zone", label+"-manual")
		exec(db, "INSERT INTO legacy_deploy_project(id,name,version,type) VALUES('history','回执对账','1','upgrade')")
		exec(db, `INSERT INTO legacy_deploy_service_log(id,project_id,app_id,service_id,deploy_type,deploy_level,batch_id,stage,status,callback_parameter,deploy_result,start_result)
		 VALUES('history-job','history',$1::text,'m','appDeploy','M1',1,'deploy','run',
		  jsonb_build_object('appid',$1::text,'templateType','model','jobId',$2::text)::text,'{"status":"run"}','{}'),
		 ('history-start','history',$1::text,'s','appDeploy','M1',1,'start','run','{}','{}','{"config":{"testType":"GAIA","appId":"main"},"call":{"beginTime":1},"result":{"jobId":"stored"}}')`,
			app, label+"-job")
	}
	seed(db, "main", "installed")
	seed(boundDB, bound, "isolated")
	seed(unboundDB, unbound, "local")

	var example struct{ Status int }
	runHosts := func(label string, fixtureDB *sql.DB, cookie *http.Cookie) {
		t.Helper()
		call := func(path string, body any) {
			t.Helper()
			req := identityRequest(t, h, http.MethodPost, legacycmdb.Prefix+path, body, cookie, 200, &example)
			if example.Status != 200 {
				t.Fatalf("%s %s business response: %s", label, path, req.Body.String())
			}
		}
		report := portalInput{"host_name": label + "-report", "host_innerip": "192.0.2.35"}
		sourced := portalInput{"host_name": label + "-push", "host_innerip": "192.0.2.36"}
		call("/host/report", []portalInput{report})
		call("/migrationhost/push", portalInput{"data": []portalInput{sourced}})
		call("/migrationhost/regionSync", []string{label + "-manual", label + "-manual", "unknown-host"})
		var group string
		err := fixtureDB.QueryRow("SELECT payload->>'group_name' FROM legacy_cmdb_documents WHERE kind='cmdb_host_t' AND id='manual-host'").Scan(&group)
		if err != nil || group != label+" zone" {
			t.Fatalf("local hierarchy failed for %s: %v", label, err)
		}
		var names int
		err = fixtureDB.QueryRow("SELECT count(*) FROM legacy_cmdb_documents WHERE kind='cmdb_host_t' AND payload->>'host_name' IN ($1,$2)", label+"-report", label+"-push").Scan(&names)
		if err != nil || names != 2 {
			t.Fatalf("host registration failed for %s: %v", label, err)
		}
	}
	checkHistory := func(id, want string) {
		t.Helper()
		var out portalInput
		identityRequest(t, h, http.MethodPost, engineeringServiceAPI+"/goon?id="+id, nil, admin, 200, &out)
		if out["code"] != "200" {
			t.Fatalf("unexpected historical response: %v", out)
		}
		if id == "history-start" {
			if portalText(mapField(mapField(out, "data"), "result"), "jobId") != "stored" {
				t.Fatalf("stored report receipt changed: %v", out)
			}
			return
		}
		if status := portalText(mapField(out, "data"), "status"); status != want {
			t.Fatalf("historical status %q, want %q: %v", status, want, out)
		}
	}
	runHosts("installed", db, admin)
	checkHistory("history-job", "success")
	viewer := grantProjectionUser(t, h, admin, "main", "gaia-read-only", "viewer")
	viewerSession := loginProjectionUser(t, h, viewer.Username)
	identityRequest(t, h, http.MethodPost, legacycmdb.Prefix+"/migrationhost/regionSync", []string{"installed-manual"}, viewerSession, 403, nil)
	selected(bound)
	runHosts("isolated", boundDB, admin)
	checkHistory("history-job", "success")
	checkHistory("history-start", "run")
	selected(unbound)
	runHosts("local", unboundDB, admin)
	checkHistory("history-job", "run")
	checkHistory("history-start", "run")
	var startState string
	for _, database := range []*sql.DB{boundDB, unboundDB} {
		if err := database.QueryRow("SELECT status FROM legacy_deploy_service_log WHERE id='history-start'").Scan(&startState); err != nil || startState != "run" {
			t.Fatalf("unexpected stored historical startup state: %q (%v)", startState, err)
		}
	}
	if installedCalls.host.Load() != 3 || boundCalls.host.Load() != 3 ||
		installedCalls.history.Load() != 1 || boundCalls.history.Load() != 1 ||
		installedCalls.dialing.Load() != 0 || boundCalls.dialing.Load() != 0 {
		t.Fatalf("unexpected provider counts: installed %d/%d/%d, bound %d/%d/%d",
			installedCalls.host.Load(), installedCalls.history.Load(), installedCalls.dialing.Load(),
			boundCalls.host.Load(), boundCalls.history.Load(), boundCalls.dialing.Load())
	}
	// An exact binding for the installed environment has priority over the
	// backwards-compatible single connection.
	rootCalls := installedCalls.host.Load()
	preferredCalls := boundCalls.host.Load()
	opts.CMDB.HostIntelligence = hostReader(boundServer, "isolated").Lookup
	opts.CMDBGaiaProviders["main"] = installedReader
	root, err = New(t.Context(), db, opts)
	if err != nil {
		t.Fatal(err)
	}
	h = root.Handler(nil)
	selected("main")
	identityRequest(t, h, http.MethodPost, legacycmdb.Prefix+"/migrationhost/regionSync", []string{"installed-manual"}, admin, 200, &example)
	if example.Status != 200 || installedCalls.host.Load() != rootCalls+1 || boundCalls.host.Load() != preferredCalls {
		t.Fatal("installed environment did not use its explicit binding")
	}
}
