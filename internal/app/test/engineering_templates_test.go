package app_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/agentproto"
	"hiops/internal/app"

	"hiops/internal/delivery/engineering"

	"hiops/internal/httpx"
	"hiops/internal/objectstore"
	"hiops/internal/outbound"

	"hiops/internal/delivery/parameter"
	delivwire "hiops/internal/delivery/wire"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/modelfile"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// --- from engineering_template_queue_test.go ---
func claimTemplateForTest(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, lease string) (engineering.TemplateWork, error) {
	return engineering.ClaimTemplateWork(ctx, db, lease)
}

func TestEngineeringTemplateClaimOrderAndSingleLock(t *testing.T) {
	s, _ := projectionServer(t, Options{})
	mainSrv := mainEnvServer(t, s)
	envDB := mainSrv.DB
	_, err := envDB.Exec(`INSERT INTO delivery_projects(id,name,version,type) VALUES('claim-order','claim order','v1','deploy');
 INSERT INTO delivery_project_progresses(id,deploy_preparation) VALUES('claim-order','{"8":{"templateList":[]}}');
 INSERT INTO delivery_template_works(project,operation,entry_key,signature,requested,actor,state,lease,expires,created,validation_inputs) VALUES
 ('claim-order','validate','future','future','{}','initial-admin','snapshot_running','future-lease',now()+interval '1 hour','2025-01-01',decode('42','hex')),
 ('claim-order','validate','null-expiry','null-expiry','{}','initial-admin','running','null-lease',NULL,'2025-01-01',NULL),
 ('claim-order','validate','done','done','{}','initial-admin','done',NULL,NULL,'2025-01-01',NULL),
 ('claim-order','import','expired-import','expired-import','{}','initial-admin','running','expired-lease',now()-interval '1 minute','2025-01-02',NULL),
 ('claim-order','validate','a-snapshot','a-snapshot','{}','initial-admin','snapshot_queued',NULL,NULL,'2025-01-03',decode('42','hex')),
 ('claim-order','validate','z-legacy','z-legacy','{}','initial-admin','queued',NULL,NULL,'2025-01-03',NULL),
 ('claim-order','validate','expired-snapshot','expired-snapshot','{}','initial-admin','snapshot_running','prior-snapshot',now()-interval '1 minute','2025-01-04',decode('42','hex'))`)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	first, err := envDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback()
	job, err := claimTemplateForTest(ctx, first, "first-claim")
	if err != nil || job.Key() != "expired-import" || job.Operation() != "import" || !job.Stale() || job.Snapshot() != nil {
		t.Fatalf("oldest expired import claim = %q, stale %t, err %v", job.Key(), job.Stale(), err)
	}
	// The first transaction still owns its claim. The waiting branch's head
	// must stay available to a different claimant.
	next, err := claimTemplateForTest(ctx, envDB, "second-claim")
	if err != nil || next.Key() != "a-snapshot" || next.Stale() || len(next.Snapshot()) != 1 {
		t.Fatalf("concurrent claim = %q, stale %t, err %v", next.Key(), next.Stale(), err)
	}
	if err := first.Commit(); err != nil {
		t.Fatal(err)
	}
	old := job.WithOperationAndLease(job.Operation(), "expired-lease")
	if finished, err := mainSrv.EngineeringService().FinishEngineeringTemplate(ctx, old, "unknown", portalInput{"status": "fail"}); err != nil || finished {
		t.Fatalf("the pre-reclaim lease finished the import: %t, %v", finished, err)
	}
	legacy, err := claimTemplateForTest(ctx, envDB, "third-claim")
	if err != nil || legacy.Key() != "z-legacy" || legacy.Stale() || legacy.Snapshot() != nil {
		t.Fatalf("next legacy job = %q, stale %t, err %v", legacy.Key(), legacy.Stale(), err)
	}
	snapshot, err := claimTemplateForTest(ctx, envDB, "fourth-claim")
	if err != nil || snapshot.Key() != "expired-snapshot" || !snapshot.Stale() || len(snapshot.Snapshot()) != 1 {
		t.Fatalf("expired snapshot job = %q, stale %t, err %v", snapshot.Key(), snapshot.Stale(), err)
	}
	if _, err := claimTemplateForTest(ctx, envDB, "empty-claim"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("only live, missing-expiry or terminal rows should remain: %v", err)
	}
}

