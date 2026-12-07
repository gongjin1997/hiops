package legacyappmodel

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestAppModelRuntimePlanPublishesOnlyPendingReceipts(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(RuntimeWorkSchema); err != nil {
		t.Fatal(err)
	}
	remote, err := NewRuntimeGlobalParameterProvider("env", RuntimeGlobalParameterConfig{
		Endpoint: "https://pending-runtime-fixture.invalid/registered",
		LocalApp: "owner", TargetApp: "external-app", ProviderApp: "service-app", SetKey: "fixture-op",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var p *Provider
	p = p.WithRuntimeGlobalParameterProvider(remote)
	var actions []string
	credentialKey := strings.Repeat("01", 32)
	allowed := true
	mux := http.NewServeMux()
	RegisterWithStorageSources(mux, db, func(h http.Handler) http.Handler { return h }, nil, p, StorageSources{
		CredentialKey: credentialKey,
		AuthorizeRuntimeWrite: func(_ context.Context, _ *sql.Tx, actor, action string) (bool, error) {
			if actor != "trusted-account" {
				t.Error("runtime submission did not use authenticated caller")
			}
			actions = append(actions, action)
			return allowed, nil
		},
	})
	call := appDeployFixture(t, mux)
	const runtimeSteps = `
[{"stepType":"syncIacConfigs","stepName":"同步","configs":[
{"key":"out.first","inputParam":"source","appid":"external-app","description":"","encrypt":false,"value":"ignore-client-fixture"},
{"key":"out.second","inputParam":"not-yet-available"}]},
{"stepType":"startStep","stepName":"仅在同步后"}]`
	model := func(name, steps string) string {
		t.Helper()
		return call("POST", Prefix+"/save", "owner", fmt.Sprintf(`{"amName":%q,"amVersion":"1","share":"N","amType":"app","steps":%s}`, name, steps), "200").string("data")
	}
	runModel := func(id, name, code string) string {
		t.Helper()
		return call("POST", DeployPrefix+"/deployApp", "owner", fmt.Sprintf(`{"amId":%q,"jobName":%q,"regions":"default","timeOut":"30",
"actor":"forged","binding":"forged","action":"/forged",
"inputParams":[{"key":"source","type":"string","value":"private-source-fixture"}]}`, id, name), code).string("jobId")
	}
	modelID := model("需要真实原 Runtime", runtimeSteps)
	allowed = false
	runModel(modelID, "拒绝作业", "201")
	allowed = true
	foreign := model("禁止的远端应用", strings.Replace(runtimeSteps, "external-app", "other-app", 1))
	runModel(foreign, "越域作业", "201")
	id := runModel(modelID, "待执行作业", "200")
	if id == "" {
		t.Fatal("admitted work did not return job ID")
	}

	checkJob := func(jobID string, count int) []document {
		t.Helper()
		var jobRaw []byte
		if err := db.QueryRow(`SELECT payload FROM liveops_deployment_doc WHERE family=$1 AND id=$2`, modelJobFamily, jobID).Scan(&jobRaw); err != nil {
			t.Fatal(err)
		}
		job, err := decodeDocument(jobRaw)
		if err != nil || job["runtimeGlobalWork"] != true || job.string("pluginType") != "local-runtime" ||
			job.string("status") != "create" || job["startDate"] != nil || job["endDate"] != nil ||
			strings.Contains(string(jobRaw), "private-source-fixture") || strings.Contains(string(jobRaw), "forged") {
			t.Fatal("public job exposed input, accepted spoofed fields, or claimed an execution state")
		}
		refs := job.objects("taskList")
		if len(refs) != count {
			t.Fatalf("job has %d steps, expected %d", len(refs), count)
		}
		return refs
	}
	checkTask := func(taskID string) document {
		t.Helper()
		var pending bool
		var logs int
		var raw string
		err := db.QueryRow(`SELECT payload->>'status'='create' AND payload->>'endDate' IS NULL AND payload->>'startDate' IS NULL,
 payload->>'execBody', (SELECT count(*) FROM liveops_deployment_doc l WHERE family=$3 AND l.payload->>'taskId'=$2)
 FROM liveops_deployment_doc WHERE family=$1 AND id=$2`, taskFamily, taskID, taskLogFamily).Scan(&pending, &raw, &logs)
		if err != nil || !pending || logs != 0 || strings.Contains(raw, "fixture") {
			t.Fatalf("task exists=%t pending=%t initial logs=%d; expected an unexecuted task", err == nil, pending, logs)
		}
		body, err := decodeDocument([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	refs := checkJob(id, 2)
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	work, found, err := (service{credentialKey: credentialKey}).readRuntimeWork(t.Context(), tx, id, "owner")
	if err != nil || !found || work.inputs["source"].string("value") != "private-source-fixture" ||
		work.action != DeployPrefix+"/deployApp" || work.actor != "trusted-account" ||
		work.binding != p.RuntimeGlobalParameterBinding("owner") || len(work.inputs) != 1 {
		t.Fatal("private inputs were not bound to the real application, action and actor")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	first := checkTask(refs[0].string("taskId"))
	configs := first.objects("configs")
	if first.string("stepType") != "syncIacConfigs" || len(configs) != 2 || configs[0]["encrypt"] != false ||
		configs[0]["description"] != "" || configs[0]["value"] != nil || configs[1].string("inputParam") != "not-yet-available" {
		t.Fatal("ordered runtime work lost its original non-sensitive parameters")
	}
	checkTask(refs[1].string("taskId"))

	ready := model("同组纯控制", `[{"stepType":"startStep","stepName":"ready"}]`)
	wrapped := fmt.Sprintf(`{"steps":[{"stepType":"sleepStep","stepName":"receive","startAmId":%q,
"startName":"ready","amName":"provider","skip":%q}]}`, ready, "$"+"{skip}")
	receiver := model("同组原表达式", fmt.Sprintf(`[{"stepType":"common","stepName":"组合子作业","yamlString":%q}]`, wrapped))
	call("POST", GroupPrefix+"/save", "owner", fmt.Sprintf(`{"groupName":"真实待执行组","groupVersion":"1","serviceName":"service","microService":"app",
"amMembers":[{"amId":%q,"aliaName":"writer"},{"amId":%q,"aliaName":"receiver"},{"amId":%q,"aliaName":"signal"}]}`, modelID, receiver, ready), "200")
	group := call("POST", GroupPrefix+"/query", "owner", `{"groupName":"真实待执行组"}`, "200").objects("data")[0]
	run := objectField(call("POST", GroupPrefix+"/deploy", "owner", fmt.Sprintf(`{"groupId":%q,"jobName":"待执行的组","timeout":30,
"inputParams":[{"key":"source","type":"string","value":"private-source-fixture"},{"key":"skip","type":"string","value":"true"}]}`, group.string("id")), "200"), "data")
	members := run.objects("groupMembers")
	if run.string("status") != "create" || run.string("endTime") != "" || len(members) != 3 {
		t.Fatal("the group reported a terminal outcome before its work was claimed")
	}
	receiverRefs := checkJob(members[1].string("jobId"), 1)
	child := receiverRefs[0].string("taskId")
	childRefs := checkJob(child, 1)
	wait := checkTask(childRefs[0].string("taskId"))
	var privateCount int
	if err := db.QueryRow(`SELECT count(*) FROM liveops_appmodel_runtime_work
 WHERE job_id IN ($1,$2,$3,$4) AND app_id='owner' AND action=$5`,
		members[0].string("jobId"), members[1].string("jobId"), members[2].string("jobId"), child,
		GroupPrefix+"/deploy").Scan(&privateCount); err != nil || privateCount != 4 {
		t.Fatalf("group member or child private inputs missing: count=%d (%v)", privateCount, err)
	}
	if wait.string("skip") != "$"+"{skip}" {
		t.Fatal("admission prematurely evaluated the receiver's wait")
	}
	checkJob(members[0].string("jobId"), 2)
	checkJob(members[2].string("jobId"), 1)

	inline := fmt.Sprintf(`{"amId":"inline-runtime","amName":"内联模板","amVersion":"1","share":"N","amType":"app","steps":%s}`, runtimeSteps)
	data, _ := json.Marshal(document{"kittingVersion": "fixtures", "modelFormat": "json", "model": inline, "inputParams": document{"source": "private-source-fixture"}})
	receipt := objectField(call("POST", IACJobPrefix+"/template/deploy", "owner", string(data), "200"), "data")
	checkJob(receipt.string("jobId"), 2)
	if len(actions) != 5 || actions[0] != DeployPrefix+"/deployApp" || actions[2] != DeployPrefix+"/deployApp" ||
		actions[3] != GroupPrefix+"/deploy" || actions[4] != IACJobPrefix+"/template/deploy" {
		t.Fatal("runtime admission did not use the original handler actions")
	}
}

func TestAppModelRuntimePlanEmptyConfigsNeedNoBinding(t *testing.T) {
	db := modelDB(t)
	mux := http.NewServeMux()
	Register(mux, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, mux)
	model := call("POST", Prefix+"/save", "owner", `{"amName":"无外部写","amVersion":"1","share":"N","amType":"app",
"steps":[{"stepType":"syncIacConfigs","stepName":"同步","configs":[]},{"stepType":"startStep","stepName":"完成"}]}`, "200").string("data")
	job := call("POST", DeployPrefix+"/deployApp", "owner", fmt.Sprintf(`{"amId":%q,"jobName":"空同步配置","regions":"default","timeOut":"30"}`, model), "200").string("jobId")
	var status string
	var queued bool
	if err := db.QueryRow(`SELECT payload->>'status', coalesce((payload->>'runtimeGlobalWork')::boolean,false)
FROM liveops_deployment_doc WHERE family=$1 AND id=$2`, modelJobFamily, job).Scan(&status, &queued); err != nil || status != "success" || queued {
		t.Fatalf("empty configuration work did not complete locally: %q (%t), %v", status, queued, err)
	}
}
