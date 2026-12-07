package legacyappmodel

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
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

func TestAppModelSubscriptions(t *testing.T) {
	db := modelDB(t)
	m := http.NewServeMux()
	Register(m, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, m)
	const path = SubscribePrefix + "/config"
	input := `{"service":"stack","serviceName":"组件","projectId":"test","subscribeType":1,"params":[{"key":"host","alia":"address","require":true}],"appId":"spoofed"}`
	call("POST", path+"/save", "owner", input, "200")
	call("POST", path+"/save", "owner", input, "201")
	call("POST", path+"/save", "owner", strings.Replace(input, `"subscribeType":1`, `"subscribeType":7`, 1), "201")
	result := call("POST", path+"/list", "owner", `{"service":"stack","pageNum":1,"pageSize":1}`, "200")
	config := result.objects("data")[0]
	if result["total"] != float64(1) || config.string("createBy") != "trusted-account" {
		t.Fatal(result)
	}
	id := config.string("id")
	update := strings.Replace(input, `{"service":`, fmt.Sprintf(`{"id":%q,"service":`, id), 1)
	update = strings.Replace(update, "组件", "新组件", 1)
	call("POST", path+"/save", "foreign", update, "201")
	call("POST", path+"/save", "owner", update, "200")
	call("DELETE", path+"/delete/"+id, "foreign", "", "201")
	call("DELETE", path+"/delete/"+id, "owner", "", "200")
	result = call("POST", path+"/list", "owner", "{}", "200")
	if result["total"] != float64(0) {
		t.Fatal(result)
	}
	if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
('dp_subcribe_data','mine','{"appId":"owner","service":"stack","status":"running","attributes":{"security_code":"masked","private_attrs":{"key":"masked"},"details":"message"}}'),
('dp_subcribe_data','theirs','{"appId":"foreign","service":"stack","status":"running"}')`); err != nil {
		t.Fatal(err)
	}
	result = call("POST", SubscribePrefix+"/list", "owner", `{"status":"running"}`, "200")
	if result["total"] != float64(1) || fmt.Sprint(result["data"]) != "[map[attributes:map[details:message] id:mine service:stack status:running]]" {
		t.Fatal(result)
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
	if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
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
	if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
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
	if err := db.QueryRow(`SELECT count(*) FROM liveops_deployment_doc WHERE id IN('parent','child','task') AND payload->>'status'='stop'`).Scan(&count); err != nil || count != 3 {
		t.Fatal(count, err)
	}
	call("POST", DeployPrefix+"/deleteJobs", "owner", `{"jobIds":["parent","foreign"]}`, "201")
	call("POST", DeployPrefix+"/deleteJobs", "owner", `{"jobIds":["parent"]}`, "200")
	if err := db.QueryRow(`SELECT count(*) FROM liveops_deployment_doc WHERE id IN('foreign','boundary') AND payload->>'status'='running'`).Scan(&count); err != nil || count != 2 {
		t.Fatal(count, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM liveops_deployment_doc`).Scan(&count); err != nil || count != 2 {
		t.Fatal(count, err)
	}
}

