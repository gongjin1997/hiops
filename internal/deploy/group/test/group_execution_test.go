package group_test

import (
	"fmt"
	"net/http"
	"testing"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/group"
)

func TestAppModelLocalGroupExecution(t *testing.T) {
	db := modelDB(t)
	m := http.NewServeMux()
	registerGroupMux(m, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, m)
	signaler := call("POST", contract.Prefix+"/save", "owner", `{"amName":"信号机","amVersion":"1","share":"N","amType":"app","steps":[{"stepType":"startStep","stepName":"ready"}]}`, "200").String("data")
	waiter := call("POST", contract.Prefix+"/save", "owner", fmt.Sprintf(`{"amName":"等待机","amVersion":"1","share":"N","amType":"app","steps":[{"stepType":"sleepStep","stepName":"await","startAmId":%q,"startName":"ready","amName":"信号机"}]}`, signaler), "200").String("data")
	call("POST", contract.GroupPrefix+"/save", "owner", fmt.Sprintf(`{"groupName":"控制组","groupVersion":"1","serviceName":"service","microService":"app","amMembers":[{"amId":%q,"aliaName":"waiter"},{"amId":%q,"aliaName":"signaler"}]}`, waiter, signaler), "200")
	gid := call("POST", contract.GroupPrefix+"/query", "owner", `{"groupName":"控制组"}`, "200").Objects("data")[0].String("id")
	body := fmt.Sprintf(`{"groupId":%q,"jobName":"控制运行","timeout":90}`, gid)
	call("POST", contract.GroupPrefix+"/deploy", "foreign", body, "201")
	out := contract.ObjectField(call("POST", contract.GroupPrefix+"/deploy", "owner", body, "200"), "data")
	id := out.String("id")
	if id == "" || out.String("status") != "success" || len(out.Objects("groupMembers")) != 2 {
		t.Fatal(out)
	}
	call("POST", contract.GroupPrefix+"/deploy", "owner", body, "201")
	row := call("POST", contract.GroupPrefix+"/jobStack", "owner", fmt.Sprintf(`{"id":%q}`, id), "200").Objects("data")[0]
	members := row.Objects("groupMembers")
	if len(members) != 2 || contract.ObjectField(members[0], "job").String("groupId") != id {
		t.Fatal(row)
	}
	var msg string
	if err := db.QueryRow(`SELECT l.payload#>>'{execResult,0,msg}' FROM deploy_stack_logs l
JOIN deploy_stack_tasks t ON t.id=l.payload->>'taskId' AND t.family=$1
WHERE l.family=$2 AND l.payload->>'taskType'='sleepStep' AND t.payload->>'jobId'=$3`, contract.TaskFamily, contract.TaskLogFamily, members[0].String("jobId")).Scan(&msg); err != nil || msg != "获取启动信号" {
		t.Fatal(msg, err)
	}
	call("POST", contract.GroupPrefix+"/stop/"+id, "owner", "", "201")
	if _, err := db.Exec(`INSERT INTO deploy_run_group_stacks(id,payload) VALUES
('active-group','{"appId":"owner","status":"running","groupMembers":[{"jobId":"active-job","status":"running"},{"jobId":"finished-job","status":"success"}]}');
INSERT INTO deploy_stacks(family,id,payload) VALUES
('dp_appmodel_job_t','active-job','{"appId":"owner","groupId":"active-group","status":"running","taskList":[{"taskId":"active-task","taskType":"startStep"}]}'),
('dp_appmodel_job_t','finished-job','{"appId":"owner","groupId":"active-group","status":"success"}');
INSERT INTO deploy_stack_tasks(family,id,payload) VALUES
('dp_appmodel_task_t','active-task','{"appId":"owner","jobId":"active-job","status":"running"}')`); err != nil {
		t.Fatal(err)
	}
	call("POST", contract.GroupPrefix+"/stop/active-group", "foreign", "", "201")
	call("POST", contract.GroupPrefix+"/stop/active-group", "owner", "", "200")
	var stopped int
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM deploy_run_group_stacks WHERE id='active-group' AND payload->>'status'='stop')+(SELECT count(*) FROM deploy_stacks WHERE id='active-job' AND payload->>'status'='stop')+(SELECT count(*) FROM deploy_stack_tasks WHERE id='active-task' AND payload->>'status'='stop')`).Scan(&stopped); err != nil || stopped != 3 {
		t.Fatal(stopped, err)
	}
	row = call("POST", contract.GroupPrefix+"/jobStack", "owner", `{"id":"active-group"}`, "200").Objects("data")[0]
	members = row.Objects("groupMembers")
	if row.String("status") != "stop" || members[0].String("status") != "stop" || members[1].String("status") != "success" ||
		contract.ObjectField(members[0], "job").String("status") != "stop" {
		t.Fatal(row)
	}
}

func TestAppModelGroupSignalDeadlock(t *testing.T) {
	plan := func(model, dependency string) *contract.DeploymentJob {
		return &contract.DeploymentJob{Model: contract.Document{"amId": model}, Steps: []contract.DeploymentStep{
			{Point: contract.Document{"stepType": "sleepStep", "startAmId": dependency, "startName": "ready"}},
			{Point: contract.Document{"stepType": "startStep", "stepName": "ready"}},
		}}
	}
	if err := group.ResolveGroupSignals([]*contract.DeploymentJob{plan("a", "b"), plan("b", "a")}); err == nil {
		t.Fatal("unresolved control dependencies were accepted")
	}
}