func TestEngineeringTemplateClaimConcurrentWorkers(t *testing.T) {
	s, _ := projectionServer(t, Options{})
	envDB := mainEnvDB(t, s)
	const workCount = 24
	_, err := envDB.Exec(`INSERT INTO delivery_projects(id,name,version,type) VALUES('claim-race','claim race','v1','deploy');
 INSERT INTO delivery_project_progresses(id,deploy_preparation) VALUES('claim-race','{}')`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = envDB.Exec(`INSERT INTO delivery_template_works(project,operation,entry_key,signature,requested,actor,state,lease,expires,created,validation_inputs)
 SELECT 'claim-race',CASE WHEN i%2=0 THEN 'import' ELSE 'validate' END,'key-'||i,'sig-'||i,'{}','initial-admin',
  (CASE WHEN i%2=0 THEN '' ELSE 'snapshot_' END)||(CASE WHEN i%3=0 THEN 'running' ELSE 'queued' END),
  CASE WHEN i%3=0 THEN 'previous-worker' END, CASE WHEN i%3=0 THEN now()-interval '2 minutes' END,
  '2025-01-02'::timestamptz+i*interval '1 millisecond', CASE WHEN i%2=1 THEN decode('42','hex') END
 FROM generate_series(1,$1::integer) i`, workCount)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	start := make(chan struct{})
	type result struct {
		job engineering.TemplateWork
		err error
	}
	results := make(chan result, workCount)
	for range workCount {
		go func() {
			<-start
			job, err := claimTemplateForTest(ctx, envDB, uid())
			results <- result{job, err}
		}()
	}
	close(start)
	byKey := make(map[string]bool, workCount)
	for range workCount {
		out := <-results
		if out.err != nil || byKey[out.job.Key()] {
			t.Errorf("concurrent claim = %q, duplicate %t, err %v", out.job.Key(), byKey[out.job.Key()], out.err)
		}
		byKey[out.job.Key()] = true
	}
	var claimed int
	err = envDB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_template_works
 WHERE project='claim-race' AND expires>clock_timestamp() AND lease<>'previous-worker'
 AND ((operation='import' AND state='running' AND validation_inputs IS NULL)
   OR (operation='validate' AND state='snapshot_running' AND validation_inputs IS NOT NULL))`).Scan(&claimed)
	if err != nil || claimed != workCount {
		t.Fatalf("%d rows acquired a valid lease, err %v", claimed, err)
	}
}

// --- from engineering_template_grammar_test.go ---
func TestEngineeringTemplateNativeValidationLifecycle(t *testing.T) {
	db := environmentTestDB(t)
	options := Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL")}
	newServer := func() *Server {
		t.Helper()
		server, err := New(t.Context(), db, options)
		if err != nil {
			t.Fatal(err)
		}
		return server
	}
	s := newServer()
	defer s.Close()
	mainDB := mainEnvDB(t, s)
	h := s.Handler(nil)
	session := loginProjectionUser(t, h, "admin")
	var other systemEnvironmentView
	identityRequest(t, h, http.MethodPost, testSystemEnvironments,
		portalInput{"name": "模板验收隔离环境", "class": "staging"}, session, 201, &other)
	otherScope, err := s.OpenEnvironment(t.Context(), other.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer otherScope.DB.Close()

	exec := func(db *sql.DB, query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	seedProject := func(db *sql.DB, list []portalInput) {
		t.Helper()
		exec(db, "INSERT INTO delivery_projects(id,name,version,type) VALUES('grammar','验收工程','1.0','upgrade')")
		raw, err := json.Marshal(portalInput{"6": portalInput{"keep": true}, "8": portalInput{"templateList": list}})
		if err != nil {
			t.Fatal(err)
		}
		exec(db, "INSERT INTO delivery_project_progresses(id,deploy_preparation) VALUES('grammar',$1)", string(raw))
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
	seedProject(mainDB, rows)
	seedProject(otherScope.DB, []portalInput{otherApp("scoped", "model")})
	exec(mainDB, `INSERT INTO delivery_parameter_versions(id,key_name,key_value,parameter_type,version_tag,appid,version_time,mapping) VALUES
	 ('app-global','some.arg','global','global','last','main',1,NULL),
	 ('app-empty','empty',' null ','global','last','main',1,NULL)`)
	exec(mainDB, `INSERT INTO deploy_templates(family,id,payload) VALUES
	 ('dp_appmodel_t','model','{"appId":"main","stepParams":[{"name":"some_arg"}]}'),
	 ('dp_appmodel_t','group-member','{"appId":"main","stepParams":[{"name":"missing"}]}'),
	 ('dp_appmodel_t','warn','{"appId":"main","stepParams":[{"name":"empty"}]}'),
	 ('dp_appmodel_t','absent','{"appId":"foreign","stepParams":[]}');
	 INSERT INTO deploy_run_groups(family,id,payload) VALUES
	 ('dp_appmodelgroup_t','group','{"appId":"main","amMembers":[{"amId":"group-member"}],"stepParams":[]}'),
	 ('dp_appmodelgroup_t','valid-group','{"appId":"main","amMembers":[{"amId":"model"}]}')`)
	exec(otherScope.DB, `INSERT INTO deploy_templates(family,id,payload) VALUES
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
		if err := db.QueryRow("SELECT deploy_preparation FROM delivery_project_progresses WHERE id='grammar'").Scan(&raw); err != nil {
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
		if out := mapField(progress(mainDB), id); out["status"] != "run" {
			t.Fatalf("%s not pending: %v", id, out)
		}
	}
	exec(mainDB, `UPDATE delivery_template_works SET state='snapshot_running',lease='interrupted',expires=now()-interval '1 minute'
	 WHERE project='grammar' AND entry_key='model'`)
	restarted := newServer()
	defer restarted.Close()
	h = restarted.Handler(nil)
	work := func(s *Server, expect bool) {
		t.Helper()
		if done, err := s.ProcessEngineeringTemplates(t.Context()); err != nil || done != expect {
			t.Fatalf("worker result = %v, %v", done, err)
		}
	}
	for range ids {
		work(restarted, true)
	}
	work(restarted, false)
	stage := progress(mainDB)
	statuses := map[string]string{"absent": "error", "group": "fail", "model": "success", "valid-group": "success", "warn": "warn"}
	for id, want := range statuses {
		if result := mapField(stage, id); result["status"] != want {
			t.Errorf("%s = %v; want %s", id, result, want)
		}
		var persisted bool
		err := mainDB.QueryRow(`SELECT state='done' AND lease IS NULL AND result->>'status'=$2 FROM delivery_template_works
		 WHERE project='grammar' AND operation='validate' AND entry_key=$1`, id, want).Scan(&persisted)
		if err != nil || !persisted {
			t.Errorf("%s receipt = %v, %v", id, persisted, err)
		}
	}

	identityRequest(t, h, http.MethodPost, testNativeAPI+"/session/environment",
		portalInput{"environmentId": other.ID}, session, 200, nil)
	call(h, []string{"scoped", "model"}, "异步校验1个")
	restartedScope, err := restarted.OpenEnvironment(t.Context(), other.ID)
	if err != nil {
		t.Fatal(err)
	}
	work(restarted, false)
	work(restartedScope, true)
	work(restartedScope, false)
	if mapField(progress(otherScope.DB), "scoped")["status"] != "fail" || mapField(progress(mainDB), "model")["status"] != "success" {
		t.Fatal("same project/template ID crossed environments")
	}
	call(h, []string{}, "校验清理完成")
	if len(progress(otherScope.DB)) != 0 || len(progress(mainDB)) != len(ids) {
		t.Fatal("clear crossed environments")
	}
	call(h, []string{"scoped"}, "异步校验1个")
	exec(otherScope.DB, `UPDATE delivery_template_works SET state='snapshot_running',lease='previous-worker',expires=now()+interval '1 minute'
	 WHERE project='grammar' AND entry_key='scoped'`)
	call(h, []string{}, "校验清理完成")
	finished, err := restartedScope.EngineeringService().FinishEngineeringTemplate(t.Context(),
		engineering.NewTemplateWork("grammar", "validate", "scoped", "", "previous-worker", "initial-admin", nil, nil),
		"done", portalInput{"status": "success"})
	if err != nil || finished || len(progress(otherScope.DB)) != 0 {
		t.Fatalf("obsolete completion: %v %v", finished, err)
	}
}

// --- from engineering_templates_test.go ---
func TestEngineeringTemplatesSelectAndImportVersionedFiles(t *testing.T) {
	root := t.TempDir()
	put := func(name, contents string) {
		t.Helper()
		f := filepath.Join(root, "7.0", filepath.FromSlash(name))
		if e := os.MkdirAll(filepath.Dir(f), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(f, []byte(contents), 0600); e != nil {
			t.Fatal(e)
		}
	}
	// External IaC templates under templates/iac/ must be completely ignored.
	put("templates/iac/service/api.yaml", "metadata:\n  name: API\ninputs:\n  count:\n    value: 3\n")
	put("templates/iac/service/z.json", `{"appId":"main","amId":"iac-ignored","amName":"IgnoredIaC","amVersion":"1","amType":"app"}`)
	// Native templates directly under templates/ and nested service subdirectories must both be recognized.
	put("templates/cache.json", `{"appId":"main","amId":"cache","amName":"Cache","amVersion":"2","amType":"app","steps":[{"stepType":"startStep","stepName":"开始"}]}`)
	put("templates/worker/worker.json", `{"appId":"main","amId":"worker","amName":"Worker","amVersion":"1","amType":"app","steps":[{"stepType":"startStep","stepName":"开始"}]}`)
	put("templates/other.json", `{"appId":"other","amId":"private","amName":"Other","amVersion":"3","amType":"app"}`)
	db := environmentTestDB(t)
	s, e := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, Delivery: delivwire.Options{TemplateTargetDir: root, VersionSourceDir: t.TempDir()}})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	envDB := mainEnvDB(t, s)
	if _, e = envDB.Exec("INSERT INTO delivery_projects(id,name,version,description) VALUES('project-tpl','模板工程','7.0','工程说明')"); e != nil {
		t.Fatal(e)
	}
	h := s.Handler(nil)
	session := loginProjectionUser(t, h, "admin")
	call := func(path string, args any, expected string) portalInput {
		t.Helper()
		var r portalInput
		identityRequest(t, h, "POST", engineeringTemplatePrefix+path, args, session, 200, &r)
		if r["code"] != expected {
			t.Fatal(path, r)
		}
		return r
	}
	call("/select/"+httpx.LegacyStoreType+"?projectId=missing", nil, "201")
	options := call("/select/"+httpx.LegacyStoreType+"?projectId=project-tpl", nil, "200")
	items := options["data"].([]any)
	if len(items) != 2 || portalText(items[0].(map[string]any), "id") != "cache" || portalText(items[1].(map[string]any), "id") != "worker" {
		t.Fatal(options)
	}
	call("/import/"+httpx.LegacyStoreType+"?projectId=project-tpl", []any{}, "201")

	imported := call("/import/"+httpx.LegacyStoreType+"?projectId=project-tpl", items, "200")["data"].([]any)
	if len(imported) != 2 || imported[0].(map[string]any)["status"] != "success" || imported[1].(map[string]any)["status"] != "success" {
		t.Fatal(imported)
	}
	var n int
	if e = envDB.QueryRow("SELECT count(*) FROM deploy_templates WHERE id IN ('cache','worker') AND payload->>'appId'='main'").Scan(&n); e != nil || n != 2 {
		t.Fatal("models were not imported", n, e)
	}

	// External IaC rows and foreign app rows must be rejected cleanly without external network calls.
	bad := call("/import/"+httpx.LegacyStoreType+"?projectId=project-tpl", []portalInput{
		{"deployType": "iac", "filePath": "service/api.yaml"},
		{"deployType": "appDeploy", "appid": "other", "id": "private", "templateType": "model"},
	}, "200")["data"].([]any)
	if len(bad) != 2 {
		t.Fatal(bad)
	}
	for _, row := range bad {
		if row.(map[string]any)["status"] != "fail" {
			t.Fatal(bad)
		}
	}
}

