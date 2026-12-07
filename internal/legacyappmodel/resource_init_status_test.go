package legacyappmodel

import (
	"fmt"
	"net/http"
	"testing"
)

func TestAppModelEnvironmentInitLocalStop(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
('op_service_t','stack-init','{"appId":"owner","status":"running","executor":"local-control"}'),
('op_service_t','stack-external','{"appId":"owner","status":"running","providerJobId":"upstream"}'),
('op_service_task_t','ready-stop','{"opsId":"stack-init","taskType":"initEnv","status":"fail"}'),
('op_service_task_t','running-step','{"appId":"owner","opsId":"stack-init","taskType":"reportMaster","status":"running"}'),
('op_service_task_t','outside-step','{"appId":"other","opsId":"stack-init","taskType":"initEnv","status":"fail"}'),
('op_service_task_t','provider-job-body',jsonb_build_object('appId','owner','opsId','stack-init','taskType','deployApp','status','fail','execBody','{"job_id":"upstream-job"}'::text)),
('op_service_task_t','bad-job-body',jsonb_build_object('appId','owner','opsId','stack-init','taskType','deployApp','status','fail','execBody','{invalid'::text)),
('op_service_task_t','external-step','{"appId":"owner","opsId":"stack-external","taskType":"deployApp","status":"fail"}');`); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	var receipts []string
	Register(mux, db, func(h http.Handler) http.Handler { return h }, func(_ *http.Request, op, id string) {
		receipts = append(receipts, op+" "+id)
	})
	call := appDeployFixture(t, mux)
	const route = ResourceStackPrefix + "/modifyTaskStatusByInitToEnv"
	act := func(app, id, action, code string) {
		t.Helper()
		call("POST", route, app, fmt.Sprintf(`{"taskId":%q,"newStatus":%q}`, id, action), code)
	}
	for _, retry := range []string{"running", "create"} {
		result := call("POST", route, "owner", fmt.Sprintf(`{"taskId":"ready-stop","newStatus":%q}`, retry), "201")
		if result.string("msg") != "初始化任务重试需要执行提供方接受请求" {
			t.Fatal("valid original retry state did not reach the provider check", result)
		}
	}
	act("owner", "ready-stop", "start", "201")
	act("owner", "running-step", "stop", "201")
	act("owner", "outside-step", "stop", "201")
	act("outside", "ready-stop", "stop", "201")
	act("owner", "external-step", "stop", "201")
	act("owner", "provider-job-body", "stop", "201")
	act("owner", "bad-job-body", "stop", "201")
	act("owner", "ready-stop", "stop", "200")
	act("owner", "ready-stop", "stop", "200")
	for key, expected := range map[string]string{"stack-init": "stop", "ready-stop": "stop", "running-step": "running", "outside-step": "fail", "external-step": "fail", "provider-job-body": "fail", "bad-job-body": "fail"} {
		var state string
		if err := db.QueryRow(`SELECT payload->>'status' FROM liveops_deployment_doc WHERE id=$1`, key).Scan(&state); err != nil || state != expected {
			t.Fatal(key, state, err)
		}
	}
	if len(receipts) != 1 || receipts[0] != "resource.init.task.stop ready-stop" {
		t.Fatal(receipts)
	}
}

func TestAppModelEnvironmentInitLocalRetry(t *testing.T) {
	db := modelDB(t)
	mux := http.NewServeMux()
	var receipts []string
	Register(mux, db, func(h http.Handler) http.Handler { return h }, func(_ *http.Request, op, id string) {
		receipts = append(receipts, op+" "+id)
	})
	call := appDeployFixture(t, mux)
	model := call("POST", Prefix+"/save", "owner",
		`{"amName":"本地初始化重试","amVersion":"1","amType":"app","share":"N","steps":[{"stepType":"startStep","stepName":"启动"}]}`,
		"200").string("data")
	receipts = nil
	if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
('op_service_t','local-retry','{"appId":"owner","status":"fail","executor":"local-control"}'),
('op_service_task_t','retry-step',jsonb_build_object('appId','owner','opsId','local-retry','taskType','deployApp','taskName','部署重试',
 'status','fail','executor','local-control','execBody',jsonb_build_object('appModuleId',$1::text,'job_id','old-local-job'))),
('dp_appmodel_job_t','old-local-job',jsonb_build_object('appId','owner','amId',$1::text,'opsId','local-retry','status','fail')); `, model); err != nil {
		t.Fatal(err)
	}
	const endpoint = ResourceStackPrefix + "/modifyTaskStatusByInitToEnv"
	const body = `{"taskId":"retry-step","newStatus":"running"}`
	call("POST", endpoint, "outside", body, "201")
	out := call("POST", endpoint, "owner", body, "200")
	job := out.string("jobId")
	if job == "" || job == "old-local-job" {
		t.Fatal("retry did not create a new local job")
	}
	var status, historical string
	if err := db.QueryRow(`SELECT
 (SELECT payload->>'status' FROM liveops_deployment_doc WHERE family='op_service_t' AND id='local-retry'),
 (SELECT payload->>'status' FROM liveops_deployment_doc WHERE family='dp_appmodel_job_t' AND id='old-local-job')`).Scan(&status, &historical); err != nil ||
		status != "success" || historical != "fail" {
		t.Fatal(status, historical, err)
	}
	var linked, jobStatus string
	if err := db.QueryRow(`SELECT task.payload#>>'{execBody,job_id}', job.payload->>'status'
FROM liveops_deployment_doc task JOIN liveops_deployment_doc job
 ON job.family='dp_appmodel_job_t' AND job.id=task.payload#>>'{execBody,job_id}'
WHERE task.family='op_service_task_t' AND task.id='retry-step'`).Scan(&linked, &jobStatus); err != nil || linked != job || jobStatus != "success" {
		t.Fatal(linked, jobStatus, err)
	}
	call("POST", endpoint, "owner", body, "201")
	if len(receipts) != 1 || receipts[0] != "resource.init.task.retry retry-step" {
		t.Fatal(receipts)
	}
}

