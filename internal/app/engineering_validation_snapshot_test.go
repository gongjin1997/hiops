package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"hiops/internal/delivery"
	"hiops/internal/iacprovider"
	"hiops/internal/store"
)

func TestEngineeringValidationApplicationOverlayAndLease(t *testing.T) {
	key := strings.Repeat("49", 32)
	s, handler := projectionServer(t, Options{Delivery: delivery.Options{CredentialKey: key}})
	admin := loginProjectionUser(t, handler, "admin")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := s.DB.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO legacy_deploy_project(id,name,type,version) VALUES('timing','测试','deploy','1');
INSERT INTO legacy_deploy_progress(id,deploy_preparation) VALUES('timing','{"8":{"templateList":[
 {"id":"application","name":"Application","appid":"main","deployType":"appDeploy","mapping":"M","status":"inImport","note":"private-selection-note"},
 {"id":"second","name":"Second","appid":"main","deployType":"appDeploy","mapping":"M","status":"success"}]}}');
INSERT INTO ` + store.LegacyTablePrefix + `deployment_doc(family,id,payload) VALUES ('dp_appmodel_t','application',
 '{"appId":"main","stepParams":[{"name":"removed"},{"name":"overlaid"},{"name":"new_arg"},{"name":"secret"}]}');
INSERT INTO legacy_deploy_parameter_version(id,key_name,key_value,mapping,parameter_type,appid,version_tag,version_time) VALUES
 ('removed','removed','accepted-before-delete','M','service','main','last',1),
 ('overlaid','overlaid','accepted-before-edit','M','service','main','last',1),
 ('global','overlaid','lost-global',NULL,'global','main','last',1)`)
	exec(`INSERT INTO legacy_deploy_config(id,type,key_name,value) VALUES('timing-encryption','data','parameter.version.encrypt.keyword','secret')`)
	var created portalInput
	identityRequest(t, handler, http.MethodPost, delivery.ParameterPrefix+"/create/project/service",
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
	var job engineeringTemplateWork
	var meta string
	err := s.DB.QueryRow(`SELECT project,entry_key,signature,actor,validation_inputs,requested::text FROM `+store.LegacyTablePrefix+`engineering_template_work
 WHERE entry_key='application' AND state='snapshot_queued'`).Scan(&job.project, &job.key, &job.signature, &job.actor, &job.snapshot, &meta)
	if err != nil || len(job.snapshot) < 2 || job.snapshot[0] != validationInstallationKey || bytes.Contains(job.snapshot, []byte("accepted-before-delete")) ||
		strings.Contains(meta, "private-selection-note") || strings.Contains(meta, "private-input-value") {
		t.Fatal("queue should have an authenticated snapshot and only the validation fields", err)
	}
	changed := job
	changed.key = "second"
	if _, err := s.capturedValidationInputs(t.Context(), changed); err == nil {
		t.Fatal("a different template opened the stored inputs")
	}
	exec(`UPDATE legacy_deploy_parameter_version SET key_value='live-owner-value' WHERE id='overlaid';