func TestEngineeringTemplateSelectionFromSignedTargetBucket(t *testing.T) {
	const prefix = "6.0/templates/"
	var requests int
	objects := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS target:") || !strings.HasPrefix(r.URL.Path, "/templates") {
			http.Error(w, "wrong target", 403)
			return
		}
		requests++
		switch {
		case r.URL.Query().Get("prefix") == prefix:
			io.WriteString(w, "<ListBucketResult><IsTruncated>false</IsTruncated>"+
				"<CommonPrefixes><Prefix>"+prefix+"service/</Prefix></CommonPrefixes>"+
				"<CommonPrefixes><Prefix>"+prefix+"iac/</Prefix></CommonPrefixes>"+
				"<CommonPrefixes><Prefix>"+prefix+"package/</Prefix></CommonPrefixes>"+
				"</ListBucketResult>")
		case r.URL.Query().Get("prefix") == prefix+"service/":
			io.WriteString(w, "<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>"+prefix+"service/base.json</Key></Contents></ListBucketResult>")
		case r.URL.Path == "/templates/"+prefix+"service/base.json":
			io.WriteString(w, `{"appId":"main","amId":"base-tpl","amName":"object-template","amVersion":"1.0","amType":"app","steps":[{"stepType":"startStep","stepName":"开始"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer objects.Close()
	outbound.SetOutboundPolicyProvider(nil)
	outbound.SetDefaultCache(nil)
	outbound.SetPlatformRegisteredProvider(nil)
	s := app.NewWithDB(nil, Options{Delivery: delivwire.Options{
		TemplateTargetBucket: "templates",
		Storage:              objectstore.ObjectStore{Endpoint: objects.URL, DefaultBucket: "other", AccessKey: "target", SecretKey: "fixture"},
	}})
	items, e := s.EngineeringService().ListTemplatesFromSource(t.Context(), "main", "6.0", httpx.LegacyStoreType)
	if e != nil || len(items) != 1 || items[0].ID != "base-tpl" || items[0].Name != "object-template" || requests != 3 {
		t.Fatal(items, e, requests)
	}
}

func TestEngineeringTemplateQueueAndStageValidation(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "1.0", "templates")
	if e := os.MkdirAll(base, 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(base, "site.json"), []byte(`{"appId":"main","amId":"site-tpl","amName":"Site","amVersion":"1.0","amType":"app","steps":[{"stepType":"startStep","stepName":"开始","a":"${configured}","b":"${blank}","c":"${absent}"}],"stepParams":[{"name":"configured","type":"string"},{"name":"blank","type":"string"},{"name":"absent","type":"string"}]}`), 0600); e != nil {
		t.Fatal(e)
	}
	db := environmentTestDB(t)
	s, e := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, Delivery: delivwire.Options{TemplateTargetDir: root, VersionSourceDir: t.TempDir()}})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	envDB := mainEnvDB(t, s)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := envDB.Exec(q, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec("INSERT INTO delivery_projects(id,name,version,type) VALUES('batch','工程','1.0','deploy')")
	exec(`INSERT INTO delivery_project_progresses(id,deploy_preparation) VALUES('batch','{"6":{"keep":true}}')`)
	exec(`INSERT INTO delivery_parameter_versions(id,key_name,key_value,parameter_type,version_tag,appid,version_time) VALUES
 ('c1','configured','confirmed','global','last','main',1),
 ('b1','blank','','global','last','main',1)`)
	h := s.Handler(nil)
	session := loginProjectionUser(t, h, "admin")
	call := func(op string, body any, ok bool) portalInput {
		t.Helper()
		var out portalInput
		identityRequest(t, h, "POST", engineeringTemplatePrefix+"/"+op+"?projectId=batch", body, session, 200, &out)
		if (out["code"] == "200") != ok {
			t.Fatal(op, out)
		}
		return out
	}
	progress := func() portalInput {
		t.Helper()
		var raw string
		if e = envDB.QueryRow("SELECT deploy_preparation FROM delivery_project_progresses WHERE id='batch'").Scan(&raw); e != nil {
			t.Fatal(e)
		}
		var value portalInput
		if json.Unmarshal([]byte(raw), &value) != nil || mapField(value, "6")["keep"] != true {
			t.Fatal(raw)
		}
		return mapField(value, "8")
	}
	work := func(expect bool) {
		t.Helper()
		done, e := s.ProcessEngineeringTemplates(t.Context())
		if e != nil || done != expect {
			t.Fatal(done, e)
		}
	}
	row := call("select/"+httpx.LegacyStoreType, nil, true)["data"].([]any)[0].(map[string]any)
	row["mapping"] = "web"
	call("import/"+httpx.LegacyStoreType+"/async", []portalInput{row, {"deployType": "iac", "filePath": "service/api.yaml"}}, false)
	work(false)
	for i := 0; i < 2; i++ {
		out := call("import/"+httpx.LegacyStoreType+"/async", []portalInput{row}, true)
		want := "异步导入1个"
		if i == 1 {
			want = "异步导入0个"
		}
		if !strings.Contains(portalText(out, "data"), want) {
			t.Fatal(out)
		}
	}
	if progress()["templateList"].([]any)[0].(map[string]any)["status"] != "inImport" {
		t.Fatal(progress())
	}
	work(true)
	work(false)
	item := progress()["templateList"].([]any)[0].(map[string]any)
	if item["status"] != "success" || item["id"] != "site-tpl" {
		t.Fatal(item)
	}
	id := item["id"].(string)
	if !strings.Contains(portalText(call("import/"+httpx.LegacyStoreType+"/async", []portalInput{row}, true), "data"), "导入0个") {
		t.Fatal("replayed import")
	}
	work(false)
	validate := func() portalInput {
		t.Helper()
		call("validate/async", []string{id, "missing-id", id}, true)
		call("validate/async", []string{id}, true)
		if mapField(mapField(progress(), "templateValidate"), id)["status"] != "run" {
			t.Fatal(progress())
		}
		work(true)
		work(false)
		return mapField(mapField(progress(), "templateValidate"), id)
	}
	out := validate()
	values := mapField(out, "result")
	if out["status"] != "fail" || values["missingList"].([]any)[0] != "absent" || mapField(values, "normalMap")["configured"] != "confirmed" {
		t.Fatal(out)
	}
	if _, ok := mapField(values, "warnMap")["blank"]; !ok {
		t.Fatal(values)
	}
	exec(`INSERT INTO delivery_parameter_versions(id,key_name,key_value,parameter_type,version_tag,appid,version_time) VALUES('x','absent','added','global','last','main',1)`)
	if out = validate(); out["status"] != "warn" {
		t.Fatal(out)
	}
	exec(`UPDATE delivery_parameter_versions SET key_value='done' WHERE id='b1'`)
	if out = validate(); out["status"] != "success" {
		t.Fatal(out)
	}
	rawResult, _ := json.Marshal(out)
	if strings.Contains(string(rawResult), "未经提供方语法检查") || strings.Contains(string(rawResult), "providerGrammarChecked") || strings.Contains(string(rawResult), "grammarCheckResult") {
		t.Fatalf("unexpected external grammar wording in result: %s", string(rawResult))
	}
	fresh := call("select/"+httpx.LegacyStoreType, nil, true)["data"].([]any)[0].(map[string]any)
	call("import/"+httpx.LegacyStoreType+"/async", []portalInput{fresh}, true)
	exec("UPDATE delivery_template_works SET state='running',lease='abandoned',expires=now()-interval '1 second' WHERE operation='import'")
	work(true)
	if !strings.Contains(portalText(progress()["templateList"].([]any)[0].(map[string]any), "message"), "回执中断") {
		t.Fatal(progress())
	}
}

func TestEngineeringTemplatePlatformValidationStepsAndScripts(t *testing.T) {
	db := environmentTestDB(t)
	s, e := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	mainSrv := mainEnvServer(t, s)
	envDB := mainSrv.DB
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := envDB.Exec(q, args...); e != nil {
			t.Fatal(e)
		}
	}
	const scriptBody = "#!/bin/sh\necho hiops-ok\n"
	exec("INSERT INTO delivery_projects(id,name,version,type) VALUES('upgrade','升级验收','1','upgrade')")
	exec(`INSERT INTO delivery_parameter_versions(id,key_name,key_value,parameter_type,version_tag,appid,version_time,mapping) VALUES
 ('service','limit','service-value','service','last','main',1,'custom'),
 ('shared','limit','global-value','global','last','main',1,NULL)`)
	exec(`INSERT INTO deploy_templates(family,id,payload) VALUES
 ('dp_appmodel_t','local','{"appId":"main","stepParams":[{"name":"limit"}]}'),
 ('dp_appmodel_t','retired-step','{"appId":"main","steps":[{"stepType":"createCloudCluster","stepName":"旧云步骤"}]}'),
 ('dp_appmodel_t','bad-step','{"appId":"main","steps":[{"stepType":"sqlTool","stepName":"缺连接串SQL","username":"pg","password":"pwd"}]}'),
 ('dp_appmodel_t','script-step',$1)`,
		`{"appId":"main","steps":[{"stepType":"script","stepName":"初始化脚本","scriptType":"sh","execUser":"root","script":"#!/bin/sh\necho hiops-ok\n","hostInfos":"${limit}"}]}`)
	exec(`INSERT INTO deploy_run_groups(family,id,payload) VALUES
 ('dp_appmodelgroup_t','group','{"appId":"main","stepParams":[{"name":"missing"}]}')`)
	project, e := mainSrv.EngineeringService().TemplateProject(t.Context(), "upgrade")
	if e != nil {
		t.Fatal(e)
	}

	check := func(row portalInput, want string) portalInput {
		t.Helper()
		out, e := mainSrv.EngineeringService().ValidateEngineeringTemplate(t.Context(), project, row, nil)
		if e != nil || out["status"] != want {
			t.Fatal(out, e)
		}
		raw, e := json.Marshal(out)
		if e != nil {
			t.Fatal(e)
		}
		text := string(raw)
		if strings.Contains(text, "未经提供方语法检查") || strings.Contains(text, "providerGrammarChecked") || strings.Contains(text, "grammarCheckResult") {
			t.Fatalf("external grammar artifact leaked: %s", text)
		}
		var saved portalInput
		if json.Unmarshal(raw, &saved) != nil {
			t.Fatal("invalid persisted validation receipt")
		}
		return saved
	}

	// External IaC validation is rejected cleanly.
	if _, e = mainSrv.EngineeringService().ValidateEngineeringTemplate(t.Context(), project, portalInput{"id": "remote", "name": "ordered", "version": "v1.0.0", "deployType": "iac", "mapping": "CUSTOM"}, nil); e == nil {
		t.Fatal("expected external IaC validation to be rejected")
	}

	// Native local model succeeds.
	row := portalInput{"id": "local", "deployType": "appDeploy", "templateType": "model", "appid": "main", "mapping": "custom"}
	out := check(row, "success")
	if mapField(mapField(out, "result"), "normalMap")["limit"] != "global-value" {
		t.Fatal(out)
	}

	// Group missing parameter fails.
	check(portalInput{"id": "group", "deployType": "appDeploy", "templateType": "groupModel", "appid": "main", "mapping": "custom"}, "fail")

	// Retired step type fails with stepErrors.
	retired := check(portalInput{"id": "retired-step", "deployType": "appDeploy", "templateType": "model", "appid": "main"}, "fail")
	if errs, _ := mapField(retired, "result")["stepErrors"].([]any); len(errs) == 0 {
		t.Fatalf("expected stepErrors for retired step, got: %+v", retired)
	}

	// Missing required step field fails with stepErrors.
	badStep := check(portalInput{"id": "bad-step", "deployType": "appDeploy", "templateType": "model", "appid": "main"}, "fail")
	if errs, _ := mapField(badStep, "result")["stepErrors"].([]any); len(errs) == 0 {
		t.Fatalf("expected stepErrors for missing apiUrl, got: %+v", badStep)
	}

	// Unregistered or unconfirmed (blank status) script step warns; only approved script with matching sha256 passes.
	scriptRow := portalInput{"id": "script-step", "deployType": "appDeploy", "templateType": "model", "appid": "main"}
	warnOut := check(scriptRow, "warn")
	if warns, _ := mapField(warnOut, "result")["stepWarnings"].([]any); len(warns) != 1 {
		t.Fatalf("expected 1 script precheck warning, got: %+v", warnOut)
	}
	exec(`INSERT INTO ops_scripts(id,appid,script_name,type,content,parameters) VALUES('scr-1','main','init','shell',$1,'[]')`, scriptBody)
	warnBlank := check(scriptRow, "warn")
	if warns, _ := mapField(warnBlank, "result")["stepWarnings"].([]any); len(warns) != 1 {
		t.Fatalf("expected unconfirmed blank-status script to still warn, got: %+v", warnBlank)
	}
	exec(`UPDATE ops_scripts SET script_status='approved', sha256=$1, approved_by='initial-admin', approved_at=now() WHERE id='scr-1'`, releaseHash([]byte(scriptBody)))
	okOut := check(scriptRow, "success")
	if prechecks, _ := mapField(okOut, "result")["scriptPrecheck"].([]any); len(prechecks) != 1 || prechecks[0].(map[string]any)["registered"] != true {
		t.Fatalf("expected registered script precheck, got: %+v", okOut)
	}

	// Foreign application is rejected.
	row["appid"] = "unrelated"
	if _, e = mainSrv.EngineeringService().ValidateEngineeringTemplate(t.Context(), project, row, nil); e == nil {
		t.Fatal("accepted foreign application")
	}
}

// --- from engineering_validation_snapshot_test.go ---
func TestEngineeringValidationApplicationOverlayAndLease(t *testing.T) {
	key := strings.Repeat("49", 32)
	s, handler := projectionServer(t, Options{Delivery: delivwire.Options{CredentialKey: key}})
	mainSrv := mainEnvServer(t, s)
	envDB := mainSrv.DB
	admin := loginProjectionUser(t, handler, "admin")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := envDB.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO delivery_projects(id,name,type,version) VALUES('timing','测试','deploy','1');
INSERT INTO delivery_project_progresses(id,deploy_preparation) VALUES('timing','{"8":{"templateList":[
 {"id":"application","name":"Application","appid":"main","deployType":"appDeploy","mapping":"M","status":"inImport","note":"private-selection-note"},
 {"id":"second","name":"Second","appid":"main","deployType":"appDeploy","mapping":"M","status":"success"}]}}');
INSERT INTO deploy_templates(family,id,payload) VALUES ('dp_appmodel_t','application',
 '{"appId":"main","stepParams":[{"name":"removed"},{"name":"overlaid"},{"name":"new_arg"},{"name":"secret"}]}');
INSERT INTO delivery_parameter_versions(id,key_name,key_value,mapping,parameter_type,appid,version_tag,version_time) VALUES
 ('removed','removed','accepted-before-delete','M','service','main','last',1),
 ('overlaid','overlaid','accepted-before-edit','M','service','main','last',1),
 ('global','overlaid','lost-global',NULL,'global','main','last',1)`)
	exec(`INSERT INTO config_dictionaries(id,namespace,item_type,code,name,value) VALUES('timing-encryption','delivery','data','parameter.version.encrypt.keyword','parameter.version.encrypt.keyword','secret')`)
	var created portalInput
	identityRequest(t, handler, http.MethodPost, parameter.ParameterPrefix+"/create/project/service",
		portalInput{"appid": "main", "mapping": "M", "keyName": "secret", "keyValue": "private-input-value"}, admin, 200, &created)
	if created["code"] != "200" {
		t.Fatal("failed to create service parameter", created["message"])
	}
	const submit = engineeringTemplatePrefix + "/validate/async?projectId=timing"
	var accepted portalInput
	identityRequest(t, handler, http.MethodPost, submit, []string{"application", "second", "application", "absent"}, admin, 200, &accepted)
	if accepted["code"] != "200" || !strings.Contains(portalText(accepted, "data"), "异步校验2个") {
		t.Fatal(accepted)
	}
	var jobProject, jobKey, jobSig, jobActor string
	var jobSnapshot []byte
	var meta string
	err := envDB.QueryRow(`SELECT project,entry_key,signature,actor,validation_inputs,requested::text FROM delivery_template_works
 WHERE entry_key='application' AND state='snapshot_queued'`).Scan(&jobProject, &jobKey, &jobSig, &jobActor, &jobSnapshot, &meta)
	job := engineering.NewTemplateWork(jobProject, "", jobKey, jobSig, "", jobActor, nil, jobSnapshot)
	if err != nil || len(job.Snapshot()) < 2 || job.Snapshot()[0] != validationInstallationKey || bytes.Contains(job.Snapshot(), []byte("accepted-before-delete")) ||
		strings.Contains(meta, "private-selection-note") || strings.Contains(meta, "private-input-value") {
		t.Fatal("queue should have an authenticated snapshot and only the validation fields", err)
	}
	changed := job.WithKey("second")
	if _, err := mainSrv.EngineeringService().CapturedValidationInputs(t.Context(), changed); err == nil {
		t.Fatal("a different template opened the stored inputs")
	}
	exec(`UPDATE delivery_parameter_versions SET key_value='live-owner-value' WHERE id='overlaid';
DELETE FROM delivery_parameter_versions WHERE id='removed' OR key_name='secret';
INSERT INTO delivery_parameter_versions(id,key_name,key_value,mapping,parameter_type,appid,version_tag,version_time)
 VALUES('later','new.arg','live-other-mapping','other','service','main','last',1)`)
	identityRequest(t, handler, http.MethodPost, submit, []string{"application"}, admin, 200, &accepted)
	if !strings.Contains(portalText(accepted, "data"), "异步校验0个") {
		t.Fatal(accepted)
	}
	exec(`UPDATE delivery_template_works SET state='snapshot_running',lease='expired-worker',expires=now()-interval '2 seconds'
 WHERE entry_key='application'`)
	// A stale worker cannot erase the new owner's encrypted inputs or receipt.
	old := job.WithOperationAndLease("validate", "another-lease")
	if done, e := mainSrv.EngineeringService().FinishEngineeringTemplate(t.Context(), old, "done", portalInput{"status": "error"}); done || e != nil {
		t.Fatal("stale completion changed the queue", e)
	}
	for range 2 {
		if done, e := s.ProcessEngineeringTemplates(t.Context()); !done || e != nil {
			t.Fatal("could not process the queued validations", e)
		}
	}
	var raw []byte
	var cleared bool
	err = envDB.QueryRow(`SELECT result,validation_inputs IS NULL FROM delivery_template_works WHERE entry_key='application' AND state='done'`).Scan(&raw, &cleared)
	var result portalInput
	if err != nil || !cleared || json.Unmarshal(raw, &result) != nil || result["status"] != "success" || bytes.Contains(raw, []byte("private-input-value")) {
		t.Fatalf("invalid terminal application receipt or snapshot not cleared: status=%v, cleared=%v, err=%v", result["status"], cleared, err)
	}
	values := mapField(mapField(result, "result"), "normalMap")
	if values["removed"] != "accepted-before-delete" || values["overlaid"] != "live-owner-value" || values["new_arg"] != "live-other-mapping" || values["secret"] != "******" {
		t.Fatal("application overlay did not combine the captured and current sources in the published order")
	}

	var wg sync.WaitGroup
	counts, errs := make([]int, 4), make([]error, 4)
	for i := range counts {
		wg.Go(func() {
			counts[i], errs[i] = mainSrv.EngineeringService().QueueEngineeringTemplateValidations(t.Context(), engineering.NewProjectTemplate("timing", "", ""), "initial-admin", []string{"application"})
		})
	}
	wg.Wait()
	count := 0
	for i, n := range counts {
		if errs[i] != nil {
			t.Fatal("concurrent validation", errs[i])
		}
		count += n
	}
	if count != 1 {
		t.Fatalf("concurrent requests accepted %d validations", count)
	}
	otherKey := s.ServerOptions()
	otherKey.Delivery.CredentialKey = strings.Repeat("81", 32)
	restarted, err := New(t.Context(), s.DB, otherKey)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	if done, err := restarted.ProcessEngineeringTemplates(t.Context()); !done || err != nil {
		t.Fatal("key mismatch did not produce a terminal receipt", done, err)
	}
	var failure string
	if err := envDB.QueryRow(`SELECT result->>'message' FROM delivery_template_works
 WHERE entry_key='application' AND result->>'status'='error' AND validation_inputs IS NULL`).Scan(&failure); err != nil || !strings.Contains(failure, "参数快照") {
		t.Fatal("a changed deployment key substituted fresh values", err)
	}
}

