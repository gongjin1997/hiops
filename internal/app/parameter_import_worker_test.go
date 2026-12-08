package app

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"hiops/internal/delivery"
	"hiops/internal/objectstore"
	hiopsstore "hiops/internal/store"
)

func TestParameterImportUsesTheAcceptedEnvironment(t *testing.T) {
	s, handler := projectionServer(t, Options{LegacyAppID: "installed-app"})
	admin := loginProjectionUser(t, handler, "admin")
	childID := createProjectionEnvironment(t, handler, admin, "Parameter files")
	child, err := s.legacyEnvironment(t.Context(), childID)
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []*Server{s, child.server} {
		if _, err := target.DB.Exec(`INSERT INTO legacy_deploy_project(id,name,version) VALUES('same-project','fixture','v1');
 INSERT INTO legacy_deploy_progress(id,deploy_preparation) VALUES('same-project','{"6":{"keep":true}}')`); err != nil {
			t.Fatal(err)
		}
		body := fmt.Sprintf(`[{"mapping":"same-stack","name":"same-key","appid":%q,"value":%q}]`, target.legacyAppID(), target.legacyProject())
		deliveryOpts := target.options.Delivery
		if err := deliveryOpts.Storage.PutStream(t.Context(), deliveryOpts.VersionSourceBucket, "v1/service_config/same.json", strings.NewReader(body), int64(len(body))); err != nil {
			t.Fatal(err)
		}
		var accepted portalInput
		path := delivery.ServiceParameterImportPath + "?projectId=same-project&viewEnvironment=" + url.QueryEscape(target.legacyProject())
		identityRequest(t, handler, "POST", path, []portalInput{{"filePath": "same.json"}}, admin, 200, &accepted)
		if accepted["data"] != "成功导入1个文件" {
			t.Fatal("import was not accepted in its requested environment")
		}
		var environment, app, actor string
		if err := target.DB.QueryRow(`SELECT environment,application,actor FROM `+hiopsstore.LegacyTablePrefix+`service_parameter_import_work WHERE project='same-project'`).Scan(&environment, &app, &actor); err != nil ||
			environment != target.legacyProject() || app != target.legacyAppID() || actor != "initial-admin" {
			t.Fatal("queue scope was not taken from the authenticated environment", err)
		}
		target.DB.SetMaxOpenConns(1)
	}
	if did, err := s.processParameterImports(t.Context()); !did || err != nil {
		t.Fatal("root environment made no progress", did, err)
	}
	var pending, written int
	if err := child.db.QueryRow(`SELECT (SELECT count(*) FROM `+hiopsstore.LegacyTablePrefix+`service_parameter_import_work),
 (SELECT count(*) FROM legacy_deploy_parameter_version WHERE key_name='same-key')`).Scan(&pending, &written); err != nil || pending != 1 || written != 0 {
		t.Fatal("root worker touched the child environment", pending, written, err)
	}
	if did, err := child.server.processParameterImports(t.Context()); !did || err != nil {
		t.Fatal("child environment made no progress", did, err)
	}
	for _, target := range []*Server{s, child.server} {
		var app, value string
		if err := target.DB.QueryRow(`SELECT appid,key_value FROM legacy_deploy_parameter_version WHERE key_name='same-key'`).Scan(&app, &value); err != nil ||
			app != target.legacyAppID() || value != target.legacyProject() {
			t.Fatal("native file or parameters crossed environment identity", err)
		}
	}
}

func TestParameterImportRechecksApplicationGrantAndRoute(t *testing.T) {
	var calls atomic.Int32
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.WriteString(w, `[{"mapping":"fixture","name":"allowed","value":"fixture","appid":"bound-app"}]`)
	}))
	defer store.Close()
	s, handler := projectionServer(t, Options{LegacyAppID: "bound-app", Delivery: delivery.Options{
		VersionSourceBucket: "versions", Storage: objectstore.ObjectStore{Endpoint: store.URL, AccessKey: "fixture", SecretKey: "fixture"},
	}})
	admin := loginProjectionUser(t, handler, "admin")
	operator := grantProjectionUser(t, handler, admin, "main", "import-operator", "operator")
	user := loginProjectionUser(t, handler, operator.Username)
	if _, err := s.DB.Exec(`INSERT INTO project_apps(project_id,slug,name) VALUES('main','bound-app','fixture');
 INSERT INTO legacy_deploy_project(id,name,version) VALUES('permissions','fixture','v1');
 INSERT INTO legacy_deploy_progress(id,deploy_preparation) VALUES('permissions','{}')`); err != nil {
		t.Fatal(err)
	}
	path := delivery.ServiceParameterImportPath + "?projectId=permissions"
	file := []portalInput{{"filePath": "params.json"}}
	var accepted portalInput
	identityRequest(t, handler, "POST", path, file, user, 200, &accepted)
	if accepted["data"] != "成功导入1个文件" {
		t.Fatal("fixture was not accepted before app restriction")
	}
	app := testSystemEnvironments + "/main/apps/bound-app/access"
	var current portalInput
	identityRequest(t, handler, "GET", app, nil, admin, 200, &current)
	identityRequest(t, handler, "PUT", app, portalInput{"revision": current["revision"], "restricted": true, "users": []string{}}, admin, 200, nil)
	if did, err := s.processParameterImports(t.Context()); !did || err != nil || calls.Load() != 0 {
		t.Fatal("application grant change allowed an object read", did, err, calls.Load())
	}
	identityRequest(t, handler, "POST", path, file, user, 200, &accepted)
	if accepted["code"] != "5000" {
		t.Fatal("restricted application accepted an ungranted actor")
	}
	identityRequest(t, handler, "GET", app, nil, admin, 200, &current)
	identityRequest(t, handler, "PUT", app, portalInput{"revision": current["revision"], "restricted": true, "users": []string{operator.ID}}, admin, 200, nil)
	identityRequest(t, handler, "POST", path, file, user, 200, &accepted)
	if accepted["data"] != "成功导入1个文件" {
		t.Fatal("restored application grant did not admit")
	}
	if _, err := s.DB.Exec(`INSERT INTO ` + hiopsstore.LegacyTablePrefix + `environment_bindings(env,source,source_name,name,enabled,creator,updater)
 VALUES('main','protected-test','fixture','fixture',false,'initial-admin','initial-admin')`); err != nil {
		t.Fatal(err)
	}
	if did, err := s.processParameterImports(t.Context()); !did || err != nil || calls.Load() != 0 {
		t.Fatal("disabled runtime route policy allowed an object read", did, err, calls.Load())
	}
	if _, err := s.DB.Exec(`UPDATE ` + hiopsstore.LegacyTablePrefix + `environment_bindings SET enabled=true WHERE env='main' AND source='protected-test'`); err != nil {
		t.Fatal(err)
	}
	identityRequest(t, handler, "POST", path, file, user, 200, &accepted)
	if accepted["data"] != "成功导入1个文件" {
		t.Fatal("restored route policy did not admit")
	}
	if did, err := s.processParameterImports(t.Context()); !did || err != nil || calls.Load() != 1 {
		t.Fatal("permitted object read did not complete exactly once", did, err, calls.Load())
	}
	var actor string
	if err := s.DB.QueryRow(`SELECT created_by FROM legacy_deploy_parameter_version WHERE key_name='allowed'`).Scan(&actor); err != nil || actor != operator.ID {
		t.Fatal("row audit actor differs from original authenticated writer", err)
	}
}
