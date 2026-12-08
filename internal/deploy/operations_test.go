package deploy

import (
	"context"
	"fmt"
	"hiops/internal/store"
	"net/http"
	"sync/atomic"
	"testing"
)

func appDeployFixture(t *testing.T, mux http.Handler) func(string, string, string, string, string) document {
	t.Helper()
	return func(method, path, app, body, code string) document {
		t.Helper()
		out, err := appDeployRequest(mux, method, path, app, body)
		if err != nil || out.string("code") != code {
			t.Fatalf("%s: got %v, %v, want %s", path, out, err, code)
		}
		return out
	}
}

func TestAppModelStacks(t *testing.T) {
	db := modelDB(t)
	m := http.NewServeMux()
	Register(m, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, m)
	model := call("POST", Prefix+"/save", "owner", `{"amName":"依赖模板","amVersion":"1","amType":"app","share":"N","steps":[{"stepName":"开始","stepType":"startStep"}]}`, "200")
	groupInput := fmt.Sprintf(`{"appModelId":%q,"groupName":"存储堆栈","appStackId":[]}`, model.string("data"))
	call("POST", StackPrefix+"/addGroup", "foreign", groupInput, "201")
	out := call("POST", StackPrefix+"/addGroup", "owner", groupInput, "200")
	group := document(out["data"].(map[string]any)).string("groupId")
	call("POST", StackPrefix+"/addGroup", "owner", groupInput, "201")
	stackInput := fmt.Sprintf(`{"groupId":%q,"hostIp":"192.0.2.2","hostName":"test-machine","port":"8443","runUser":"node","command":[]}`, group)
	call("POST", StackPrefix+"/addStack", "foreign", stackInput, "201")
	stack := call("POST", StackPrefix+"/addStack", "owner", stackInput, "200").string("data")
	call("POST", StackPrefix+"/addStack", "owner", stackInput, "201")
	out = call("POST", StackPrefix+"/queryGroup", "owner", `{"groupName":"堆栈"}`, "200")
	if len(out.objects("data")) != 1 || out.objects("data")[0]["appStackId"].([]any)[0] != stack {
		t.Fatal(out)
	}
	out = call("POST", StackPrefix+"/queryStack", "owner", fmt.Sprintf(`{"groupId":%q,"hostName":"machine"}`, group), "200")
	if len(out.objects("data")) != 1 || out.objects("data")[0].string("stackId") != stack {
		t.Fatal(out)
	}
	if _, err := db.Exec(`INSERT INTO `+store.LegacyTablePrefix+`deployment_doc(family,id,payload) VALUES
('dp_stack_log_t','mine',jsonb_build_object('appId','owner','stackId',$1::text)),
('dp_stack_log_t','theirs',jsonb_build_object('appId','foreign','stackId',$1::text))`, stack); err != nil {
		t.Fatal(err)
	}
	out = call("POST", StackPrefix+"/queryStackLog", "owner", fmt.Sprintf(`{"stackId":%q}`, stack), "200")
	if len(out.objects("data")) != 1 || out.objects("data")[0].string("logId") != "mine" {
		t.Fatal(out)
	}
	call("POST", StackPrefix+"/delGroup", "owner", fmt.Sprintf(`{"ids":[%q]}`, group), "201")
	call("POST", StackPrefix+"/delStack", "foreign", fmt.Sprintf(`{"ids":[%q]}`, stack), "201")
	call("POST", StackPrefix+"/delStack", "owner", fmt.Sprintf(`{"ids":[%q]}`, stack), "200")
	call("POST", StackPrefix+"/delGroup", "owner", fmt.Sprintf(`{"ids":[%q]}`, group), "200")
}

