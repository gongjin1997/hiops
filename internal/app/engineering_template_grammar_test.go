package app

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"hiops/internal/iacprovider"
	"hiops/internal/store"
)

func TestEngineeringTemplateNativeValidationLifecycle(t *testing.T) {
	db := environmentTestDB(t)
	var upstream atomic.Int32
	spy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstream.Add(1)
		http.Error(w, "unexpected local validation network request", http.StatusInternalServerError)
	}))
	defer spy.Close()
	provider, err := iacprovider.New(spy.URL, "local-test")
	if err != nil {
		t.Fatal(err)
	}
	options := Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL"), IaCProvider: provider}
	newServer := func() *Server {
		t.Helper()
		server, err := New(t.Context(), db, options)
		if err != nil {
			t.Fatal(err)
		}
		return server
	}
	s := newServer()
	h := s.Handler(nil)
	session := loginProjectionUser(t, h, "admin")
	var other systemEnvironmentView
	identityRequest(t, h, http.MethodPost, testSystemEnvironments,
		portalInput{"name": "模板验收隔离环境", "class": "staging"}, session, 201, &other)
	otherScope, err := s.legacyEnvironment(t.Context(), other.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer otherScope.db.Close()

	exec := func(db *sql.DB, query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	seedProject := func(db *sql.DB, list []portalInput) {
		t.Helper()
		exec(db, "INSERT INTO legacy_deploy_project(id,name,version,type) VALUES('grammar','验收工程','1.0','upgrade')")
		raw, err := json.Marshal(portalInput{"6": portalInput{"keep": true}, "8": portalInput{"templateList": list}})
		if err != nil {
			t.Fatal(err)
		}
		exec(db, "INSERT INTO legacy_deploy_progress(id,deploy_preparation) VALUES('grammar',$1)", string(raw))
	}
	app := func(id, kind string) portalInput {
		return portalInput{"id": id, "appid": "main", "deployType": "appDeploy", "templateType": kind, "mapping": "selected", "status": "success"}
	}
	otherApp := func(id, kind string) portalInput {
		return portalInput{"id": id, "appid": other.ID, "deployType": "appDeploy", "templateType": kind, "mapping": "selected", "status": "success"}
	}
	rows := []portalInput{
		app("model", "model"), app("group", "GroupMODEL"),
		app("absent", "model"), app("warn", "model"), app("valid-group", "groupModel"),
	}
	seedProject(db, rows)
	seedProject(otherScope.db, []portalInput{otherApp("scoped", "model")})
	exec(db, `INSERT INTO legacy_deploy_parameter_version(id,key_name,key_value,parameter_type,version_tag,appid,version_time,mapping) VALUES
	 ('app-global','some.arg','global','global','last','main',1,NULL),
	 ('app-empty','empty',' null ','global','last','main',1,NULL)`)
	const docTable = store.LegacyTablePrefix + "deployment_doc"
	exec(db, `INSERT INTO `+docTable+`(family,id,payload) VALUES
	 ('dp_appmodel_t','model','{"appId":"main","stepParams":[{"name":"some_arg"}]}'),
	 ('dp_appmodelgroup_t','group','{"appId":"main","amMembers":[{"amId":"group-member"}],"stepParams":[]}'),
	 ('dp_appmodelgroup_t','valid-group','{"appId":"main","amMembers":[{"amId":"model"}]}'),
	 ('dp_appmodel_t','group-member','{"appId":"main","stepParams":[{"name":"missing"}]}'),
	 ('dp_appmodel_t','warn','{"appId":"main","stepParams":[{"name":"empty"}]}'),
	 ('dp_appmodel_t','absent','{"appId":"foreign","stepParams":[]}')`)
	exec(otherScope.db, `INSERT INTO `+docTable+`(family,id,payload) VALUES
	 ('dp_appmodel_t','scoped',jsonb_build_object('appId',$1::text,'stepParams',jsonb_build_array(jsonb_build_object('name','foreignMissing'))))`, other.ID)

	call := func(h http.Handler, ids []string, want string) {
		t.Helper()
		var out portalInput
		identityRequest(t, h, http.MethodPost, engineeringTemplatePrefix+"/validate/async?projectId=grammar", ids, session, 200, &out)
		if out["code"] != "200" || !strings.Contains(portalText(out, "data"), want) {
			t.Fatal(out)
		}
	}
	progress := func(db *sql.DB) portalInput {
		t.Helper()
		var raw []byte
		if err := db.QueryRow("SELECT deploy_preparation FROM legacy_deploy_progress WHERE id='grammar'").Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var outer portalInput
		if err := json.Unmarshal(raw, &outer); err != nil || mapField(outer, "6")["keep"] != true {
			t.Fatalf("progress changed unrelated data: %v", err)
		}
		return mapField(mapField(outer, "8"), "templateValidate")
	}
	ids := []string{"absent", "group", "model", "valid-group", "warn"}
	call(h, append(append([]string{}, ids...), "not-listed", "model"), "异步校验5个")
	call(h, ids, "异步校验0个")
	for _, id := range ids {
		if out := mapField(progress(db), id); out["status"] != "run" {
			t.Fatalf("%s not pending: %v", id, out)
		}
	}
	exec(db, `UPDATE `+store.LegacyTablePrefix+`engineering_template_work SET state='snapshot_running',lease='interrupted',expires=now()-interval '1 minute'
	 WHERE project='grammar' AND entry_key='model'`)
	restarted := newServer()
	h = restarted.Handler(nil)
	work := func(s *Server, expect bool) {
		t.Helper()
		if done, err := s.processEngineeringTemplates(t.Context()); err != nil || done != expect {
			t.Fatalf("worker result = %v, %v", done, err)
		}
	}
	for range ids {
		work(restarted, true)
	}
	work(restarted, false)
	stage := progress(db)
	statuses := map[string]string{"absent": "error", "group": "fail", "model": "success", "valid-group": "success", "warn": "warn"}
	for id, want := range statuses {
		if result := mapField(stage, id); result["status"] != want {
			t.Errorf("%s = %v; want %s", id, result, want)
		}
		var persisted bool
		err := db.QueryRow(`SELECT state='done' AND lease IS NULL AND result->>'status'=$2 FROM `+store.LegacyTablePrefix+`engineering_template_work
		 WHERE project='grammar' AND operation='validate' AND entry_key=$1`, id, want).Scan(&persisted)
		if err != nil || !persisted {
			t.Errorf("%s receipt = %v, %v", id, persisted, err)
		}
	}

	identityRequest(t, h, http.MethodPost, testNativeAPI+"/session/environment",
		portalInput{"environmentId": other.ID}, session, 200, nil)
	call(h, []string{"scoped", "model"}, "异步校验1个")
	restartedScope, err := restarted.legacyEnvironment(t.Context(), other.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer restartedScope.db.Close()
	work(restarted, false)
	work(restartedScope.server, true)
	work(restartedScope.server, false)
	if mapField(progress(otherScope.db), "scoped")["status"] != "fail" || mapField(progress(db), "model")["status"] != "success" {
		t.Fatal("same project/template ID crossed environments")
	}
	call(h, []string{}, "校验清理完成")
	if len(progress(otherScope.db)) != 0 || len(progress(db)) != len(ids) {
		t.Fatal("clear crossed environments")
	}
	call(h, []string{"scoped"}, "异步校验1个")
	exec(otherScope.db, `UPDATE `+store.LegacyTablePrefix+`engineering_template_work SET state='snapshot_running',lease='previous-worker',expires=now()+interval '1 minute'
	 WHERE project='grammar' AND entry_key='scoped'`)
	call(h, []string{}, "校验清理完成")
	finished, err := restartedScope.server.finishEngineeringTemplate(t.Context(),
		engineeringTemplateWork{project: "grammar", operation: "validate", key: "scoped", lease: "previous-worker", actor: "initial-admin"},
		"done", portalInput{"status": "success"})
	if err != nil || finished || len(progress(otherScope.db)) != 0 || upstream.Load() != 0 {
		t.Fatalf("obsolete completion or external provider call: %v %v count=%d", finished, err, upstream.Load())
	}
}
