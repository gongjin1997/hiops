package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"liveops/internal/iacprovider"
)

func TestIaCReadContractsNativeAndProvider(t *testing.T) {
	db := environmentTestDB(t)
	var calls atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		q := r.URL.Query()
		if r.Header.Get("Authorization") != "Bearer fixture-provider" || q.Get("appid") != "test-app" || q.Get("TENANTSPACEID") != "tenant-test" || r.Method != "GET" {
			http.Error(w, "invalid", 401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		var data any
		switch r.URL.Path {
		case "/engine/rest/v2/template/detail":
			if q.Get("id") != "remote" || q.Get("versionid") != "remote1.2" {
				http.Error(w, "invalid id", 400)
				return
			}
			data = portalInput{"content": portalInput{"metadata": portalInput{"name": "remote-app"}}}
		case "/engine/rest/v2/template/version/list":
			data = []portalInput{{"id": q.Get("id"), "version": "1.2"}}
		case "/engine/rest/v1/stack/list":
			data = []portalInput{{"name": "not-a-match", "id": "ignored"}, {"name": "Remote", "id": "actual"}}
		case "/engine/rest/v1/stack/eaas/info":
			if q.Get("id") != "actual" || q.Get("detail") != "true" {
				http.Error(w, "wrong stack", 400)
				return
			}
			data = portalInput{"content": portalInput{"inputs": portalInput{"replicas": portalInput{"value": 5}, "password": portalInput{"sensitive": true, "value": "private-input"}}}}
		case "/engine/rest/console/v1/stack/progress":
			data = portalInput{"totalNum": 3, "SUCCESS": 2}
		case "/engine/rest/console/v1/stack/subtasks":
			if q.Get("pageNum") != "2" || q.Get("pageSize") != "1" || q.Get("status") != "SUCCESS" {
				http.Error(w, "wrong page", 400)
				return
			}
			data = []portalInput{{"name": "third", "status": "SUCCESS"}}
		default:
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(portalInput{"data": data, "code": "200"})
	}))
	defer provider.Close()
	client, e := iacprovider.New(provider.URL+"/engine", "fixture-provider")
	if e != nil {
		t.Fatal(e)
	}
	s, e := New(context.Background(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("LIVEOPS_TEST_DATABASE_URL"), IaCProvider: client.WithScope("test-app", "tenant-test")})
	if e != nil {
		t.Fatal(e)
	}
	h := s.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	user := grantProjectionUser(t, h, admin, "main", "iac-reader", "viewer")
	viewer := loginProjectionUser(t, h, user.Username)
	get := func(path string, who *http.Cookie, success bool) portalInput {
		t.Helper()
		var out portalInput
		identityRequest(t, h, "GET", iacReadPrefix+path, nil, who, 200, &out)
		if (out["code"] == "200") != success {
			t.Fatalf("%s: %v", path, out)
		}
		return out
	}
	get("/template/detail?id=remote&version=1.2", viewer, true)
	if q := get("/template/version?id=remote", viewer, true); len(q["data"].([]any)) != 1 {
		t.Fatal(q)
	}
	if q := get("/stack/parameter?name=remote", viewer, true); strings.Contains(fmt.Sprint(q), "private-input") || !strings.Contains(fmt.Sprint(q), "replicas") {
		t.Fatal("sensitive inputs or stack matching")
	}
	if q := get("/stack/parameter?name=remote", admin, true); !strings.Contains(fmt.Sprint(q), "private-input") {
		t.Fatal("administrator parameter visibility")
	}
	if q := get("/progress/subtasks?id=rmt&pageNum=2&pageSize=1&status=SUCCESS", viewer, true); q["data"].(map[string]any)["summary"].(map[string]any)["totalNum"] != float64(3) {
		t.Fatal(q)
	}
	get("/progress/subtasks?id=rmt&pageNum=1&pageSize=0", viewer, false)
	before := calls.Load()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Exec(sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO config_model(id,name,version,source,app_id) VALUES('in','local-app','2','IaC','main');
 INSERT INTO config_model_detail(id,detail) VALUES('in','metadata: {name: live}');
 INSERT INTO config_model_history(id,model_id,name,version,source,detail,app_id) VALUES('hist','in','local-app','1','iac','{"metadata":{"name":"history"}}','main')`)
	if q := get("/template/version?id=in", viewer, true); len(q["data"].([]any)) != 2 {
		t.Fatal(q)
	}
	if q := get("/template/detail?id=in&version=1", viewer, true); !strings.Contains(fmt.Sprint(q), "history") {
		t.Fatal(q)
	}
	if q := get("/template/detail?id=in&version=2", viewer, true); !strings.Contains(fmt.Sprint(q), "live") {
		t.Fatal(q)
	}
	exec(`INSERT INTO nodes(id,project_id,name,environment,address,token_hash) VALUES('node','main','local-node','staging','fixture','id-mode');
 INSERT INTO config_sets(id,project_id,name,environment,current_version) VALUES('key','main','settings','staging',1);
 INSERT INTO config_versions(id,project_id,config_id,name,version,content,environment) VALUES('config','main','key','settings',1,'{"inputs":{"replicas":{"value":1}}}','staging');`)
	blob := []byte("release-fixture")
	exec(`INSERT INTO artifacts(id,project_id,name,version,filename,sha256,body) VALUES('artifact','main','payload','1','payload',$1,$2)`, releaseHash(blob), blob)
	in := releaseInput{Name: "local-stack", Application: "demo", Environment: "staging", ArtifactID: "artifact", ConfigVersionID: "config", NodeIDs: []string{"node"}}
	release, _, e := s.createReleaseTransaction(context.Background(), "main", "initial-admin", "iac-test", "1", in)
	if e != nil {
		t.Fatal(e)
	}
	if q := get("/progress/subtasks?id="+release+"&pageNum=1&pageSize=9&status=PENDING", viewer, true); !strings.Contains(fmt.Sprint(q), "local-node") {
		t.Fatal(q)
	}
	exec("UPDATE relay_releases SET status='succeeded' WHERE id=$1", release)
	if q := get("/stack/parameter?name=local-stack", viewer, true); !strings.Contains(fmt.Sprint(q), "replicas") {
		t.Fatal(q)
	}
	if calls.Load() != before {
		t.Fatal("native operation reached another provider")
	}
	newEnv := createProjectionEnvironment(t, h, admin, "独立 IaC 环境")
	identityRequest(t, h, "POST", testNativeAPI+"/session/environment", portalInput{"environmentId": newEnv}, admin, 200, nil)
	get("/template/version?id=in", admin, false)
	defer s.scopes[newEnv].db.Close()
	if calls.Load() != before {
		t.Fatal("new environment used installed environment credentials")
	}
}
