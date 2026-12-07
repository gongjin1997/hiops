package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"liveops/internal/legacyconfigcenter"
	"liveops/internal/legacyobject"
)

func csbApplicationFixture(t *testing.T) *csbNativeFixture {
	t.Helper()
	f := newCSBNativeFixture(t)
	f.s.configWorkKey = "0123456789abcdef"
	f.s.parameterApp = "app"
	f.s.authorizeCSBStack = func(_ context.Context, _ *sql.Tx, actor, action string, _ bool) (bool, error) {
		return actor == "local" && action != "", nil
	}
	if _, err := f.s.db.Exec(legacyconfigcenter.Schema + RuntimeWorkSchema + `
 INSERT INTO legacy_config_center_docs(kind,id,payload) VALUES
 ('ops_configlabel_t','config','{"appId":"app"}'),
 ('ops_configparams_t','h','{"lId":"config","type":"string","key":"hostType_compute","value":"VM2;VM1"}'),
 ('ops_configparams_t','stale','{"confId":"config","type":"string","key":"address","value":"old"}'),
 ('ops_configparams_t','current','{"confId":"config","type":"string","key":"address","value":"VM2_hostName/VM1_ip"}'),
 ('ops_configparams_t','wrong-app','{"appId":"other","confId":"config","type":"string","key":"address","value":"foreign"}'),
 ('ops_configparams_t','wrong-label','{"confId":"another","lId":"config","type":"string","key":"address","value":"foreign"}'),
 ('ops_configparams_t','ignore-this','{"confId":"config","type":"pwd","key":"extra","value":"unreadable-but-not-declared"}');
 INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
 ('dp_appmodel_t','model','{"amId":"model","appId":"app","amName":"parent","amType":"app","stepParams":[{"name":"hostType_compute","type":"hosts"},{"name":"address","type":"string"},{"name":"key","type":"pwd"}],"steps":[{"stepType":"app","amId":"child","stepName":"nested"}]}'),
 ('dp_appmodel_t','child','{"amId":"child","appId":"app","amName":"frozen-child","amType":"app","steps":[{"stepType":"startStep","stepName":"start"}]}');
 `); err != nil {
		t.Fatal(err)
	}
	encrypted, err := legacyobject.EncryptValue("secret-at-admission", []byte(f.s.configWorkKey))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.db.Exec(`INSERT INTO legacy_config_center_docs(kind,id,payload) VALUES('ops_configparams_t','p',jsonb_build_object('confId','config','key','key','type','pwd','value',$1::text))`, encrypted); err != nil {
		t.Fatal(err)
	}
	f.spec["orderId"] = "combined"
	f.spec["deployAppId"], f.spec["deployConfId"] = "model", "config"
	return f
}

