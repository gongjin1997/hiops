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

	"liveops/internal/iacprovider"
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
	options := Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("LIVEOPS_TEST_DATABASE_URL"), IaCProvider: provider}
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
	iac := func(id, vers string) portalInput {
		return portalInput{"id": id, "name": id, "version": vers, "deployType": "iac", "mapping": "selected", "status": "success"}
	}
	app := func(id, kind string) portalInput {
		return portalInput{"id": id, "appid": "main", "deployType": "appDeploy", "templateType": kind, "mapping": "selected", "status": "success"}
	}
	rows := []portalInput{
		iac("scoped", "v1"), iac("bad-shape", "v1"), iac("bad-type", "v1"), iac("native-yaml", "v1"),
		iac("malformed", "v1"), app("model", "model"), app("group", "GroupMODEL"),
		app("absent", "model"), app("warn", "model"), app("valid-group", "groupModel"),
	}
	seedProject(db, rows)
	seedProject(otherScope.db, []portalInput{iac("scoped", "v1")})
	exec(db, `INSERT INTO config_model(id,app_id,name,version,source) VALUES
	 ('scoped','main','scoped','v2','iac'), ('bad-shape','main','bad-shape','v1','iac'),
	 ('bad-type','main','bad-type','v1','iac'),('native-yaml','main','native-yaml','v1','iac'),
	 ('malformed','main','malformed','v1','iac')`)
	exec(db, `INSERT INTO config_model_detail(id,detail) VALUES
	 ('scoped','{"metadata":{"name":"current"},"spec":{"data":{"wrong":{"value":"current-only"}},"use":"${missingFromHistorical}"}}'),
	 ('bad-shape','{"metadata":{"name":"bad-shape"},"spec":{"data":{"bad":7}}}'),
	 ('bad-type','{"metadata":{"name":"bad-type"},"spec":{"data":{"bad":{"type":"integer","value":"NaN"}},"use":"${bad}"}}'),
	 ('native-yaml',$1), ('malformed',$2)`, `metadata:
  name: NativeYaml
inputs:
  endpoint:
    type: string
    value: omitted-by-mapping
    noEcho: true
  count:
    type: integer
    value: 2
  enabled:
    type: boolean
    value: true
  names:
    type: list
    value: [a, b]
  options:
    type: object
    value: {ready: true}
  large:
    type: integer
    value: 9007199254740993
message: ${endpoint} ${count} ${enabled} ${names} ${options} ${large} ${task::result}`, "metadata: [")
	exec(db, `INSERT INTO config_model_history(id,model_id,name,version,source,app_id,detail) VALUES
	 ('historical','scoped','scoped','v1','iac','main',
	  '{"metadata":{"name":"historical"},"spec":{"data":{"count":{"type":"integer","value":"updated-by-mapping"},"nil":{"value":null},"literal":{"value":"null"}},"use":"${count} ${nil} ${literal}"}}')`)
	exec(db, `INSERT INTO legacy_deploy_parameter_version(id,key_name,key_value,parameter_type,version_tag,appid,version_time,mapping) VALUES
	 ('mapped-count','count','3','service','last','main',1,'selected'),
	 ('mapped-endpoint','endpoint','private-value-to-redact','service','last','main',1,'selected'),
	 ('app-global','some.arg','global','global','last','main',1,NULL),
	 ('app-empty','empty',' null ','global','last','main',1,NULL)`)
	exec(db, `INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
	 ('dp_appmodel_t','model','{"appId":"main","stepParams":[{"name":"some_arg"}]}'),
	 ('dp_appmodelgroup_t','group','{"appId":"main","amMembers":[{"amId":"group-member"}],"stepParams":[]}'),
	 ('dp_appmodelgroup_t','valid-group','{"appId":"main","amMembers":[{"amId":"model"}]}'),
	 ('dp_appmodel_t','group-member','{"appId":"main","stepParams":[{"name":"missing"}]}'),
	 ('dp_appmodel_t','warn','{"appId":"main","stepParams":[{"name":"empty"}]}'),
	 ('dp_appmodel_t','absent','{"appId":"foreign","stepParams":[]}')`)
	exec(otherScope.db, "INSERT INTO config_model(id,app_id,name,version,source) VALUES('scoped',$1,'scoped','v1','iac')", other.ID)
	exec(otherScope.db, `INSERT INTO config_model_detail(id,detail) VALUES('scoped','{"metadata":{"name":"foreign"},"spec":{"use":"${foreignMissing}"}}')`)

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
		if err := json.Unmarshal(raw, &outer); err != nil || mapField(outer, "6")["keep"] != true || strings.Contains(string(raw), "private-value-to-redact") {
			t.Fatalf("progress changed unrelated data or retained a sensitive value: %v", err)
		}
		return mapField(mapField(outer, "8"), "templateValidate")
	}
	ids := []string{"absent", "bad-shape", "bad-type", "group", "malformed", "model", "native-yaml", "scoped", "valid-group", "warn"}
	call(h, append(append([]string{}, ids...), "not-listed", "scoped"), "异步校验10个")
	call(h, ids, "异步校验0个")
	for _, id := range ids {
		if out := mapField(progress(db), id); out["status"] != "run" {
			t.Fatalf("%s not pending: %v", id, out)
		}
	}
	exec(db, `UPDATE liveops_engineering_template_work SET state='snapshot_running',lease='interrupted',expires=now()-interval '1 minute'
	 WHERE project='grammar' AND entry_key='scoped'`)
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
	statuses := map[string]string{"absent": "error", "bad-shape": "fail", "bad-type": "fail", "group": "fail",
		"malformed": "error", "model": "success", "native-yaml": "success", "scoped": "warn", "valid-group": "success", "warn": "warn"}
	for id, want := range statuses {
		if result := mapField(stage, id); result["status"] != want {
			t.Errorf("%s = %v; want %s", id, result, want)
		}
		var persisted bool
		err := db.QueryRow(`SELECT state='done' AND lease IS NULL AND result->>'status'=$2 FROM liveops_engineering_template_work
		 WHERE project='grammar' AND operation='validate' AND entry_key=$1`, id, want).Scan(&persisted)
		if err != nil || !persisted {
			t.Errorf("%s receipt = %v, %v", id, persisted, err)
		}
	}
	result := mapField(mapField(stage, "native-yaml"), "result")
	grammar := mapField(result, "grammarCheckResult")
	values := mapField(mapField(result, "parameterCheckResult"), "normalMap")
	if grammar["source"] != "native" || grammar["providerGrammarChecked"] != false || values["endpoint"] != "******" ||
		values["count"] != "3" || values["enabled"] != "true" || values["names"] != `["a","b"]` ||
		values["options"] != `{"ready":true}` || values["large"] != "9007199254740993" {
		t.Fatal("unexpected scoped declaration receipt", result)
	}
	historical := mapField(mapField(mapField(stage, "scoped"), "result"), "parameterCheckResult")
	if mapField(historical, "normalMap")["literal"] != "null" || mapField(historical, "normalMap")["count"] != "3" ||
		mapField(historical, "warnMap")["nil"] != "" {
		t.Fatal("historical version or original null semantics lost", historical)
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
	if mapField(progress(otherScope.db), "scoped")["status"] != "fail" || mapField(progress(db), "scoped")["status"] != "warn" {
		t.Fatal("same project/template ID crossed environments")
	}
	call(h, []string{}, "校验清理完成")
	if len(progress(otherScope.db)) != 0 || len(progress(db)) != len(ids) {
		t.Fatal("clear crossed environments")
	}
	call(h, []string{"scoped"}, "异步校验1个")
	exec(otherScope.db, `UPDATE liveops_engineering_template_work SET state='snapshot_running',lease='previous-worker',expires=now()+interval '1 minute'
	 WHERE project='grammar' AND entry_key='scoped'`)
	call(h, []string{}, "校验清理完成")
	finished, err := restartedScope.server.finishEngineeringTemplate(t.Context(),
		engineeringTemplateWork{project: "grammar", operation: "validate", key: "scoped", lease: "previous-worker", actor: "initial-admin"},
		"done", portalInput{"status": "success"})
	if err != nil || finished || len(progress(otherScope.db)) != 0 || upstream.Load() != 0 {
		t.Fatalf("obsolete completion or external provider call: %v %v count=%d", finished, err, upstream.Load())
	}
}
