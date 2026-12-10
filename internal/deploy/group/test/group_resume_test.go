package group_test

import (
	"fmt"
	"hiops/internal/store"
	"net/http"
	"strings"
	"testing"

	"hiops/internal/deploy/contract"
)

func TestAppModelGroupMapsWaitingOutputs(t *testing.T) {
	db := modelDB(t)
	m := http.NewServeMux()
	registerGroupMux(m, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, m)
	source := call("POST", contract.Prefix+"/save", "owner", `{"amName":"参数来源","amVersion":"1","share":"N","amType":"app",
"steps":[{"stepType":"startStep","stepName":"ready","hostInfos":"${machines}"}]}`, "200").String("data")
	receiver := call("POST", contract.Prefix+"/save", "owner", fmt.Sprintf(`{"amName":"等待方","amVersion":"1","share":"N","amType":"app","steps":[
{"stepType":"sleepStep","stepName":"map","startAmId":%[1]q,"startName":"ready","amName":"参数来源","dependList":[{"dependKey":"switch","mappingKey":"skipFlag"},{"dependKey":"machines","mappingKey":"targets"},{"dependKey":"off","mappingKey":"preserve"},{"dependKey":"absent","mappingKey":"preserve"}]},
{"stepType":"sleepStep","stepName":"next","startAmId":%[1]q,"startName":"ready","amName":"参数来源","skip":"${skipFlag}"},
{"stepType":"sleepStep","stepName":"peer","startAmId":%[1]q,"startName":"ready","amName":"参数来源","skip":"${%[1]s.switch}"},
{"stepType":"sleepStep","stepName":"duplicate-target","startAmId":%[1]q,"startName":"ready","amName":"参数来源","skip":"${preserve}"},
{"stepType":"common","stepName":"wrapper","yamlString":"steps:\n  - stepType: sleepStep\n    stepName: nested-peer\n    amName: source\n    startAmId: %[1]s\n    startName: ready\n    skip: ${%[1]s.switch}\n"}]}`, source), "200").String("data")
	group := call("POST", contract.GroupPrefix+"/save", "owner", fmt.Sprintf(`{"groupName":"回执映射","groupVersion":"1","serviceName":"service","microService":"app","amMembers":[{"amId":%q,"aliaName":"receiver"},{"amId":%q,"aliaName":"source"}]}`, receiver, source), "200")
	id := group.String("data")
	if id == "" {
		id = call("POST", contract.GroupPrefix+"/query", "owner", `{"groupName":"回执映射"}`, "200").Objects("data")[0].String("id")
	}
	deploy := fmt.Sprintf(`{"groupId":%q,"jobName":"映射运行","timeout":30,"inputParams":[
{"key":"switch","type":"string","value":"true"},{"key":"skipFlag","type":"string","value":"false"},
{"key":"%s.switch","type":"string","value":"false"},{"key":"off","type":"string","value":"false"},{"key":"preserve","type":"string","value":"true"},
{"key":"machines","type":"hosts","value":[{"hostName":"fixture-host-a"},{"hostName":"fixture-host-a"},{"hostName":"fixture-host-b"}]}]}`, id, source)
	call("POST", contract.GroupPrefix+"/deploy", "other", deploy, "201")
	run := contract.ObjectField(call("POST", contract.GroupPrefix+"/deploy", "owner", deploy, "200"), "data")
	if run.String("status") != "success" {
		t.Fatal(run)
	}
	jobID := run.Objects("groupMembers")[0].String("jobId")
	var task, skipped, display string
	err := db.QueryRow(`SELECT
 (SELECT t.payload->>'execBody' FROM `+store.LegacyTablePrefix+`deployment_doc t WHERE t.family=$1 AND t.payload->>'jobId'=$3 AND t.payload->>'taskName'='map'),
 (SELECT l.payload#>>'{execResult,0,msg}' FROM `+store.LegacyTablePrefix+`deployment_doc l JOIN `+store.LegacyTablePrefix+`deployment_doc t ON t.id=l.payload->>'taskId'
  WHERE t.family=$1 AND l.family=$2 AND t.payload->>'jobId'=$3 AND t.payload->>'taskName'='next'),
 (SELECT payload->>'inputParams' FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$4 AND id=$3)`, contract.TaskFamily, contract.TaskLogFamily, jobID, contract.ModelJobFamily).Scan(&task, &skipped, &display)
	if err != nil || skipped != "skip=true,步骤跳过" || !strings.Contains(task, source) || !strings.Contains(task, "dependList") ||
		!strings.Contains(display, `"mapped": true`) || !strings.Contains(display, "targets") || strings.Contains(display, "fixture-host-") ||
		strings.Contains(display, `"value"`) {
		t.Fatalf("waiting or redaction receipt incorrect: task=%s skipped=%s params=%s (%v)", task, skipped, display, err)
	}
	for _, name := range []string{"peer", "duplicate-target"} {
		var message string
		err := db.QueryRow(`SELECT l.payload#>>'{execResult,0,msg}' FROM `+store.LegacyTablePrefix+`deployment_doc t
 JOIN `+store.LegacyTablePrefix+`deployment_doc l ON l.family=$1 AND l.payload->>'taskId'=t.id
 WHERE t.family=$2 AND t.payload->>'jobId'=$3 AND t.payload->>'taskName'=$4`, contract.TaskLogFamily, contract.TaskFamily, jobID, name).Scan(&message)
		if err != nil || message != "skip=true,步骤跳过" {
			t.Errorf("%s received %q (%v)", name, message, err)
		}
	}
	var nested string
	err = db.QueryRow(`SELECT l.payload#>>'{execResult,0,msg}' FROM `+store.LegacyTablePrefix+`deployment_doc j
 JOIN `+store.LegacyTablePrefix+`deployment_doc t ON t.family=$1 AND t.payload->>'jobId'=j.id
 JOIN `+store.LegacyTablePrefix+`deployment_doc l ON l.family=$2 AND l.payload->>'taskId'=t.id
 WHERE j.family=$3 AND j.payload->>'parentId'=$4 AND t.payload->>'taskName'='nested-peer'`,
		contract.TaskFamily, contract.TaskLogFamily, contract.ModelJobFamily, jobID).Scan(&nested)
	if err != nil || nested != "skip=true,步骤跳过" {
		t.Fatalf("nested group control lost the parent model references: %q (%v)", nested, err)
	}
}

