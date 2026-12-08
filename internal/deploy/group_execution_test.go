package deploy

import (
	"fmt"
	"hiops/internal/store"
	"net/http"
	"testing"
)

func TestAppModelLocalGroupExecution(t *testing.T) {
	db := modelDB(t)
	m := http.NewServeMux()
	Register(m, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, m)
	signaler := call("POST", Prefix+"/save", "owner", `{"amName":"信号机","amVersion":"1","share":"N","amType":"app","steps":[{"stepType":"startStep","stepName":"ready"}]}`, "200").string("data")
	waiter := call("POST", Prefix+"/save", "owner", fmt.Sprintf(`{"amName":"等待机","amVersion":"1","share":"N","amType":"app","steps":[{"stepType":"sleepStep","stepName":"await","startAmId":%q,"startName":"ready","amName":"信号机"}]}`, signaler), "200").string("data")
	call("POST", GroupPrefix+"/save", "owner", fmt.Sprintf(`{"groupName":"控制组","groupVersion":"1","serviceName":"service","microService":"app","amMembers":[{"amId":%q,"aliaName":"waiter"},{"amId":%q,"aliaName":"signaler"}]}`, waiter, signaler), "200")
	gid := call("POST", GroupPrefix+"/query", "owner", `{"groupName":"控制组"}`, "200").objects("data")[0].string("id")
	body := fmt.Sprintf(`{"groupId":%q,"jobName":"控制运行","timeout":90}`, gid)
	call("POST", GroupPrefix+"/deploy", "foreign", body, "201")
	out := objectField(call("POST", GroupPrefix+"/deploy", "owner", body, "200"), "data")
	id := out.string("id")
	if id == "" || out.string("status") != "success" || len(out.objects("groupMembers")) != 2 {
		t.Fatal(out)
	}
	call("POST", GroupPrefix+"/deploy", "owner", body, "201")
	row := call("POST", GroupPrefix+"/jobStack", "owner", fmt.Sprintf(`{"id":%q}`, id), "200").objects("data")[0]
	members := row.objects("groupMembers")
	if len(members) != 2 || objectField(members[0], "job").string("groupId") != id {
		t.Fatal(row)
	}
	var msg string
	if err := db.QueryRow(`SELECT l.payload#>>'{execResult,0,msg}' FROM `+store.LegacyTablePrefix+`deployment_doc l
JOIN `+store.LegacyTablePrefix+`deployment_doc t ON t.id=l.payload->>'taskId' AND t.family=$1
WHERE l.family=$2 AND l.payload->>'taskType'='sleepStep' AND t.payload->>'jobId'=$3`, taskFamily, taskLogFamily, members[0].string("jobId")).Scan(&msg); err != nil || msg != "获取启动信号" {
		t.Fatal(msg, err)
	}
	call("POST", GroupPrefix+"/stop/"+id, "owner", "", "201")
	if _, err := db.Exec(`INSERT INTO ` + store.LegacyTablePrefix + `deployment_doc(family,id,payload) VALUES
('dp_appmodelgroupjob_t','active-group','{"appId":"owner","status":"running","groupMembers":[{"jobId":"active-job","status":"running"},{"jobId":"finished-job","status":"success"}]}'),
('dp_appmodel_job_t','active-job','{"appId":"owner","groupId":"active-group","status":"running","taskList":[{"taskId":"active-task","taskType":"startStep"}]}'),
('dp_appmodel_task_t','active-task','{"appId":"owner","jobId":"active-job","status":"running"}'),
('dp_appmodel_job_t','finished-job','{"appId":"owner","groupId":"active-group","status":"success"}')`); err != nil {
		t.Fatal(err)
	}
	call("POST", GroupPrefix+"/stop/active-group", "foreign", "", "201")
	call("POST", GroupPrefix+"/stop/active-group", "owner", "", "200")
	var stopped int
	if err := db.QueryRow(`SELECT count(*) FROM ` + store.LegacyTablePrefix + `deployment_doc WHERE id IN ('active-group','active-job','active-task') AND payload->>'status'='stop'`).Scan(&stopped); err != nil || stopped != 3 {
		t.Fatal(stopped, err)
	}
	row = call("POST", GroupPrefix+"/jobStack", "owner", `{"id":"active-group"}`, "200").objects("data")[0]
	members = row.objects("groupMembers")
	if row.string("status") != "stop" || members[0].string("status") != "stop" || members[1].string("status") != "success" ||
		objectField(members[0], "job").string("status") != "stop" {
		t.Fatal(row)
	}
}

func TestAppModelGroupSignalDeadlock(t *testing.T) {
	plan := func(model, dependency string) *deploymentJob {
		return &deploymentJob{model: document{"amId": model}, steps: []deploymentStep{
			{point: document{"stepType": "sleepStep", "startAmId": dependency, "startName": "ready"}},
			{point: document{"stepType": "startStep", "stepName": "ready"}},
		}}
	}
	if err := resolveGroupSignals([]*deploymentJob{plan("a", "b"), plan("b", "a")}); err == nil {
		t.Fatal("unresolved control dependencies were accepted")
	}
}
