package legacyappmodel

import (
	"net/http"
	"testing"
)

func TestRuntimeJobStopAndDeleteUsePendingAttempt(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(RuntimeWorkSchema + `
INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
('dp_appmodel_job_t','queued','{"appId":"owner","createBy":"actor","status":"create","runtimeGlobalWork":true}'),
('dp_appmodel_job_t','prepare','{"appId":"owner","createBy":"actor","status":"running","runtimeGlobalWork":true,"taskList":[{"taskType":"syncIacConfigs","taskId":"prepare-task"}]}'),
('dp_appmodel_job_t','sending','{"appId":"owner","createBy":"actor","status":"running","runtimeGlobalWork":true,"taskList":[{"taskType":"syncIacConfigs","taskId":"sending-task"}]}'),
('dp_appmodel_task_t','prepare-task','{"appId":"owner","jobId":"prepare","taskType":"syncIacConfigs","status":"running","configPhase":"preparing"}'),
('dp_appmodel_task_t','sending-task','{"appId":"owner","jobId":"sending","taskType":"syncIacConfigs","status":"running","configPhase":"sending"}');
INSERT INTO liveops_appmodel_runtime_work(job_id,app_id,actor,binding,action,sealed_inputs,pending_task,pending_item,pending_attempt,pending_request) VALUES
('queued','owner','actor','binding','path','\x01',NULL,NULL,NULL,NULL),
('prepare','owner','actor','binding','path','\x01','prepare-task',0,'attempt','\x02'),
('sending','owner','actor','binding','path','\x01','sending-task',0,'attempt','\x02');
`); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	Register(mux, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, mux)
	stop := DeployPrefix + "/modifyJobStatus"
	remove := DeployPrefix + "/deleteJobs"
	for _, id := range []string{"queued", "prepare", "sending"} {
		call("POST", stop, "owner", `{"jobId":"`+id+`","newStatus":"stop"}`, "200")
	}
	var kept bool
	if err := db.QueryRow(`SELECT pending_task='sending-task' AND pending_item=0 AND pending_attempt='attempt' AND pending_request IS NOT NULL
 FROM liveops_appmodel_runtime_work WHERE job_id='sending'`).Scan(&kept); err != nil || !kept {
		t.Fatalf("stop lost the sending attempt: %t (%v)", kept, err)
	}
	if err := db.QueryRow(`SELECT pending_task IS NULL AND pending_item IS NULL AND pending_attempt IS NULL AND pending_request IS NULL
 FROM liveops_appmodel_runtime_work WHERE job_id='prepare'`).Scan(&kept); err != nil || !kept {
		t.Fatalf("stop retained the unsent attempt: %t (%v)", kept, err)
	}
	call("POST", remove, "owner", `{"jobIds":["sending"]}`, "201")
	call("POST", remove, "owner", `{"jobIds":["queued","prepare"]}`, "200")
	// Reproduce stale public providerStatus from a previously stopped job.
	if _, err := db.Exec(`UPDATE liveops_appmodel_runtime_work
 SET pending_task=NULL,pending_item=NULL,pending_attempt=NULL,pending_request=NULL WHERE job_id='sending';
 UPDATE liveops_deployment_doc SET payload=payload||'{"providerStatus":"running"}' WHERE id='sending'`); err != nil {
		t.Fatal(err)
	}
	call("POST", remove, "owner", `{"jobIds":["sending"]}`, "200")
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM liveops_appmodel_runtime_work`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("deleted Runtime input rows remain: %d (%v)", count, err)
	}
}

func TestRuntimeJobDeletionPreservesActiveGraphReferences(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(RuntimeWorkSchema + `
INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
('dp_appmodel_job_t','parent','{"appId":"owner","createBy":"actor","status":"running","groupId":"run","runtimeGlobalWork":true,"taskList":[{"taskType":"common","taskId":"child"}]}'),
('dp_appmodel_job_t','child','{"appId":"owner","createBy":"actor","status":"success","groupId":"run","parentId":"parent","runtimeGlobalWork":true}'),
('dp_appmodel_job_t','sibling','{"appId":"owner","createBy":"actor","status":"success","groupId":"run","runtimeGlobalWork":true}'),
('dp_appmodelgroupjob_t','run','{"appId":"owner","status":"running","runtimeGlobalWork":true,"groupMembers":[{"jobId":"parent"},{"jobId":"sibling"}]}');
INSERT INTO liveops_appmodel_runtime_work(job_id,app_id,actor,binding,action,sealed_inputs)
 VALUES('parent','owner','actor','binding','path','\x01'),('child','owner','actor','binding','path','\x01'),('sibling','owner','actor','binding','path','\x01');
`); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	Register(mux, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, mux)
	remove := DeployPrefix + "/deleteJobs"
	call("POST", remove, "owner", `{"jobIds":["child"]}`, "201")
	call("POST", remove, "owner", `{"jobIds":["sibling"]}`, "201")
	if _, err := db.Exec(`UPDATE liveops_deployment_doc SET payload=jsonb_set(payload,'{status}','"stop"') WHERE id IN ('parent','run')`); err != nil {
		t.Fatal(err)
	}
	call("POST", remove, "owner", `{"jobIds":["child"]}`, "201")
	call("POST", remove, "owner", `{"jobIds":["parent"]}`, "201")
	call("POST", remove, "owner", `{"jobIds":["parent","sibling"]}`, "200")
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM liveops_appmodel_runtime_work`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("complete graph deletion did not cascade: %d (%v)", count, err)
	}
}