func TestAppModelEnvironmentDeploymentRetryRetainsReceipt(t *testing.T) {
	db := modelDB(t)
	mux := http.NewServeMux()
	Register(mux, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, mux)
	model := call("POST", Prefix+"/save", "owner",
		`{"amName":"重试失败模板","amVersion":"1","amType":"app","share":"N","steps":[{"stepType":"startStep","stepName":"启动"}]}`,
		"200").string("data")
	if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
	 ('op_service_t','retry-env','{"appId":"owner","createBy":"trusted-account","executor":"cloud-environment","status":"fail","providerPhase":"deployment-blocked"}'),
	 ('op_service_task_t','env-init','{"appId":"owner","opsId":"retry-env","executor":"cloud-environment","taskType":"initEnv","status":"success","providerPhase":"agent-confirmed"}'),
	 ('op_service_task_t','env-master','{"appId":"owner","opsId":"retry-env","executor":"cloud-environment","taskType":"reportMaster","status":"success","providerPhase":"master-confirmed"}'),
	 ('op_service_task_t','env-deploy',jsonb_build_object('appId','owner','opsId','retry-env','status','fail','taskType','deployApp','executor','cloud-environment','execBody',jsonb_build_object('appModuleId',$1::text,'job_id','old-attempt'))),
	 ('dp_appmodel_job_t','old-attempt',jsonb_build_object('appId','owner','opsId','retry-env','amId',$1::text,'pluginType','local','status','fail'))`, model); err != nil {
		t.Fatal(err)
	}
	const endpoint = ResourceStackPrefix + "/modifyTaskStatusByInitToEnv"
	const input = `{"taskId":"env-deploy","newStatus":"create"}`
	call("POST", endpoint, "foreign", input, "201")
	call("POST", endpoint, "owner", input, "200")
	call("POST", endpoint, "owner", input, "201")
	call("POST", ResourceStackPrefix+"/queryService", "owner", `{"operation":"queryTask","id":"retry-env"}`, "200")
	call("POST", ResourceStackPrefix+"/queryService", "owner", `{"operation":"queryTask","id":"retry-env"}`, "200")
	var state string
	var count int
	if err := db.QueryRow(`SELECT
(SELECT payload->>'status' FROM liveops_deployment_doc WHERE family='op_service_t' AND id='retry-env'),
(SELECT count(*) FROM liveops_deployment_doc j JOIN liveops_deployment_doc t ON t.payload#>>'{execBody,job_id}'=j.id
 WHERE j.family='dp_appmodel_job_t' AND j.payload->>'status'='success' AND t.id='env-deploy' AND t.payload->>'priorJobId'='old-attempt')`).Scan(&state, &count); err != nil || state != "success" || count != 1 {
		t.Fatal("retry did not keep prior and new outcomes", state, count, err)
	}
}
