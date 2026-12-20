package group_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"hiops/internal/deploy/contract"
)

func TestAppModelStacks(t *testing.T) {
	db := modelDB(t)
	m := http.NewServeMux()
	registerGroupMux(m, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, m)
	model := call("POST", contract.Prefix+"/save", "owner", `{"amName":"依赖模板","amVersion":"1","amType":"app","share":"N","steps":[{"stepName":"开始","stepType":"startStep"}]}`, "200")
	groupInput := fmt.Sprintf(`{"appModelId":%q,"groupName":"存储堆栈","appStackId":[]}`, model.String("data"))
	call("POST", contract.StackPrefix+"/addGroup", "foreign", groupInput, "201")
	out := call("POST", contract.StackPrefix+"/addGroup", "owner", groupInput, "200")
	group := contract.Document(out["data"].(map[string]any)).String("groupId")
	call("POST", contract.StackPrefix+"/addGroup", "owner", groupInput, "201")
	stackInput := fmt.Sprintf(`{"groupId":%q,"hostIp":"192.0.2.2","hostName":"test-machine","port":"8443","runUser":"node","command":[]}`, group)
	call("POST", contract.StackPrefix+"/addStack", "foreign", stackInput, "201")
	stack := call("POST", contract.StackPrefix+"/addStack", "owner", stackInput, "200").String("data")
	call("POST", contract.StackPrefix+"/addStack", "owner", stackInput, "201")
	out = call("POST", contract.StackPrefix+"/queryGroup", "owner", `{"groupName":"堆栈"}`, "200")
	if len(out.Objects("data")) != 1 || out.Objects("data")[0]["appStackId"].([]any)[0] != stack {
		t.Fatal(out)
	}
	out = call("POST", contract.StackPrefix+"/queryStack", "owner", fmt.Sprintf(`{"groupId":%q,"hostName":"machine"}`, group), "200")
	if len(out.Objects("data")) != 1 || out.Objects("data")[0].String("stackId") != stack {
		t.Fatal(out)
	}
	if _, err := db.Exec(`INSERT INTO deploy_stack_logs(family,id,payload) VALUES
('dp_stack_log_t','mine',jsonb_build_object('appId','owner','stackId',$1::text)),
('dp_stack_log_t','theirs',jsonb_build_object('appId','foreign','stackId',$1::text))`, stack); err != nil {
		t.Fatal(err)
	}
	out = call("POST", contract.StackPrefix+"/queryStackLog", "owner", fmt.Sprintf(`{"stackId":%q}`, stack), "200")
	if len(out.Objects("data")) != 1 || out.Objects("data")[0].String("logId") != "mine" {
		t.Fatal(out)
	}
	call("POST", contract.StackPrefix+"/delGroup", "owner", fmt.Sprintf(`{"ids":[%q]}`, group), "201")
	call("POST", contract.StackPrefix+"/delStack", "foreign", fmt.Sprintf(`{"ids":[%q]}`, stack), "201")
	call("POST", contract.StackPrefix+"/delStack", "owner", fmt.Sprintf(`{"ids":[%q]}`, stack), "200")
	call("POST", contract.StackPrefix+"/delGroup", "owner", fmt.Sprintf(`{"ids":[%q]}`, group), "200")
}