func TestAppModelStoppedHistoricalGroupResumesFromReceipts(t *testing.T) {
	db := modelDB(t)
	router := func() *http.ServeMux {
		m := http.NewServeMux()
		registerGroupMux(m, db, func(h http.Handler) http.Handler { return h }, nil)
		return m
	}
	call := appDeployFixture(t, router())
	if _, err := db.Exec(`INSERT INTO ` + store.LegacyTablePrefix + `deployment_doc(family,id,payload) VALUES
('dp_appmodelgroupjob_t','history','{"appId":"owner","jobName":"old-group","status":"running","groupMembers":[{"jobName":"old-receiver","status":"running"},{"jobName":"old-source","status":"success"}]}'),
('dp_appmodel_t','receiver-model','{"appId":"owner","assAmIds":["source-model"]}'),
('dp_appmodel_job_t','receiver','{"appId":"owner","amId":"receiver-model","jobName":"old-receiver","groupId":"old-group","status":"running","taskList":[{"taskType":"sleepStep","taskId":"waiting"},{"taskType":"sleepStep","taskId":"mapped-skip"},{"taskType":"sleepStep","taskId":"peer-skip"}]}'),
('dp_appmodel_job_t','source','{"appId":"owner","amId":"source-model","jobName":"old-source","groupId":"old-group","status":"success","endDate":"completed","taskList":[{"taskType":"startStep","taskId":"emitted"}],"inputParams":[{"key":"flag","type":"string","value":"true"}]}'),
('dp_appmodel_task_t','emitted','{"appId":"owner","jobId":"source","taskType":"startStep","taskName":"ready","status":"success","endDate":"completed"}'),
('dp_appmodel_task_t','waiting','{"appId":"owner","jobId":"receiver","taskType":"sleepStep","taskName":"wait","status":"running","execBody":{"startAmId":"source-model","startName":"ready","dependList":[{"dependKey":"flag","mappingKey":"skipFlag"}]}}'),
('dp_appmodel_task_t','mapped-skip','{"appId":"owner","jobId":"receiver","taskType":"sleepStep","taskName":"skip","status":"create","execBody":{"startAmId":"unavailable","startName":"ready","skip":"${skipFlag}"}}'),
('dp_appmodel_task_t','peer-skip','{"appId":"owner","jobId":"receiver","taskType":"sleepStep","taskName":"peer","status":"create","execBody":"{\"startAmId\":\"unavailable\",\"startName\":\"ready\",\"skip\":\"${source-model.flag}\"}"}'),
('dp_appmodel_tasklog_t','emitted-log','{"appId":"owner","taskId":"emitted","status":"success","execResult":[{"msg":"persisted ready"}]}'),
('dp_appmodelgroupjob_t','missing','{"appId":"owner","jobName":"missing-group","status":"stop","groupMembers":[{"jobId":"missing-job","status":"stop"}]}'),
('dp_appmodel_job_t','missing-job','{"appId":"owner","amId":"missing-model","groupId":"missing","status":"stop","taskList":[{"taskType":"sleepStep","taskId":"unconfirmed"}]}'),
('dp_appmodel_task_t','unconfirmed','{"appId":"owner","jobId":"missing-job","taskType":"sleepStep","status":"stop","execBody":{"startAmId":"source-model","startName":"ready"}}')`); err != nil {
		t.Fatal(err)
	}
	call("POST", contract.GroupPrefix+"/stop/history", "owner", "", "200")
	const resume = contract.DeployPrefix + "/modifyJobStatus"
	const request = `{"jobId":"receiver","newStatus":"running"}`
	call = appDeployFixture(t, router()) // No process-memory state survives.
	call("POST", resume, "foreign", request, "201")
	call("POST", resume, "owner", `{"jobId":"missing-job","newStatus":"running"}`, "201")
	call("POST", resume, "owner", request, "200")
	call("POST", resume, "owner", request, "201")
	for _, entry := range []struct{ id, status string }{{"history", "success"}, {"source", "success"}, {"receiver", "success"}, {"waiting", "success"}, {"mapped-skip", "success"}, {"missing", "stop"}, {"unconfirmed", "stop"}} {
		var state string
		if err := db.QueryRow("SELECT payload->>'status' FROM "+store.LegacyTablePrefix+"deployment_doc WHERE id=$1", entry.id).Scan(&state); err != nil || state != entry.status {
			t.Fatalf("%s: %s (%v)", entry.id, state, err)
		}
	}
	var emittedCount int
	var preserved, skipped string
	err := db.QueryRow(`SELECT
 (SELECT count(*) FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND payload->>'taskId'='emitted'),
 (SELECT payload->>'endDate' FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$2 AND id='emitted'),
 (SELECT payload#>>'{execResult,0,msg}' FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND payload->>'taskId'='mapped-skip')`, contract.TaskLogFamily, contract.TaskFamily).Scan(&emittedCount, &preserved, &skipped)
	if err != nil || emittedCount != 1 || preserved != "completed" || skipped != "skip=true,步骤跳过" {
		t.Fatalf("working from saved receipts: %d %q %q (%v)", emittedCount, preserved, skipped, err)
	}
	var peer string
	if err := db.QueryRow(`SELECT (payload->>'execBody')::jsonb->>'skip' FROM `+store.LegacyTablePrefix+`deployment_doc
 WHERE family=$1 AND id='peer-skip' AND payload->>'status'='success'`, contract.TaskFamily).Scan(&peer); err != nil || peer != "true" {
		t.Fatalf("historical string execution body lost its group decision: %q (%v)", peer, err)
	}
}
