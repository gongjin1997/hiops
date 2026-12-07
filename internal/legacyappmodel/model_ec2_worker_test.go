package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestModelEC2OriginalParametersAcrossUpgrade(t *testing.T) {
	model := document{"steps": []any{
		map[string]any{"stepType": "createHedsEC2", "stepName": "计算", "outParam": "servers", "ec2TempId": "owned", "hostNumber": "1", "isE4x": false},
		map[string]any{"stepType": "createCloudDns", "stepName": "解析", "records": "${servers_ip}"},
		map[string]any{"stepType": "newCreateHedsEC2", "stepName": "内联", "outParam": "more", "isE4X": false, "flavor": "existing"},
	}, "stepParams": []any{
		map[string]any{"name": "servers_ip", "type": "string", "desc": "[解析]步骤使用参数."},
		map[string]any{"name": "servers_hostName", "type": "string", "desc": "人工声明", "value": "preserve"},
	}}
	normalizeStackDeclarations(model)
	seen := map[string]document{}
	for _, p := range model.objects("stepParams") {
		seen[p.string("name")] = p
	}
	if seen["servers_ip"] != nil || seen["servers_hostName"].string("value") != "preserve" || seen["number"] == nil ||
		seen["appid"] == nil || seen["project_id"] == nil || seen["flavor"] != nil || seen["volumes"] != nil {
		t.Fatal("generated and authored parameters were not separated", seen)
	}
	previous, _ := json.Marshal(model)
	normalizeStackDeclarations(model)
	next, _ := json.Marshal(model)
	if string(previous) != string(next) {
		t.Fatal("normalization changed the existing declaration twice")
	}
}

func TestModelEC2ReceiptOwnershipRollsBackWholeConflict(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(ELBCreateReceiptSchema); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	site := &ModelEC2Provider{cloud: &CloudRuntime{endpoint: "https://cloud.example.test/runtime"}}
	claim := func(owner string, items []document, want bool) {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		ok, err := claimModelComputeIDs(ctx, tx, site, owner, runtimeWork{appID: owner, jobID: "job-" + owner}, runtimeModelEC2Step{ReceiptID: "receipt-" + owner, SentAttempt: "attempt-" + owner}, "task-"+owner,
			document{"appid": "cloud-app", "account": "account"}, items)
		if err != nil || ok != want {
			t.Fatalf("owner %s accepted=%t err=%v", owner, ok, err)
		}
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	first := document{"id": "instance-one", "job_id": "vendor-job"}
	second := document{"id": "instance-two", "job_id": "vendor-job"}
	claim("first", []document{first, second}, true)
	claim("first", []document{first, second}, true)
	fresh := document{"id": "instance-new", "job_id": "new-job"}
	claim("bad", []document{fresh, first}, false)
	var count int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM liveops_elb_resource_owner").Scan(&count); err != nil || count != 3 {
		t.Fatal("partial tentative keys survived", count, err)
	}
	claim("proper", []document{fresh}, true)
}

func TestModelEC2RejectsContradictoryReceiptFields(t *testing.T) {
	profile := document{"appid": "expected-app", "projectId": "expected-project", "account": "expected-account"}
	for _, field := range []string{"appid", "appId", "projectId", "project_id", "account", "jobid", "id", "instance_id"} {
		reply := document{"data": map[string]any{"data": map[string]any{"attributes": map[string]any{field: "foreign"}}}}
		if modelEC2ReplyMatches(reply, profile, "my-job", "my-instance") {
			t.Fatalf("accepted contradictory %s", field)
		}
	}
	if modelEC2JobIDMatches(document{"data": map[string]any{"data": map[string]any{"id": "foreign"}}}, "my-job") {
		t.Fatal("status of another job was accepted")
	}
	if !modelEC2ReplyMatches(document{}, profile, "my-job", "my-instance") || !modelEC2JobIDMatches(document{}, "my-job") {
		t.Fatal("original response with no explicit echo rejected")
	}
}

func TestModelEC2TimeoutPreservesAcceptedIDs(t *testing.T) {
	for _, driver := range []string{modelEC2Plugin, modelInstallPlugin} {
		t.Run(driver, func(t *testing.T) { checkModelEC2TimeoutPreservesAcceptedIDs(t, driver) })
	}
}

func checkModelEC2TimeoutPreservesAcceptedIDs(t *testing.T, driver string) {
	t.Helper()
	ctx := t.Context()
	db := modelDB(t)
	if _, err := db.Exec(RuntimeWorkSchema); err != nil {
		t.Fatal(err)
	}
	site := &ModelEC2Provider{app: "app", binding: "bound", cloud: &CloudRuntime{}}
	s := service{db: db, provider: (*Provider)(nil).WithModelEC2Provider("env", "app", site, false), credentialKey: strings.Repeat("67", 32),
		authorizeCSBStack: func(context.Context, *sql.Tx, string, string, bool) (bool, error) { return true, nil }}
	now := time.Now().Truncate(time.Second)
	task := document{"appId": "app", "taskId": "task", "jobId": "job", "taskType": "createHedsEC2", "startDate": now.Add(-time.Minute).Format(timeFormat), "timeOut": "5", "status": "running", "execBody": "{}"}
	job := document{"jobId": "job", "appId": "app", "status": "running", "createBy": "actor", "pluginType": driver, "runtimeGlobalWork": true}
	row := document{"id": "reserved", "createdBy": "actor", "appId": "app", "taskId": "task", "modelJobId": "job", "modelBinding": "bound", "executor": modelEC2Executor, "providerPhase": "provision", "ec2List": []document{{"id": "known", "job_id": "known-job"}}}
	step := runtimeModelEC2Step{Spec: document{"stepType": "createHedsEC2"}, ReceiptID: "reserved", ProfileHash: modelEC2ProfileHash(row)}
	work := runtimeWork{jobID: "job", appID: "app", actor: "actor", binding: "model-ec2:bound", action: DeployPrefix + "/deployApp", modelEC2Binding: "bound", modelEC2Steps: map[string]runtimeModelEC2Step{"task": step}}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, o := range []struct {
		family, id string
		doc        document
	}{{modelJobFamily, "job", job}, {taskFamily, "task", task}, {ec2TaskFamily, "reserved", row}} {
		if err := saveDocument(ctx, tx, o.family, o.id, o.doc); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.createRuntimeWork(ctx, tx, work); err != nil {
		t.Fatal(err)
	}
	call := deploymentStepCall{app: "app", job: "job", task: "task", actor: "actor", binding: work.binding, item: 1}
	if err := s.prepareDeploymentAttempt(ctx, tx, work, &call, document{"receiptId": "reserved"}, task, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	state, out, err := s.claimModelEC2(ctx, tx, "app", "task", job, task, nil, now)
	read, found, e := s.readRuntimeWork(ctx, tx, "job", "app")
	if err != nil || e != nil || state != "timeout" || out != nil || !found || !read.pendingTask.Valid || read.pendingAttempt.String != call.attempt ||
		job["runtimeAwaitingReceipt"] != true {
		t.Fatal(state, out, err, e, "missing accepted work")
	}
}