func TestAppModelJobMutations(t *testing.T) {
	db := modelDB(t)
	m := http.NewServeMux()
	Register(m, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, m)
	if _, err := db.Exec(`INSERT INTO ` + store.LegacyTablePrefix + `deployment_doc(family,id,payload) VALUES
('dp_appmodel_job_t','parent','{"appId":"owner","status":"running","taskList":[{"taskId":"child","taskType":"app"},{"taskId":"boundary","taskType":"script"}]}'),
('dp_appmodel_job_t','child','{"appId":"owner","parentId":"parent","status":"create","taskList":[{"taskId":"task","taskType":"script"}]}'),
('dp_appmodel_job_t','foreign','{"appId":"foreign","parentId":"parent","status":"running"}'),
('dp_appmodel_task_t','task','{"appId":"owner","jobId":"child","status":"create","startDate":"-"}'),
('dp_appmodel_task_t','boundary','{"appId":"foreign","jobId":"parent","status":"running"}'),
('dp_appmodel_joblog_t','parents-log','{"jobId":"parent"}'),
('dp_appmodel_tasklog_t','child-task-log','{"taskId":"task"}')`); err != nil {
		t.Fatal(err)
	}
	call("POST", DeployPrefix+"/deleteJobs", "owner", `{"jobIds":["parent"]}`, "201")
	call("POST", DeployPrefix+"/modifyJobStatus", "owner", `{"jobId":"parent","newStatus":"running"}`, "201")
	call("POST", DeployPrefix+"/modifyJobStatus", "foreign", `{"jobId":"parent","newStatus":"stop"}`, "201")
	call("POST", DeployPrefix+"/modifyJobStatus", "owner", `{"jobId":"parent","newStatus":"stop"}`, "200")
	call("POST", DeployPrefix+"/modifyJobStatus", "owner", `{"jobId":"parent","newStatus":"fail"}`, "201")
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM ` + store.LegacyTablePrefix + `deployment_doc WHERE id IN('parent','child','task') AND payload->>'status'='stop'`).Scan(&count); err != nil || count != 3 {
		t.Fatal(count, err)
	}
	call("POST", DeployPrefix+"/deleteJobs", "owner", `{"jobIds":["parent","foreign"]}`, "201")
	call("POST", DeployPrefix+"/deleteJobs", "owner", `{"jobIds":["parent"]}`, "200")
	if err := db.QueryRow(`SELECT count(*) FROM ` + store.LegacyTablePrefix + `deployment_doc WHERE id IN('foreign','boundary') AND payload->>'status'='running'`).Scan(&count); err != nil || count != 2 {
		t.Fatal(count, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM ` + store.LegacyTablePrefix + `deployment_doc`).Scan(&count); err != nil || count != 2 {
		t.Fatal(count, err)
	}
}