func TestCSBDeploymentAdmissionRequiresMatchingOwnedConfig(t *testing.T) {
	f := csbApplicationFixture(t)
	for _, mutation := range []struct {
		key   string
		value any
	}{
		{"deployAppId", nil}, {"deployConfId", 42}, {"deployConfId", "absent"}, {"deployAppId", "absent"},
	} {
		old := f.spec[mutation.key]
		f.spec[mutation.key] = mutation.value
		if _, err := f.s.createCSBOrder(f.request, f.spec); err == nil {
			t.Fatal("invalid selection admitted", mutation.key)
		}
		f.spec[mutation.key] = old
	}
	f.s.authorizeCSBStack = func(_ context.Context, _ *sql.Tx, _ string, action string, _ bool) (bool, error) {
		return !strings.Contains(action, "queryConfigs"), nil
	}
	if _, err := f.s.createCSBOrder(f.request, f.spec); err == nil {
		t.Fatal("referenced password admitted without config read grant")
	}
	f.s.authorizeCSBStack = func(context.Context, *sql.Tx, string, string, bool) (bool, error) { return true, nil }
	if _, err := f.s.db.Exec(`UPDATE legacy_config_center_docs SET payload=payload||'{"type":"String"}' WHERE id='current'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.createCSBOrder(f.request, f.spec); err == nil {
		t.Fatal("case-mismatching type accepted")
	}
	if _, err := f.s.db.Exec(`UPDATE legacy_config_center_docs SET payload=payload||'{"type":"string"}' WHERE id='current';
 UPDATE legacy_config_center_docs SET payload=payload||'{"value":"VM3"}' WHERE id='h'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.createCSBOrder(f.request, f.spec); err == nil {
		t.Fatal("missing third machine admitted")
	}
	var count int
	if err := f.s.db.QueryRow(`SELECT count(*) FROM liveops_deployment_doc WHERE family='op_service_t' AND payload->>'orderId'='combined'`).Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}

func TestCSBDeploymentFrozenGraphInputsAndAtomicReceipt(t *testing.T) {
	f := csbApplicationFixture(t)
	ctx := t.Context()
	admitted, err := f.s.createCSBOrder(f.request, f.spec)
	if err != nil {
		t.Fatal(err)
	}
	id := admitted.Fields.string("stackId")
	if _, err := f.s.db.Exec(`UPDATE legacy_config_center_docs SET payload=payload||'{"value":"overwritten"}' WHERE kind='ops_configparams_t';
 UPDATE liveops_deployment_doc SET payload=payload||'{"amName":"changed","steps":[]}' WHERE family='dp_appmodel_t'`); err != nil {
		t.Fatal(err)
	}
	again, err := f.s.createCSBOrder(f.request, f.spec)
	if err != nil || again.Fields.string("stackId") != id {
		t.Fatal("retry changed frozen selection", err)
	}
	hosts := map[string]any{"VM1": map[string]any{"hostName": "b", "ip": "192.0.2.9"}, "VM2": map[string]any{"hostName": "a", "ip": "192.0.2.8"}}
	start := func(commit bool) (string, error) {
		tx, err := f.s.lockWrites(ctx)
		if err != nil {
			return "", err
		}
		defer tx.Rollback()
		order, err := findDocument(ctx, tx, resourceOrderFamily, id, "id", "app", false)
		if err != nil {
			return "", err
		}
		step, err := csbDeploymentTask(ctx, tx, "app", order)
		if step == nil || err != nil {
			return "", errors.New("missing original deployment step")
		}
		if err = f.s.startCSBDeployment(ctx, tx, "app", order, step, hosts, time.Now()); err != nil {
			return "", err
		}
		root := step.string("taskId")
		stored, err := findDocument(ctx, tx, resourceTaskFamily, root, "taskId", "app", false)
		if err != nil {
			return "", err
		}
		job, err := csbDeploymentJob(ctx, tx, "app", order, stored)
		if err != nil || job == nil {
			return "", errors.New("missing owned application job after launch")
		}
		work, ok, err := f.s.readRuntimeWork(ctx, tx, job.string("jobId"), "app")
		if err != nil || !ok {
			return "", errors.New("private inputs missing")
		}
		if work.inputs["address"].string("value") != "a/192.0.2.9" || work.inputs["key"].string("value") != "secret-at-admission" || work.inputs["extra"] != nil {
			return "", errors.New("frozen inputs lost")
		}
		var out []document
		if json.Unmarshal([]byte(work.inputs["hostType_compute"].string("value")), &out) != nil || len(out) != 2 || out[0].string("hostName") != "a" || out[1].string("hostName") != "b" {
			return "", errors.New("VM order mismatch")
		}
		child := job.objects("taskList")[0].string("taskId")
		nested, err := findDocument(ctx, tx, modelJobFamily, child, "jobId", "app", false)
		if err != nil || nested.string("amName") != "frozen-child" || nested.string("pluginType") != csbAppPlugin {
			return "", errors.New("nested template not frozen or worker version not fenced")
		}
		public, _ := json.Marshal([]document{job, nested, stored})
		for _, secret := range []string{"secret-at-admission", "192.0.2.", "overwritten", "snapshot"} {
			if strings.Contains(string(public), secret) {
				return "", errors.New("private job data leaked")
			}
		}
		if commit {
			err = tx.Commit()
		}
		return job.string("jobId"), err
	}
	rolled, err := start(false)
	if err != nil {
		t.Fatal(err)
	}
	if row := f.s.db.QueryRow(`SELECT count(*) FROM liveops_deployment_doc WHERE family='dp_appmodel_job_t'`); row != nil {
		var n int
		if err = row.Scan(&n); err != nil || n != 0 {
			t.Fatal("rolled-back job present", n, err)
		}
	}
	original, err := start(true)
	if err != nil || original == rolled {
		t.Fatal("durable launch", err)
	}
	repeat, err := start(true)
	if err != nil || repeat != original {
		t.Fatal("created another job", err)
	}
	var n int
	if err = f.s.db.QueryRow(`SELECT count(*) FROM liveops_deployment_doc WHERE family='dp_appmodel_job_t' AND coalesce(payload->>'parentId','')=''`).Scan(&n); err != nil || n != 1 {
		t.Fatal("root launches", n, err)
	}
}

func TestCSBDeploymentNodeReceiptsAndTerminalStates(t *testing.T) {
	order := document{"id": "one", "providerJobId": "num", "macNum": "1", "csbActor": "user"}
	id := resourceNetworkID("csb-init-agent-v1", "one", "num")
	order["csbNodeTaskId"] = id
	n := resourceAgentNode{Host: "node", Address: "192.0.2.1", Node: "verified", Instance: "instance", Actor: "user", Work: "check", State: "active", Status: "succeeded", Attempt: 1, Check: 1, Phase: "ready"}
	body := map[string]any{"receipt": "num", "nodes": []resourceAgentNode{n}}
	step := document{"taskId": id, "taskType": "initAgent", "opsId": "one", "createBy": "user", "status": "success", "requiredNodes": "1", "confirmedNodes": "1", "execBody": body}
	if _, ok := csbDeploymentHosts(order, step); !ok {
		t.Fatal("verified host not found")
	}
	n.Actor = "foreign"
	body["nodes"] = []resourceAgentNode{n}
	if _, ok := csbDeploymentHosts(order, step); ok {
		t.Fatal("foreign host accepted")
	}
	for _, state := range []string{"success", "fail", "timeout", "stop"} {
		if got := csbCompletedJobStatus(document{"status": state}); got != state {
			t.Fatal(state, got)
		}
	}
	for _, job := range []document{{"status": "running"}, {"status": "stop", "stopScope": "scheduler"}, {"status": "fail", "runtimeAwaitingReceipt": true}} {
		if got := csbCompletedJobStatus(job); got != "" {
			t.Fatal("provisional result", got)
		}
	}
	if got := csbCompletedJobStatus(document{"status": "stop", "stopScope": "scheduler", "csbOrderDeadline": true}); got != "timeout" {
		t.Fatal(got)
	}
}

func TestCSBArchivedOrderQuerySeparatesComputedAndProvenApp(t *testing.T) {
	db := modelDB(t)
	ctx := t.Context()
	scope := AppDeployESImportScope{App: "local", SourceApps: []string{"original"}}
	hit := func(family, id string, doc document) string {
		raw, err := json.Marshal(document{"_index": family, "_id": id, "_source": doc})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw) + "\n"
	}
	put := func(source string) {
		if _, err := ImportAppDeployES(ctx, db, scope, strings.NewReader(source)); err != nil {
			t.Fatal(err)
		}
	}
	order := document{"appId": "original", "createBy": "actor", "status": "success", "deployAppId": "model", "deployConfId": "label"}
	step := document{"opsId": "archive", "createBy": "actor", "status": "fail", "taskType": "deployApp", "execResult": document{"data": `{"code":"200","jobId":"archived-job","private":"never-public"}`}}
	compute := document{"opsId": "archive", "createBy": "actor", "status": "success", "taskType": "createEC2", "execResult": document{"data": `{"success":true,"result":"cloud-num"}`}}
	put(hit(resourceOrderFamily, "archive", order) + hit(resourceTaskFamily, "cpu", compute) + hit(resourceTaskFamily, "app-task", step))
	r := httptest.NewRequest("POST", ResourceStackPrefix+"/queryService", nil)
	r.Header.Set("appid", "local")
	read := func(kind, want, jobID string) {
		t.Helper()
		out, err := (service{db: db}).queryResourceStack(r, document{"operation": kind, "id": "archive"})
		if err != nil {
			t.Fatal(err)
		}
		data := out.Data.([]document)
		if len(data) != 1 || data[0].string("historicalRecordedStatus") != "success" || data[0].string("status") != want {
			t.Fatalf("%s view = %+v", kind, data)
		}
		if kind == "querytask" {
			found := false
			for _, task := range data[0]["tasks"].([]document) {
				if task.string("taskType") == "deployApp" {
					found = true
					if task.string("historicalRecordedStatus") != "fail" || task.string("status") != want || objectField(task, "execResult").string("jobId") != jobID {
						t.Fatalf("step readback %+v", task)
					}
				}
			}
			if !found {
				t.Fatal("missing historical application step")
			}
		}
		raw, _ := json.Marshal(out.Data)
		if strings.Contains(string(raw), historicalCSBDeployCandidate) || strings.Contains(string(raw), "never-public") {
			t.Fatal("private import evidence exposed")
		}
	}
	read("querybase", "unconfirmed", "")
	read("querytask", "unconfirmed", "")
	put(hit(modelJobFamily, "archived-job", document{"appId": "original", "createBy": "actor", "status": "success", "amId": "model", "regions": "label", "jobName": "OpenService_system", "pluginType": "saltstack"}))
	read("querybase", "success", "")
	read("querytask", "success", "archived-job")
	tree, err := (service{db: db}).queryResourceStack(r, document{"operation": "querytenant", "id": "archive"})
	if err != nil {
		t.Fatal(err)
	}
	branches := tree.Fields["data"].([]document)
	if len(branches) != 2 || branches[1].string("id") != "archived-job" || branches[1].string("status") != "success" {
		t.Fatalf("unverified history tree %+v", branches)
	}
	if _, err := db.Exec(`UPDATE liveops_deployment_doc SET payload=payload||'{"createBy":"someone-else"}' WHERE family='dp_appmodel_job_t' AND id='archived-job'`); err != nil {
		t.Fatal(err)
	}
	read("querytask", "unconfirmed", "")
	var saved string
	if err := db.QueryRow(`SELECT payload->>'status' FROM liveops_deployment_doc WHERE family='op_service_task_t' AND id='app-task'`).Scan(&saved); err != nil || saved != "fail" {
		t.Fatal("archive was mutated during query", saved, err)
	}
}