func TestEngineeringValidationBatchPreservesLegacyRows(t *testing.T) {
	s, _ := projectionServer(t, Options{})
	mainSrv := mainEnvServer(t, s)
	envDB := mainSrv.DB
	_, err := envDB.Exec(`INSERT INTO delivery_projects(id,name,version,type) VALUES('batch','批量','1','deploy');
 INSERT INTO delivery_project_progresses(id,deploy_preparation)
 SELECT 'batch',jsonb_build_object('8',jsonb_build_object('templateList',
   jsonb_agg(jsonb_build_object('id',i::text,'deployType','appDeploy','templateType','model','mapping','empty'))))::text
 FROM generate_series(1,130) i;
 INSERT INTO delivery_template_works(project,operation,entry_key,requested,signature,actor,state)
 VALUES('batch','validate','1','{"id":"1","version":"old","deployType":"appDeploy","templateType":"model"}','old-signature','initial-admin','queued')`)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i := 1; i <= 130; i++ {
		ids = append(ids, strconv.Itoa(i))
	}
	project := engineering.NewProjectTemplate("batch", "", "")
	n, err := mainSrv.EngineeringService().QueueEngineeringTemplateValidations(t.Context(), project, "initial-admin", ids)
	if err != nil || n != 129 {
		t.Fatalf("bulk accepted %d (%v)", n, err)
	}
	var modern, old, unique int
	err = envDB.QueryRow(`SELECT count(*) FILTER(WHERE state='snapshot_queued' AND validation_inputs IS NOT NULL),
 count(*) FILTER(WHERE state='queued' AND signature='old-signature' AND validation_inputs IS NULL),
 count(DISTINCT validation_inputs) FROM delivery_template_works WHERE project='batch'`).Scan(&modern, &old, &unique)
	if err != nil || modern != 129 || unique != 129 || old != 1 {
		t.Fatalf("new=%d legacy=%d distinct=%d (%v)", modern, old, unique, err)
	}
	if err := mainSrv.EngineeringService().ClearEngineeringTemplateValidation(t.Context(), project, "initial-admin"); err != nil {
		t.Fatal(err)
	}
}