func TestAppModelLocalJobResume(t *testing.T) {
	db := modelDB(t)
	for _, row := range []struct{ family, id, payload string }{
		{modelJobFamily, "parent-run", `{"appId":"owner","pluginType":"local","status":"stop","taskList":[{"taskType":"app","taskId":"child-run"}]}`},
		{modelJobFamily, "child-run", `{"appId":"owner","pluginType":"local","parentId":"parent-run","status":"stop","taskList":[{"taskType":"startStep","taskId":"done"},{"taskType":"sleepStep","taskId":"interrupted"}]}`},
		{taskFamily, "done", `{"appId":"owner","jobId":"child-run","status":"success","taskType":"startStep"}`},
		{taskFamily, "interrupted", `{"appId":"owner","jobId":"child-run","status":"stop","taskType":"sleepStep"}`},
		{modelJobFamily, "remote", `{"appId":"owner","pluginType":"saltstack","executor":"salt-application","status":"running"}`},
		{modelJobFamily, "blocked", `{"appId":"owner","pluginType":"local","status":"stop","taskList":[{"taskType":"startStep","taskId":"rollback"},{"taskType":"script","taskId":"remote-stage"}]}`},
		{taskFamily, "rollback", `{"appId":"owner","jobId":"blocked","status":"stop","taskType":"startStep"}`},
	} {
		if _, err := db.Exec("INSERT INTO "+store.LegacyTablePrefix+"deployment_doc(family,id,payload) VALUES ($1,$2,$3::jsonb)", row.family, row.id, row.payload); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	Register(mux, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, mux)
	const endpoint = DeployPrefix + "/modifyJobStatus"
	call("POST", endpoint, "outside", `{"jobId":"parent-run","newStatus":"running"}`, "201")
	call("POST", endpoint, "owner", `{"jobId":"blocked","newStatus":"running"}`, "201")
	call("POST", endpoint, "owner", `{"jobId":"remote","newStatus":"stop"}`, "200")
	call("POST", endpoint, "owner", `{"jobId":"remote","newStatus":"running"}`, "201")
	var remoteStatus, providerStatus string
	if err := db.QueryRow(`SELECT payload->>'status',payload->>'providerStatus' FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND id='remote'`, modelJobFamily).Scan(&remoteStatus, &providerStatus); err != nil || remoteStatus != "stop" || providerStatus != "running" {
		t.Fatal("local stop changed the known remote receipt", remoteStatus, providerStatus, err)
	}
	call("POST", endpoint, "owner", `{"jobId":"parent-run","newStatus":"running"}`, "200")
	call("POST", endpoint, "owner", `{"jobId":"parent-run","newStatus":"running"}`, "200")
	var completed, attempts int
	if err := db.QueryRow(`SELECT count(*) FROM ` + store.LegacyTablePrefix + `deployment_doc WHERE id IN ('parent-run','child-run','done','interrupted')
 AND payload->>'status'='success'`).Scan(&completed); err != nil || completed != 4 {
		t.Fatal("resumed parent, child or task did not complete", completed, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1
 AND payload->>'taskId'='interrupted'`, taskLogFamily).Scan(&attempts); err != nil || attempts != 1 {
		t.Fatal("local control was repeated after confirmed completion", attempts, err)
	}
	var state string
	if err := db.QueryRow("SELECT payload->>'status' FROM "+store.LegacyTablePrefix+"deployment_doc WHERE family=$1 AND id='rollback'", taskFamily).Scan(&state); err != nil || state != "stop" {
		t.Fatal("failed plan left partial local progress", state, err)
	}
}

func TestAppModelJobGroupOutcome(t *testing.T) {
	db := modelDB(t)
	for _, row := range []struct{ family, id, payload string }{
		{modelGroupJobFamily, "new-group", `{"appId":"owner","jobName":"new-name","status":"running","groupMembers":[{"jobId":"new-failure","status":"running"},{"jobId":"new-stop","status":"running"}]}`},
		{modelGroupJobFamily, "old-group", `{"appId":"owner","jobName":"old-name","status":"running","groupMembers":[{"jobName":"old-member","status":"running"},{"jobId":"old-sibling","status":"success"}]}`},
		{modelGroupJobFamily, "later-same-name", `{"appId":"owner","jobName":"old-name","status":"running","groupMembers":[{"jobId":"other-member","status":"running"}]}`},
		{modelGroupJobFamily, "ambiguous-one", `{"appId":"owner","jobName":"duplicate-name","status":"running","groupMembers":[{"jobName":"ambiguous-member","status":"running"}]}`},
		{modelGroupJobFamily, "ambiguous-two", `{"appId":"owner","jobName":"duplicate-name","status":"running","groupMembers":[{"jobName":"ambiguous-member","status":"running"}]}`},
		{modelGroupJobFamily, "forged-group", `{"appId":"other","jobName":"new-group","status":"running","groupMembers":[{"jobId":"new-failure","status":"running"}]}`},
		{modelJobFamily, "new-failure", `{"appId":"owner","groupId":"new-group","status":"running"}`},
		{modelJobFamily, "new-stop", `{"appId":"owner","groupId":"new-group","status":"running"}`},
		{modelJobFamily, "old-member", `{"appId":"owner","groupId":"old-name","jobName":"old-member","status":"running"}`},
		{modelJobFamily, "ambiguous-member", `{"appId":"owner","groupId":"duplicate-name","jobName":"ambiguous-member","status":"running"}`},
	} {
		if _, err := db.Exec("INSERT INTO "+store.LegacyTablePrefix+"deployment_doc(family,id,payload) VALUES ($1,$2,$3::jsonb)", row.family, row.id, row.payload); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	Register(mux, db, func(next http.Handler) http.Handler { return next }, nil)
	call := appDeployFixture(t, mux)
	const endpoint = DeployPrefix + "/modifyJobStatus"
	call("POST", endpoint, "owner", `{"jobId":"new-failure","newStatus":"fail"}`, "200")
	var state, member string
	if err := db.QueryRow(`SELECT payload->>'status',payload#>>'{groupMembers,0,status}' FROM `+store.LegacyTablePrefix+`deployment_doc
WHERE family=$1 AND id='new-group'`, modelGroupJobFamily).Scan(&state, &member); err != nil || state != "running" || member != "fail" {
		t.Fatal("group completed while sibling still running", state, member, err)
	}
	call("POST", endpoint, "owner", `{"jobId":"new-stop","newStatus":"stop"}`, "200")
	call("POST", endpoint, "owner", `{"jobId":"old-member","newStatus":"success"}`, "200")
	call("POST", endpoint, "owner", `{"jobId":"ambiguous-member","newStatus":"success"}`, "200")
	for id, expected := range map[string]string{"new-group": "fail", "old-group": "success", "forged-group": "running", "later-same-name": "running", "ambiguous-one": "running", "ambiguous-two": "running"} {
		if err := db.QueryRow("SELECT payload->>'status' FROM "+store.LegacyTablePrefix+"deployment_doc WHERE family=$1 AND id=$2",
			modelGroupJobFamily, id).Scan(&state); err != nil || state != expected {
			t.Fatal("wrong group outcome or application scope", id, state, err)
		}
	}
}

type runtimeStepFixture struct {
	t       *testing.T
	s       service
	call    func(string, string, string, string, string) document
	allowed atomic.Bool
}

func (f *runtimeStepFixture) tick() error {
	ctx := f.t.Context()
	if _, err := f.s.db.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`deployment_doc SET payload=payload-'controlCheckedAt' WHERE payload ? 'controlCheckedAt'`); err != nil {
		return err
	}
	return f.s.reconcileLocalControls(ctx, "owner", func(context.Context, string) (bool, error) { return true, nil })
}

func (f *runtimeStepFixture) state(id string) string {
	f.t.Helper()
	var v string
	if err := f.s.db.QueryRow("SELECT payload->>'status' FROM "+store.LegacyTablePrefix+"deployment_doc WHERE id=$1", id).Scan(&v); err != nil {
		f.t.Fatal(err)
	}
	return v
}

func (f *runtimeStepFixture) task(job, name string) string {
	f.t.Helper()
	var id string
	if err := f.s.db.QueryRow("SELECT id FROM "+store.LegacyTablePrefix+"deployment_doc WHERE family=$1 AND payload->>'jobId'=$2 AND payload->>'taskName'=$3", taskFamily, job, name).Scan(&id); err != nil {
		f.t.Fatal(err)
	}
	return id
}