DELETE FROM legacy_deploy_parameter_version WHERE id='removed' OR key_name='secret';
INSERT INTO legacy_deploy_parameter_version(id,key_name,key_value,mapping,parameter_type,appid,version_tag,version_time)
 VALUES('later','new.arg','live-other-mapping','other','service','main','last',1)`)
	identityRequest(t, handler, http.MethodPost, submit, []string{"application"}, admin, 200, &accepted)
	if !strings.Contains(portalText(accepted, "data"), "异步校验0个") {
		t.Fatal(accepted)
	}
	exec(`UPDATE ` + store.LegacyTablePrefix + `engineering_template_work SET state='snapshot_running',lease='expired-worker',expires=now()-interval '2 seconds'
 WHERE entry_key='application'`)
	// A stale worker cannot erase the new owner's encrypted inputs or receipt.
	old := job
	old.operation, old.lease = "validate", "another-lease"
	if done, e := s.finishEngineeringTemplate(t.Context(), old, "done", portalInput{"status": "error"}); done || e != nil {
		t.Fatal("stale completion changed the queue", e)
	}
	for range 2 {
		if done, e := s.processEngineeringTemplates(t.Context()); !done || e != nil {
			t.Fatal("could not process the queued validations", e)
		}
	}
	var raw []byte
	var cleared bool
	err = s.DB.QueryRow(`SELECT result,validation_inputs IS NULL FROM `+store.LegacyTablePrefix+`engineering_template_work WHERE entry_key='application' AND state='done'`).Scan(&raw, &cleared)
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
			counts[i], errs[i] = s.queueEngineeringTemplateValidations(t.Context(), engineeringProjectTemplate{id: "timing"}, "initial-admin", []string{"application"})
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
	otherKey := s.options
	otherKey.Delivery.CredentialKey = strings.Repeat("81", 32)
	restarted, err := New(t.Context(), s.DB, otherKey)
	if err != nil {
		t.Fatal(err)
	}
	if done, err := restarted.processEngineeringTemplates(t.Context()); !done || err != nil {
		t.Fatal("key mismatch did not produce a terminal receipt", done, err)
	}
	var failure string
	if err := s.DB.QueryRow(`SELECT result->>'message' FROM ` + store.LegacyTablePrefix + `engineering_template_work
 WHERE entry_key='application' AND result->>'status'='error' AND validation_inputs IS NULL`).Scan(&failure); err != nil || !strings.Contains(failure, "参数快照") {
		t.Fatal("a changed deployment key substituted fresh values", err)
	}
}

func TestEngineeringValidationBatchPreservesLegacyRows(t *testing.T) {
	s, _ := projectionServer(t, Options{})
	_, err := s.DB.Exec(`INSERT INTO legacy_deploy_project(id,name,version,type) VALUES('batch','批量','1','deploy');
 INSERT INTO legacy_deploy_progress(id,deploy_preparation)
 SELECT 'batch',jsonb_build_object('8',jsonb_build_object('templateList',
   jsonb_agg(jsonb_build_object('id',i::text,'deployType','iac','mapping','empty'))))::text
 FROM generate_series(1,130) i;
 INSERT INTO ` + store.LegacyTablePrefix + `engineering_template_work(project,operation,entry_key,requested,signature,actor,state)
 VALUES('batch','validate','1','{"id":"1","version":"old","deployType":"iac"}','old-signature','initial-admin','queued')`)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i := 1; i <= 130; i++ {
		ids = append(ids, strconv.Itoa(i))
	}
	project := engineeringProjectTemplate{id: "batch"}
	n, err := s.queueEngineeringTemplateValidations(t.Context(), project, "initial-admin", ids)
	if err != nil || n != 129 {
		t.Fatalf("bulk accepted %d (%v)", n, err)
	}
	var modern, old, unique int
	err = s.DB.QueryRow(`SELECT count(*) FILTER(WHERE state='snapshot_queued' AND validation_inputs IS NOT NULL),
 count(*) FILTER(WHERE state='queued' AND signature='old-signature' AND validation_inputs IS NULL),
 count(DISTINCT validation_inputs) FROM `+store.LegacyTablePrefix+`engineering_template_work WHERE project='batch'`).Scan(&modern, &old, &unique)
	if err != nil || modern != 129 || unique != 129 || old != 1 {
		t.Fatalf("new=%d legacy=%d distinct=%d (%v)", modern, old, unique, err)
	}
	if err := s.clearEngineeringTemplateValidation(t.Context(), project, "initial-admin"); err != nil {
		t.Fatal(err)
	}
}

func TestEngineeringValidationReadsGlobalsAfterDetailAndRechecksPermission(t *testing.T) {
	db := environmentTestDB(t)
	var details atomic.Int32
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rest/v2/template/detail" {
			t.Errorf("deploy-type project made unexpected provider call %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		details.Add(1)
		if _, err := db.Exec("UPDATE legacy_deploy_parameter_version SET key_value='changed-during-detail' WHERE id='live'"); err != nil {
			t.Error(err)
			http.Error(w, "fixture database error", 500)
			return
		}
		_, _ = w.Write([]byte(`{"code":"200","data":{"content":{"metadata":{"name":"old-template"},"spec":{"use":"${region} ${edition}"}}}}`))
	}))
	defer provider.Close()
	upstream, err := iacprovider.New(provider.URL, "fixture-check")
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, IaCProvider: upstream})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	operator := grantProjectionUser(t, h, admin, "main", "template-operator", "operator")
	session := loginProjectionUser(t, h, operator.Username)
	_, err = db.Exec(`INSERT INTO legacy_deploy_project(id,name,version,type) VALUES('remote-job','remote','v1','deploy');
 INSERT INTO legacy_deploy_progress(id,deploy_preparation) VALUES('remote-job','{"8":{"templateList":[{"id":"external","name":"remote","version":"v1","mapping":"site","deployType":"iac"}]}}');
 INSERT INTO legacy_deploy_parameter_version(id,key_name,key_value,version_tag,parameter_type,appid,mapping,version_time)
 VALUES('live','region','before-detail','last','global','main',NULL,1),('captured','edition','at-acceptance','last','service','main','site',1)`)
	if err != nil {
		t.Fatal(err)
	}
	submit := func() {
		t.Helper()
		var out portalInput
		identityRequest(t, h, "POST", engineeringTemplatePrefix+"/validate/async?projectId=remote-job", []string{"external"}, session, 200, &out)
		if out["code"] != "200" || !strings.Contains(portalText(out, "data"), "异步校验1个") {
			t.Fatal(out)
		}
	}
	receipt := func() portalInput {
		t.Helper()
		done, err := s.processEngineeringTemplates(t.Context())
		if err != nil || !done {
			t.Fatal(done, err)
		}
		var raw []byte
		if err := db.QueryRow(`SELECT result FROM ` + store.LegacyTablePrefix + `engineering_template_work WHERE entry_key='external'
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
	if _, err := db.Exec("UPDATE legacy_deploy_parameter_version SET key_value='after-acceptance' WHERE id='captured'"); err != nil {
		t.Fatal(err)
	}
	first := receipt()
	values := mapField(mapField(mapField(first, "result"), "parameterCheckResult"), "normalMap")
	if first["status"] != "success" || values["edition"] != "at-acceptance" || values["region"] != "changed-during-detail" || details.Load() != 1 {
		t.Fatal("global read did not follow remote detail, or acceptance inputs changed", first["status"])
	}
	submit()
	// Route permission changes after acceptance, while the actor retains an
	// active operator membership. Corrupt the envelope as a check on ordering.
	_, err = db.Exec(`WITH p AS (INSERT INTO `+store.LegacyTablePrefix+`access_permissions(env,code,name,creator,updater)
 VALUES('main','snapshot.read','校验','initial-admin','initial-admin') RETURNING id)
 INSERT INTO `+store.LegacyTablePrefix+`access_rules(env,method,uri,perm_id,creator,updater)
 SELECT 'main','POST',$1,id,'initial-admin','initial-admin' FROM p`, engineeringTemplatePrefix+"/validate/async")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE ` + store.LegacyTablePrefix + `engineering_template_work SET validation_inputs=decode('00','hex') WHERE entry_key='external'`); err != nil {
		t.Fatal(err)
	}
	denied := receipt()
	if denied["status"] != "error" || !strings.Contains(portalText(denied, "message"), "权限已撤销") || details.Load() != 1 {
		t.Fatal("revoked action read the input snapshot or reached the provider", denied["status"], denied["message"])
	}
	// A former worker can finish after deletion of the project and its queue.
	if _, err = db.Exec("DELETE FROM legacy_deploy_progress WHERE id='remote-job'"); err != nil {
		t.Fatal(err)
	}
	done, err := s.finishEngineeringTemplate(t.Context(), engineeringTemplateWork{project: "remote-job", operation: "validate", key: "external", lease: "stale"}, "done", portalInput{"status": "success"})
	if done || err != nil {
		t.Fatalf("late receipt after deletion: %v %v", done, err)
	}
}