func TestEngineeringValidationReadsGlobalsAndRechecksPermission(t *testing.T) {
	db := environmentTestDB(t)
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	mainSrv := mainEnvServer(t, s)
	envDB := mainSrv.DB
	h := s.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	operator := grantProjectionUser(t, h, admin, "main", "template-operator", "operator")
	session := loginProjectionUser(t, h, operator.Username)
	_, err = envDB.Exec(`INSERT INTO delivery_projects(id,name,version,type) VALUES('local-job','local','v1','deploy');
 INSERT INTO delivery_project_progresses(id,deploy_preparation) VALUES('local-job','{"8":{"templateList":[{"id":"native-tpl","name":"local","appid":"main","deployType":"appDeploy","templateType":"model","mapping":"site"}]}}');
 INSERT INTO deploy_templates(family,id,payload) VALUES('dp_appmodel_t','native-tpl','{"appId":"main","stepParams":[{"name":"region"},{"name":"edition"}]}');
 INSERT INTO delivery_parameter_versions(id,key_name,key_value,version_tag,parameter_type,appid,mapping,version_time)
 VALUES('live','region','live-region','last','global','main',NULL,1),('captured','edition','at-acceptance','last','service','main','site',1)`)
	if err != nil {
		t.Fatal(err)
	}
	submit := func() {
		t.Helper()
		var out portalInput
		identityRequest(t, h, "POST", engineeringTemplatePrefix+"/validate/async?projectId=local-job", []string{"native-tpl"}, session, 200, &out)
		if out["code"] != "200" || !strings.Contains(portalText(out, "data"), "异步校验1个") {
			t.Fatal(out)
		}
	}
	receipt := func() portalInput {
		t.Helper()
		done, err := s.ProcessEngineeringTemplates(t.Context())
		if err != nil || !done {
			t.Fatal(done, err)
		}
		var raw []byte
		if err := envDB.QueryRow(`SELECT result FROM delivery_template_works WHERE entry_key='native-tpl'
 AND state='done' AND validation_inputs IS NULL`).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var out portalInput
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	submit()
	if _, err := envDB.Exec("DELETE FROM delivery_parameter_versions WHERE id='captured'"); err != nil {
		t.Fatal(err)
	}
	first := receipt()
	values := mapField(mapField(first, "result"), "normalMap")
	if first["status"] != "success" || values["edition"] != "at-acceptance" || values["region"] != "live-region" {
		t.Fatal("captured or live values mismatch", first)
	}
	submit()
	// Route permission changes after acceptance, while the actor retains an
	// active operator membership. Corrupt the envelope as a check on ordering.
	_, err = db.Exec(`WITH p AS (INSERT INTO iam_policy_permissions(env,code,name,creator,updater)
 VALUES('main','snapshot.read','校验','initial-admin','initial-admin') RETURNING id)
 INSERT INTO iam_policy_rules(env,method,uri,perm_id,creator,updater)
 SELECT 'main','POST',$1,id,'initial-admin','initial-admin' FROM p`, engineeringTemplatePrefix+"/validate/async")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := envDB.Exec(`UPDATE delivery_template_works SET validation_inputs=decode('00','hex') WHERE entry_key='native-tpl'`); err != nil {
		t.Fatal(err)
	}
	denied := receipt()
	if denied["status"] != "error" || !strings.Contains(portalText(denied, "message"), "权限已撤销") {
		t.Fatal("revoked action did not abort before reading snapshot", denied["status"], denied["message"])
	}
	// A former worker can finish after deletion of the project and its queue.
	if _, err = envDB.Exec("DELETE FROM delivery_project_progresses WHERE id='local-job'"); err != nil {
		t.Fatal(err)
	}
	done, err := mainSrv.EngineeringService().FinishEngineeringTemplate(t.Context(), engineering.NewTemplateWork("local-job", "validate", "native-tpl", "", "stale", "", nil, nil), "done", portalInput{"status": "success"})
	if done || err != nil {
		t.Fatalf("late receipt after deletion: %v %v", done, err)
	}
}

// --- from iac_component_file_model_test.go ---
func TestModelFileAtomicTransportAndCancelPostgres(t *testing.T) {
	ctx := t.Context()
	data := []byte("registered immutable model snapshot")
	rule := contract.IACFileRule{Environment: "main", App: "main", User: "1000", Source: "local",
		Reference: "/fixture/model.bin", LocalFile: "/fixture/registered-model.bin",
		Destination: "/opt/hiops/files/model.bin", Mode: "0640", SHA256: releaseHash(data)}
	wire, err := json.Marshal([]contract.IACFileRule{rule})
	if err != nil {
		t.Fatal(err)
	}
	rules, err := contract.ParseIACFileRegistry(string(wire))
	if err != nil {
		t.Fatal(err)
	}
	var registration string
	for key := range rules {
		registration = key
	}
	binding := tokenDigest(strings.Join([]string{"iac-file-registration-v1", rule.Environment, rule.App, rule.User,
		rule.Source, rule.Reference, rule.LocalFile, rule.Bucket, rule.Destination, rule.Mode, rule.SHA256}, "\x00"))
	s, h := projectionServer(t, Options{IACFileRules: rules})
	mainSrv := mainEnvServer(t, s)
	envDB := mainSrv.DB
	admin := loginProjectionUser(t, h, "admin")
	actor := grantProjectionUser(t, h, admin, "main", "model-file-fixture-actor", "operator")
	const membershipPath = testSystemEnvironments + "/main/members/"
	const action = contract.DeployPrefix + "/deployApp"
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := envDB.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	hosts := []string{"file-fixture-a", "file-fixture-b"}
	for i, host := range hosts {
		exec(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash,last_seen)
 VALUES($1,'main',$1,'staging',$2,$3,clock_timestamp())`, host, []string{"192.0.2.21", "192.0.2.22"}[i], tokenDigest(host))
	}
	start := func() *sql.Tx {
		t.Helper()
		tx, err := envDB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback() })
		return tx
	}
	backend := mainSrv.IACAgentBackend().ModelFiles
	tx := start()
	bindings, err := backend.Bind(ctx, tx, rule.Environment, rule.App, actor.ID, action, hosts)
	_ = tx.Rollback()
	if err != nil || len(bindings) != len(hosts) {
		t.Fatalf("cannot bind the two enrolled hosts: %v %v", bindings, err)
	}
	order := contract.ModelFileOrder{IACFileHandoff: contract.IACFileHandoff{
		IACAgentBatch: contract.IACAgentBatch{ID: contract.ModelFileTransportPrefix + uid(), Environment: rule.Environment,
			App: rule.App, Actor: actor.ID, Timeout: 90, Hosts: hosts, Nodes: bindings},
		Target: rule.Destination, User: rule.User, SHA256: rule.SHA256, Mode: 0640},
		Action: action, ModelJob: "fixture-model-job", ModelTask: "fixture-model-task",
		Registration: registration, Binding: binding, Deadline: time.Now().UTC().Add(90 * time.Second)}
	tx = start()
	if err := modelfile.StageVerifiedIACFile(ctx, tx, bytes.NewReader([]byte("wrong bytes")), 11, rule.SHA256); err == nil {
		t.Fatal("digest mismatch passed staging")
	}
	_ = tx.Rollback()
	tx = start()
	if err := modelfile.StageVerifiedIACFile(ctx, tx, bytes.NewReader(data), int64(len(data)), rule.SHA256); err != nil {
		t.Fatal(err)
	}
	leases, err := backend.Queue(ctx, tx, order)
	if err != nil || len(leases) != len(hosts) || leases[hosts[0]] == leases[hosts[1]] {
		t.Fatalf("atomic queue failed: %v %v", leases, err)
	}
	assertCount := func(query string, count int) {
		t.Helper()
		var actual int
		if err := envDB.QueryRowContext(ctx, query, order.ID).Scan(&actual); err != nil || actual != count {
			t.Fatalf("visible queue count %d, want %d: %v", actual, count, err)
		}
	}
	assertCount("SELECT count(*) FROM ops_basic_jobs WHERE job=$1", 0)
	assertCount("SELECT count(*) FROM ops_basic_targets WHERE job=$1", 0)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	tx = start()
	repeated, err := backend.Queue(ctx, tx, order)
	if err != nil || !reflect.DeepEqual(repeated, leases) {
		t.Fatalf("same accepted step changed its assigned leases: %v %v", repeated, err)
	}
	var published string
	var stored []byte
	if err := tx.QueryRowContext(ctx, `SELECT o.content,j.payload FROM ops_jobs o JOIN ops_basic_jobs j ON j.job=o.job_oid WHERE o.job_oid=$1`, order.ID).Scan(&published, &stored); err != nil ||
		!bytes.Equal(stored, data) || strings.Contains(published, order.ModelTask) || strings.Contains(published, rule.Reference) || strings.Contains(published, binding) {
		t.Fatalf("snapshot bytes or private boundary changed: %v", err)
	}
	observed, err := backend.Observe(ctx, tx, order, leases)
	if err != nil || len(observed) != 2 || observed[hosts[0]].State != "queued" || observed[hosts[1]].Receipt != nil {
		t.Fatalf("queued targets did not retain their confirmed binding: %v %v", observed, err)
	}
	falseLease := map[string]string{hosts[0]: leases[hosts[1]], hosts[1]: leases[hosts[0]]}
	if _, err := backend.Observe(ctx, tx, order, falseLease); err == nil {
		t.Fatal("observation accepted a different host's lease")
	}
	_ = tx.Rollback()
	assertCount("SELECT count(*) FROM ops_basic_targets WHERE job=$1", 2)

	identityRequest(t, h, http.MethodPut, membershipPath+actor.ID, portalInput{"role": "viewer"}, admin, 200, nil)
	tx = start()
	if _, err := backend.Observe(ctx, tx, order, leases); err == nil {
		t.Fatal("observation retained access after permission revocation")
	}
	if err := backend.Cancel(ctx, tx, order); err != nil {
		t.Fatal(err)
	}
	if err := backend.Cancel(ctx, tx, order); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	assertCount("SELECT count(*) FROM ops_basic_targets WHERE job=$1 AND status='canceled'", 2)
	assertCount("SELECT count(*) FROM ops_basic_jobs WHERE job=$1 AND payload IS NOT NULL", 0)
}

// --- from iac_component_model_install_test.go ---
func TestModelInstallUsesExactOriginActionAndDedicatedTarget(t *testing.T) {
	for _, action := range []string{
		contract.DeployPrefix + "/deployApp",
		contract.GroupPrefix + "/deploy",
		engineeringAPI + "/start/deploy/single",
		engineeringAPI + "/start/start/batch",
		engineeringAPI + "/start/test/single",
	} {
		order := contract.IACInstallOrder{Action: action, ModelJob: "job", ModelTask: "task"}
		if !validIACInstallOrigin(order, contract.ModelInstallIDPrefix+"fixture") ||
			validIACInstallOrigin(order, contract.IACInstallMinionIDPrefix+"fixture") {
			t.Errorf("origin %q did not require its dedicated target", action)
		}
	}
	for _, action := range []string{
		"",
		contract.DeployPrefix + "/deployApp/",
		"/retired/iac/job/create",
		engineeringAPI + "/start/upgrade/batch",
		engineeringAPI + "/start/deploy/other",
		engineeringAPI + "/start/deploy/single/extra",
	} {
		if validModelIACInstallAction(action) {
			t.Errorf("unexpected origin accepted: %q", action)
		}
	}
	order := contract.IACInstallOrder{Action: contract.DeployPrefix + "/deployApp", ModelJob: "job"}
	if validIACInstallOrigin(order, contract.ModelInstallIDPrefix+"fixture") ||
		validIACInstallOrigin(contract.IACInstallOrder{}, contract.ModelInstallIDPrefix+"fixture") ||
		!isIACInstallProvision(contract.ModelInstallIDPrefix+"fixture") {
		t.Fatal("incomplete model origin could fall back to ordinary IaC authorization")
	}
}

func TestModelInstallPlatformClaimDeniesUnboundJobPostgres(t *testing.T) {
	s, handler := projectionServer(t, Options{})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	admin := loginProjectionUser(t, handler, "admin")
	environment := createProjectionEnvironment(t, handler, admin, "Model install claim fixture")
	scope, err := s.OpenEnvironment(ctx, environment)
	if err != nil {
		t.Fatal(err)
	}
	owner := grantProjectionUser(t, handler, admin, environment, "model-install-actor", "admin")
	operator := grantProjectionUser(t, handler, admin, environment, "model-install-operator", "operator")
	const node, name, address, master = "model-install-bound-node", "fixture-host", "192.0.2.30", "192.0.2.40"
	const token = "model-install-platform-fixture-node-token"
	digest := strings.Repeat("a", 64)
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO node_agents(id,project_id,name,environment,address,token_hash)
 VALUES($1,$2,$3,'staging',$4,$5)`, node, environment, name, address, releaseHash([]byte(token))); err != nil {
		t.Fatal(err)
	}
	if _, err := scope.DB.ExecContext(ctx, `INSERT INTO node_salt_masters(endpoint,address,username,secret,properties,creator,updater)
 VALUES('https://192.0.2.40',$1,'fixture','fixture'::bytea,'{}','fixture','fixture')`, master); err != nil {
		t.Fatal(err)
	}
	postAgent := func(path, input string) portalInput {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(input)).WithContext(ctx)
		r.Header.Set("X-Node-ID", node)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		var reply portalInput
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &reply) != nil {
			t.Fatalf("node API %s: HTTP %d, %s", path, w.Code, w.Body)
		}
		return reply
	}
	postAgent(agentproto.ProvisionCandidatePath, `{"version":"1.0.0","sha256":"`+digest+`"}`)
	var databaseNow time.Time
	if err := scope.DB.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&databaseNow); err != nil {
		t.Fatal(err)
	}
	order := contract.IACInstallOrder{Project: environment, App: environment, Actor: owner.ID,
		MasterIP: master, Deadline: databaseNow.Add(time.Minute), Action: contract.DeployPrefix + "/deployApp",
		ModelJob: "fixture-model-root", ModelTask: "fixture-model-child"}
	backend := scope.IACInstallMinionBackend()
	authorize := func(app, actor, action string, expected bool) {
		t.Helper()
		tx, err := scope.DB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		allowed, err := backend.AuthorizeModel(ctx, tx, environment, app, actor, action)
		if err != nil || allowed != expected {
			t.Fatalf("model origin permission: got %t, want %t: %v", allowed, expected, err)
		}
	}
	authorize(environment, owner.ID, order.Action, true)
	authorize(environment, operator.ID, order.Action, false)
	authorize("foreign-app", owner.ID, order.Action, false)
	authorize(environment, owner.ID, "/retired/iac/job/create", false)

	for _, missing := range []string{"modelAction", "modelJob", "modelTask", "private-work", "expired"} {
		t.Run(missing, func(t *testing.T) {
			targetID := contract.ModelInstallIDPrefix + missing
			parentID := "iac-model-parent-" + missing
			target := contract.IACInstallTarget{ID: targetID, Name: name, Address: address}
			enqueue := func(tx *sql.Tx) {
				t.Helper()
				bind, err := backend.AdmitModel(ctx, tx, order, []contract.IACInstallTarget{target})
				if err != nil || bind.Master == "" || bind.Assets[targetID] != "" {
					t.Fatalf("stored-model admission: %+v %v", bind, err)
				}
				parent := portalInput{"id": parentID, "appid": environment, "project": environment, "createdBy": owner.ID,
					"masterIp": master, "masterBinding": bind.Master, "deadline": order.Deadline.UTC().Format(time.RFC3339Nano),
					"executor": contract.IACInstallMinionExecutor, "modelAction": order.Action,
					"modelJob": order.ModelJob, "modelTask": order.ModelTask}
				delete(parent, missing)
				if missing == "expired" {
					parent["deadline"] = databaseNow.Add(-time.Second).UTC().Format(time.RFC3339Nano)
				}
				child := portalInput{"id": targetID, "parentJobId": parentID, "appid": environment, "project": environment,
					"type": "installMinion", "status": "running", "host": name, "hostIp": address, "assetId": ""}
				for kind, doc := range map[string]portalInput{"iac_job_t": parent, "iac_sub_job_t": child} {
					raw, err := json.Marshal(doc)
					if err != nil {
						t.Fatal(err)
					}
					tbl := "deploy_stacks"
					if kind == "iac_sub_job_t" {
						tbl = "deploy_stack_tasks"
					}
					if _, err := tx.ExecContext(ctx, "INSERT INTO "+tbl+"(family,id,payload) VALUES($1,$2,$3)",
						kind, doc["id"], raw); err != nil {
						t.Fatal(err)
					}
				}
			}
			tx, err := scope.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			enqueue(tx)
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if missing == "private-work" {
				// The supervisor starts with a native queue claim. Contention on
				// this environment's model writer lock must roll it back.
				writer, err := scope.DB.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer writer.Rollback()
				if _, err := writer.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended(current_schema() || ':hiops-appmodel',0))"); err != nil {
					t.Fatal(err)
				}
				if result := postAgent(agentproto.ProvisionClaimPath, ""); result["work"] != nil {
					t.Fatal("supervisor leased a model target while its graph was locked")
				}
				var queued bool
				if err := s.DB.QueryRowContext(ctx, `SELECT status='queued' AND lease_hash IS NULL
 FROM node_agent_installs WHERE id=$1`, targetID).Scan(&queued); err != nil || !queued {
					t.Fatalf("busy graph did not leave an unleased queued task: %t %v", queued, err)
				}
				if err := writer.Rollback(); err != nil {
					t.Fatal(err)
				}
			}
			if result := postAgent(agentproto.ProvisionClaimPath, ""); result["work"] != nil {
				t.Fatal("unbound model target obtained a native installation lease")
			}
			expected := "failed"
			if missing == "expired" {
				expected = "expired"
			}
			var state string
			if err := s.DB.QueryRowContext(ctx, `SELECT status FROM node_agent_installs WHERE id=$1
 AND project_id=$2 AND actor=$3 AND action='install'`, targetID, environment, owner.ID).Scan(&state); err != nil ||
				state != expected {
				t.Fatalf("unbound model work did not settle as %q: %q %v", expected, state, err)
			}
		})
	}
}