func TestAppModelJobMutations(t *testing.T) {
	db := modelDB(t)
	m := http.NewServeMux()
	registerGroupMux(m, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, m)
	if _, err := db.Exec(`INSERT INTO deploy_stacks(family,id,payload) VALUES
('dp_appmodel_job_t','parent','{"appId":"owner","status":"running","taskList":[{"taskId":"child","taskType":"app"},{"taskId":"boundary","taskType":"script"}]}'),
('dp_appmodel_job_t','child','{"appId":"owner","parentId":"parent","status":"create","taskList":[{"taskId":"task","taskType":"script"}]}'),
('dp_appmodel_job_t','foreign','{"appId":"foreign","parentId":"parent","status":"running"}');
INSERT INTO deploy_stack_tasks(family,id,payload) VALUES
('dp_appmodel_task_t','task','{"appId":"owner","jobId":"child","status":"create","startDate":"-"}'),
('dp_appmodel_task_t','boundary','{"appId":"foreign","jobId":"parent","status":"running"}');
INSERT INTO deploy_stack_logs(family,id,payload) VALUES
('dp_appmodel_joblog_t','parents-log','{"jobId":"parent"}'),
('dp_appmodel_tasklog_t','child-task-log','{"taskId":"task"}')`); err != nil {
		t.Fatal(err)
	}
	call("POST", contract.DeployPrefix+"/deleteJobs", "owner", `{"jobIds":["parent"]}`, "201")
	call("POST", contract.DeployPrefix+"/modifyJobStatus", "owner", `{"jobId":"parent","newStatus":"running"}`, "201")
	call("POST", contract.DeployPrefix+"/modifyJobStatus", "foreign", `{"jobId":"parent","newStatus":"stop"}`, "201")
	call("POST", contract.DeployPrefix+"/modifyJobStatus", "owner", `{"jobId":"parent","newStatus":"stop"}`, "200")
	call("POST", contract.DeployPrefix+"/modifyJobStatus", "owner", `{"jobId":"parent","newStatus":"fail"}`, "201")
	var count int
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM deploy_stacks WHERE id IN('parent','child') AND payload->>'status'='stop')+(SELECT count(*) FROM deploy_stack_tasks WHERE id='task' AND payload->>'status'='stop')`).Scan(&count); err != nil || count != 3 {
		t.Fatal(count, err)
	}
	call("POST", contract.DeployPrefix+"/deleteJobs", "owner", `{"jobIds":["parent","foreign"]}`, "201")
	call("POST", contract.DeployPrefix+"/deleteJobs", "owner", `{"jobIds":["parent"]}`, "200")
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM deploy_stacks WHERE id='foreign' AND payload->>'status'='running')+(SELECT count(*) FROM deploy_stack_tasks WHERE id='boundary' AND payload->>'status'='running')`).Scan(&count); err != nil || count != 2 {
		t.Fatal(count, err)
	}
	// D60: only the foreign run and task stay visible; the deleted run, its
	// child, task and logs keep their rows under the deleted families.
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM deploy_stacks WHERE family=$1)+(SELECT count(*) FROM deploy_stack_tasks WHERE family=$2)+(SELECT count(*) FROM deploy_stack_logs WHERE family IN($3,$4))`,
		contract.ModelJobFamily, contract.TaskFamily, contract.JobLogFamily, contract.TaskLogFamily).Scan(&count); err != nil || count != 2 {
		t.Fatal(count, err)
	}
	rows, err := db.Query(`SELECT id,family,coalesce(payload->>'deletedBy',''),coalesce(payload->>'deletedAt','') FROM deploy_stacks WHERE family=$1