func TestAppModelSubscriptionReport(t *testing.T) {
	db := modelDB(t)
	var calls atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/sub/orders/order-a/result" ||
			r.Header.Get("Authorization") != "Bearer fixture-secret" ||
			r.Header.Get("Idempotency-Key") != "subscription-result-mine-1" ||
			r.Header.Get("appid") != "owner" {
			t.Errorf("incorrect callback metadata")
			w.WriteHeader(400)
			return
		}
		var payload document
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		attrs := payload.objects("data")[0]["attributes"].(map[string]any)
		if attrs["status"] != float64(1) || attrs["security_code"] != nil || attrs["private_attrs"] != nil {
			t.Error(attrs)
		}
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer remote.Close()
	p, err := NewProvider(remote.URL+"/sub/orders", "", "fixture-secret", "")
	if err != nil {
		t.Fatal(err)
	}
	m := http.NewServeMux()
	RegisterWithProvider(m, db, func(h http.Handler) http.Handler { return h }, nil, p)
	call := appDeployFixture(t, m)
	if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
('dp_subcribe_data','mine','{"appId":"owner","type":"subscription","status":"running","attributes":{"subscription_id":"order-a","security_code":"input-secret","private_attrs":{"key":"private"}}}')`); err != nil {
		t.Fatal(err)
	}
	const action = SubscribePrefix + "/updateStatus/mine/"
	call("POST", action+"7", "owner", "", "201")
	call("POST", action+"1", "foreign", "", "201")
	call("POST", action+"1", "owner", "", "201")
	call("POST", action+"2", "owner", "", "201")
	call("POST", action+"1", "owner", "", "200")
	call("POST", action+"1", "owner", "", "200")
	if calls.Load() != 2 {
		t.Fatal(calls.Load())
	}
	result := call("POST", SubscribePrefix+"/list", "owner", `{"status":"success"}`, "200")
	if result["total"] != float64(1) {
		t.Fatal(result)
	}
}

func TestAppModelSubscriptionIntake(t *testing.T) {
	db := modelDB(t)
	var calls atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload document
		if r.URL.Path != "/execution" || r.Header.Get("appid") != "owner" || r.Header.Get("Authorization") != "Bearer fixture-secret" ||
			!strings.HasPrefix(r.Header.Get("Idempotency-Key"), "subscription-") {
			t.Error("incorrect dispatch request metadata")
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		if payload.string("action") != "subscribe" || payload.string("subSubscribeId") != "sub-a" ||
			payload.objects("inputParams")[0].string("value") != "given" {
			t.Error(payload)
		}
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"code":"200","data":{"jobId":"upstream-job"}}`))
	}))
	defer remote.Close()
	p, err := NewProvider("", remote.URL+"/execution", "fixture-secret", "")
	if err != nil {
		t.Fatal(err)
	}
	m := http.NewServeMux()
	RegisterWithProvider(m, db, func(h http.Handler) http.Handler { return h }, nil, p)
	call := appDeployFixture(t, m)
	const subscribePath = "/liveops/opsAppDeploy/public-service/subcribe"
	template := call("POST", Prefix+"/save", "owner", `{"amName":"订购基础","amVersion":"1","amType":"app","share":"N","steps":[{"stepType":"startStep","stepName":"启动"}]}`, "200").string("data")
	call("POST", SubscribePrefix+"/config/save", "owner", fmt.Sprintf(`{"service":"public-service","serviceName":"示例订购","projectId":"provisioning","amId":%q,"params":[{"key":"host","alia":"address","require":true}]}`, template), "200")

	request := `{"data":[{"type":"subscribe","attributes":{"subscription_id":"order-a","sub_subscription_id":"sub-a","service_project_id":"owner","project_id":"consumer","enterprise_id":"valid","private_attrs":{"address":"given","credentials":"omit"}}}]}`
	call("POST", subscribePath, "other", request, "201")
	call("POST", subscribePath, "owner", strings.Replace(request, `"address":"given",`, "", 1), "201")
	call("POST", subscribePath, "owner", request, "201")
	pending := call("POST", SubscribePrefix+"/list", "owner", `{"status":"dispatching"}`, "200")
	if pending["total"] != float64(1) {
		t.Fatal(pending)
	}
	call("POST", subscribePath, "owner", request, "200")
	call("POST", subscribePath, "owner", request, "200")
	call("POST", subscribePath, "owner", strings.Replace(request, "sub-a", "sub-b", 1), "201")
	call("POST", subscribePath, "owner", strings.Replace(request, "given", "different", 1), "201")
	if calls.Load() != 2 {
		t.Fatal(calls.Load())
	}
	status := call("POST", SubscribePrefix+"/list", "owner", `{"status":"running"}`, "200")
	if status["total"] != float64(1) || status.objects("data")[0].string("jobId") != "upstream-job" ||
		strings.Contains(fmt.Sprint(status), "given") || strings.Contains(fmt.Sprint(status), "omit") {
		t.Fatal(status)
	}
}

func TestAppModelEC2Templates(t *testing.T) {
	db := modelDB(t)
	m := http.NewServeMux()
	Register(m, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, m)
	input := `{"templateName":"测试资源","enterprise":"enterprise","appid":"cloud-app","projectId":"project","account":"connector","extendParam":{"period_type":"month","period_num":3},"createdAppid":"spoofed","createdBy":"spoofed"}`
	call("POST", EC2Prefix+"/save", "owner", strings.Replace(input, `"period_num":3`, `"period_num":10`, 1), "201")
	out := call("POST", EC2Prefix+"/save", "owner", input, "200")
	entry := document(out["data"].(map[string]any))
	if entry.string("createdAppid") != "owner" || entry.string("createdBy") != "trusted-account" {
		t.Fatal(entry)
	}
	id := entry.string("id")
	out = call("POST", EC2Prefix+"/query", "owner", `{"templateName":"资源","appid":"cloud-app","pageNum":1,"pageSize":15}`, "200")
	if out["total"] != float64(1) {
		t.Fatal(out)
	}
	edit := strings.Replace(input, `{"templateName":"测试资源"`, fmt.Sprintf(`{"id":%q,"templateName":"变更模板"`, id), 1)
	call("POST", EC2Prefix+"/update", "foreign", edit, "201")
	call("POST", EC2Prefix+"/update", "owner", edit, "200")
	deleteBody := fmt.Sprintf(`{"id":%q}`, id)
	call("POST", EC2Prefix+"/delete", "foreign", deleteBody, "201")
	out = call("POST", EC2Prefix+"/delete", "owner", deleteBody, "200")
	if document(out["data"].(map[string]any)).string("templateName") != "变更模板" {
		t.Fatal(out)
	}
	if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
('dp_ec2task','mine','{"appid":"owner","taskName":"操作","status":"start","ec2List":[{"host_name":"sample","ip_address":"192.0.2.22"}]}'),
('dp_ec2task','foreign','{"appid":"foreign","taskName":"操作","status":"start","ec2List":[{"host_name":"sample","ip_address":"192.0.2.22"}]}')`); err != nil {
		t.Fatal(err)
	}
	out = call("POST", EC2TaskPrefix+"/query", "owner", `{"status":"start","taskName":"操作","keyword":"192.0.2.22,missing","pageNum":1,"pageSize":1}`, "200")
	if out["total"] != float64(1) || out.objects("data")[0].string("id") != "mine" {
		t.Fatal(out)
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
		if _, err := db.Exec("INSERT INTO liveops_deployment_doc(family,id,payload) VALUES ($1,$2,$3::jsonb)", row.family, row.id, row.payload); err != nil {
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
	if err := db.QueryRow(`SELECT payload->>'status',payload->>'providerStatus' FROM liveops_deployment_doc WHERE family=$1 AND id='remote'`, modelJobFamily).Scan(&remoteStatus, &providerStatus); err != nil || remoteStatus != "stop" || providerStatus != "running" {
		t.Fatal("local stop changed the known remote receipt", remoteStatus, providerStatus, err)
	}
	call("POST", endpoint, "owner", `{"jobId":"parent-run","newStatus":"running"}`, "200")
	call("POST", endpoint, "owner", `{"jobId":"parent-run","newStatus":"running"}`, "200")
	var completed, attempts int
	if err := db.QueryRow(`SELECT count(*) FROM liveops_deployment_doc WHERE id IN ('parent-run','child-run','done','interrupted')
 AND payload->>'status'='success'`).Scan(&completed); err != nil || completed != 4 {
		t.Fatal("resumed parent, child or task did not complete", completed, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM liveops_deployment_doc WHERE family=$1
 AND payload->>'taskId'='interrupted'`, taskLogFamily).Scan(&attempts); err != nil || attempts != 1 {
		t.Fatal("local control was repeated after confirmed completion", attempts, err)
	}
	var state string
	if err := db.QueryRow("SELECT payload->>'status' FROM liveops_deployment_doc WHERE family=$1 AND id='rollback'", taskFamily).Scan(&state); err != nil || state != "stop" {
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
		if _, err := db.Exec("INSERT INTO liveops_deployment_doc(family,id,payload) VALUES ($1,$2,$3::jsonb)", row.family, row.id, row.payload); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	Register(mux, db, func(next http.Handler) http.Handler { return next }, nil)
	call := appDeployFixture(t, mux)
	const endpoint = DeployPrefix + "/modifyJobStatus"
	call("POST", endpoint, "owner", `{"jobId":"new-failure","newStatus":"fail"}`, "200")
	var state, member string
	if err := db.QueryRow(`SELECT payload->>'status',payload#>>'{groupMembers,0,status}' FROM liveops_deployment_doc
WHERE family=$1 AND id='new-group'`, modelGroupJobFamily).Scan(&state, &member); err != nil || state != "running" || member != "fail" {
		t.Fatal("group completed while sibling still running", state, member, err)
	}
	call("POST", endpoint, "owner", `{"jobId":"new-stop","newStatus":"stop"}`, "200")
	call("POST", endpoint, "owner", `{"jobId":"old-member","newStatus":"success"}`, "200")
	call("POST", endpoint, "owner", `{"jobId":"ambiguous-member","newStatus":"success"}`, "200")
	for id, expected := range map[string]string{"new-group": "fail", "old-group": "success", "forged-group": "running", "later-same-name": "running", "ambiguous-one": "running", "ambiguous-two": "running"} {
		if err := db.QueryRow("SELECT payload->>'status' FROM liveops_deployment_doc WHERE family=$1 AND id=$2",
			modelGroupJobFamily, id).Scan(&state); err != nil || state != expected {
			t.Fatal("wrong group outcome or application scope", id, state, err)
		}
	}
}