UNION ALL SELECT id,family,coalesce(payload->>'deletedBy',''),coalesce(payload->>'deletedAt','') FROM deploy_stack_tasks WHERE family=$2
UNION ALL SELECT id,family,coalesce(payload->>'deletedBy',''),coalesce(payload->>'deletedAt','') FROM deploy_stack_logs WHERE family IN($3,$4) ORDER BY 1`,
		contract.DeletedModelJobFamily, contract.DeletedTaskFamily, contract.DeletedJobLogFamily, contract.DeletedTaskLogFamily)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var kept []string
	for rows.Next() {
		var id, family, by, at string
		if err := rows.Scan(&id, &family, &by, &at); err != nil {
			t.Fatal(err)
		}
		if by != "trusted-account" || at == "" {
			t.Fatal("deleted row lacks who and when", id, by, at)
		}
		kept = append(kept, id+":"+family)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(kept, " "); got != "child:dp_appmodel_job_deleted child-task-log:dp_appmodel_tasklog_deleted parent:dp_appmodel_job_deleted parents-log:dp_appmodel_joblog_deleted task:dp_appmodel_task_deleted" {
		t.Fatal(got)
	}
	call("POST", contract.DeployPrefix+"/deleteJobs", "owner", `{"jobIds":["parent"]}`, "201")
	call("POST", contract.DeployPrefix+"/modifyJobStatus", "owner", `{"jobId":"parent","newStatus":"running"}`, "201")
}

func TestAppModelLocalJobResume(t *testing.T) {
	db := modelDB(t)
	for _, row := range []struct{ family, id, payload string }{
		{contract.ModelJobFamily, "parent-run", `{"appId":"owner","pluginType":"local","status":"stop","taskList":[{"taskType":"app","taskId":"child-run"}]}`},
		{contract.ModelJobFamily, "child-run", `{"appId":"owner","pluginType":"local","parentId":"parent-run","status":"stop","taskList":[{"taskType":"startStep","taskId":"done"},{"taskType":"sleepStep","taskId":"interrupted"}]}`},
		{contract.TaskFamily, "done", `{"appId":"owner","jobId":"child-run","status":"success","taskType":"startStep"}`},
		{contract.TaskFamily, "interrupted", `{"appId":"owner","jobId":"child-run","status":"stop","taskType":"sleepStep"}`},
		{contract.ModelJobFamily, "remote", `{"appId":"owner","pluginType":"saltstack","executor":"salt-application","status":"running"}`},
		{contract.ModelJobFamily, "blocked", `{"appId":"owner","pluginType":"local","status":"stop","taskList":[{"taskType":"startStep","taskId":"rollback"},{"taskType":"script","taskId":"remote-stage"}]}`},
		{contract.TaskFamily, "rollback", `{"appId":"owner","jobId":"blocked","status":"stop","taskType":"startStep"}`},
	} {
		table, hasFamily := contract.TableForFamily(row.family)
		var err error
		if hasFamily {
			_, err = db.Exec("INSERT INTO "+table+"(family,id,payload) VALUES ($1,$2,$3::jsonb)", row.family, row.id, row.payload)
		} else {
			_, err = db.Exec("INSERT INTO "+table+"(id,payload) VALUES ($1,$2::jsonb)", row.id, row.payload)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	registerGroupMux(mux, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, mux)
	const endpoint = contract.DeployPrefix + "/modifyJobStatus"
	call("POST", endpoint, "outside", `{"jobId":"parent-run","newStatus":"running"}`, "201")
	call("POST", endpoint, "owner", `{"jobId":"blocked","newStatus":"running"}`, "201")
	call("POST", endpoint, "owner", `{"jobId":"remote","newStatus":"stop"}`, "200")
	call("POST", endpoint, "owner", `{"jobId":"remote","newStatus":"running"}`, "201")
	var remoteStatus, providerStatus string
	if err := db.QueryRow(`SELECT payload->>'status',payload->>'providerStatus' FROM deploy_stacks WHERE family=$1 AND id='remote'`, contract.ModelJobFamily).Scan(&remoteStatus, &providerStatus); err != nil || remoteStatus != "stop" || providerStatus != "running" {
		t.Fatal("local stop changed the known remote receipt", remoteStatus, providerStatus, err)
	}
	call("POST", endpoint, "owner", `{"jobId":"parent-run","newStatus":"running"}`, "200")
	call("POST", endpoint, "owner", `{"jobId":"parent-run","newStatus":"running"}`, "200")
	var completed, attempts int
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM deploy_stacks WHERE id IN ('parent-run','child-run') AND payload->>'status'='success')+(SELECT count(*) FROM deploy_stack_tasks WHERE id IN ('done','interrupted') AND payload->>'status'='success')`).Scan(&completed); err != nil || completed != 4 {
		t.Fatal("resumed parent, child or task did not complete", completed, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM deploy_stack_logs WHERE family=$1
 AND payload->>'taskId'='interrupted'`, contract.TaskLogFamily).Scan(&attempts); err != nil || attempts != 1 {
		t.Fatal("local control was repeated after confirmed completion", attempts, err)
	}
	var state string
	if err := db.QueryRow("SELECT payload->>'status' FROM deploy_stack_tasks WHERE family=$1 AND id='rollback'", contract.TaskFamily).Scan(&state); err != nil || state != "stop" {
		t.Fatal("failed plan left partial local progress", state, err)
	}
}

func TestAppModelJobGroupOutcome(t *testing.T) {
	db := modelDB(t)
	for _, row := range []struct{ family, id, payload string }{
		{contract.ModelGroupJobFamily, "new-group", `{"appId":"owner","jobName":"new-name","status":"running","groupMembers":[{"jobId":"new-failure","status":"running"},{"jobId":"new-stop","status":"running"}]}`},
		{contract.ModelGroupJobFamily, "old-group", `{"appId":"owner","jobName":"old-name","status":"running","groupMembers":[{"jobName":"old-member","status":"running"},{"jobId":"old-sibling","status":"success"}]}`},
		{contract.ModelGroupJobFamily, "later-same-name", `{"appId":"owner","jobName":"old-name","status":"running","groupMembers":[{"jobId":"other-member","status":"running"}]}`},
		{contract.ModelGroupJobFamily, "ambiguous-one", `{"appId":"owner","jobName":"duplicate-name","status":"running","groupMembers":[{"jobName":"ambiguous-member","status":"running"}]}`},
		{contract.ModelGroupJobFamily, "ambiguous-two", `{"appId":"owner","jobName":"duplicate-name","status":"running","groupMembers":[{"jobName":"ambiguous-member","status":"running"}]}`},
		{contract.ModelGroupJobFamily, "forged-group", `{"appId":"other","jobName":"new-group","status":"running","groupMembers":[{"jobId":"new-failure","status":"running"}]}`},
		{contract.ModelJobFamily, "new-failure", `{"appId":"owner","groupId":"new-group","status":"running"}`},
		{contract.ModelJobFamily, "new-stop", `{"appId":"owner","groupId":"new-group","status":"running"}`},
		{contract.ModelJobFamily, "old-member", `{"appId":"owner","groupId":"old-name","jobName":"old-member","status":"running"}`},
		{contract.ModelJobFamily, "ambiguous-member", `{"appId":"owner","groupId":"duplicate-name","jobName":"ambiguous-member","status":"running"}`},
	} {
		table, hasFamily := contract.TableForFamily(row.family)
		var err error
		if hasFamily {
			_, err = db.Exec("INSERT INTO "+table+"(family,id,payload) VALUES ($1,$2,$3::jsonb)", row.family, row.id, row.payload)
		} else {
			_, err = db.Exec("INSERT INTO "+table+"(id,payload) VALUES ($1,$2::jsonb)", row.id, row.payload)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	registerGroupMux(mux, db, func(next http.Handler) http.Handler { return next }, nil)
	call := appDeployFixture(t, mux)
	const endpoint = contract.DeployPrefix + "/modifyJobStatus"
	call("POST", endpoint, "owner", `{"jobId":"new-failure","newStatus":"fail"}`, "200")
	var state, member string
	if err := db.QueryRow(`SELECT payload->>'status',payload#>>'{groupMembers,0,status}' FROM deploy_run_group_stacks
WHERE id='new-group'`).Scan(&state, &member); err != nil || state != "running" || member != "fail" {
		t.Fatal("group completed while sibling still running", state, member, err)
	}
	call("POST", endpoint, "owner", `{"jobId":"new-stop","newStatus":"stop"}`, "200")
	call("POST", endpoint, "owner", `{"jobId":"old-member","newStatus":"success"}`, "200")
	call("POST", endpoint, "owner", `{"jobId":"ambiguous-member","newStatus":"success"}`, "200")
	for id, expected := range map[string]string{"new-group": "fail", "old-group": "success", "forged-group": "running", "later-same-name": "running", "ambiguous-one": "running", "ambiguous-two": "running"} {
		if err := db.QueryRow("SELECT payload->>'status' FROM deploy_run_group_stacks WHERE id=$1",
			id).Scan(&state); err != nil || state != expected {
			t.Fatal("wrong group outcome or application scope", id, state, err)
		}
	}
}
