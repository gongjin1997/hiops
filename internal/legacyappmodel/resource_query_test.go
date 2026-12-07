package legacyappmodel

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestAppModelResourceStackQuery(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
('op_service_t','stack-a','{"appId":"owner","status":"running","createBy":"operator","enterpriseName":"本企业"}'),
('op_service_t','stack-b','{"appId":"other","status":"success"}'),
('op_service_task_t','vm-a','{"opsId":"stack-a","taskType":"createEC2","taskName":"创建实例","execBody":{"secret":"hidden"}}'),
('op_service_task_t','deploy-a','{"opsId":"stack-a","taskType":"deployApp","taskName":"部署","execBody":{"alias":"主服务","job_id":"job-a"}}'),
('op_service_task_t','foreign-task','{"opsId":"stack-a","appId":"other","taskName":"foreign"}'),
('dp_appmodel_job_t','job-a','{"appId":"owner","status":"success","taskList":[{"taskName":"启动","taskType":"startStep","taskId":"step-a"}]}')`); err != nil {
		t.Fatal(err)
	}
	m := http.NewServeMux()
	Register(m, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, m)
	path := ResourceStackPrefix + "/queryService"
	call("POST", path, "owner", `{"operation":"wrong"}`, "201")
	out := call("POST", path, "owner", `{"operation":"queryBase","createBy":"operator"}`, "200")
	if list := out.objects("data"); len(list) != 1 || list[0].string("id") != "stack-a" || list[0]["tasks"] != nil {
		t.Fatal(out)
	}
	out = call("POST", path, "owner", `{"operation":"queryTask","id":"stack-a"}`, "200")
	if len(out.objects("data")[0].objects("tasks")) != 2 || strings.Contains(fmt.Sprint(out), "hidden") {
		t.Fatal(out)
	}
	out = call("POST", path, "owner", `{"operation":"queryTenant","id":"stack-a"}`, "200")
	tree := out.objects("data")
	if len(tree) != 2 || len(tree[0].objects("children")) != 1 || tree[1].string("label") != "主服务" || len(tree[1].objects("children")) != 1 || out.string("execStatus") != "running" {
		t.Fatal(out)
	}
	out = call("POST", path, "other", `{"operation":"queryTask","id":"stack-a"}`, "200")
	if len(out.objects("data")) != 0 {
		t.Fatal(out)
	}
}

func TestAppModelResourceStackDeploymentSteps(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
('op_service_t','stack-deep','{"appId":"owner","status":"running"}'),
('op_service_task_t','preparing','{"opsId":"stack-deep","taskType":"deployApp","taskName":"待部署","execBody":{"appModuleId":"cluster","alias":"待部署"}}'),
('op_service_task_t','executing','{"opsId":"stack-deep","taskType":"deployApp","taskName":"执行中","execBody":{"job_id":"parent","alias":"执行中"}}'),
('dp_appmodel_t','cluster','{"appId":"owner","steps":[{"stepType":"app","stepName":"子模板","amId":"base"}]}'),
('dp_appmodel_t','base','{"appId":"owner","steps":[{"stepType":"createHedsEC2","stepName":"云主机","isE4X":true,"secret":"never-return"}]}'),
('dp_appmodel_job_t','parent','{"appId":"owner","groupId":"run","status":"running","taskList":[{"taskType":"app","taskName":"子作业","taskId":"child"}]}'),
('dp_appmodel_job_t','child','{"appId":"owner","groupId":"run","parentId":"parent","status":"running","taskList":[{"taskType":"sleepStep","taskName":"等待","taskId":"waiter"},{"taskType":"sleepStep","taskName":"外域任务","taskId":"foreign-task"}]}'),
('dp_appmodel_job_t','signal','{"appId":"owner","groupId":"run","amId":"base","jobName":"信号作业","status":"success"}'),
('dp_appmodel_job_t','foreign-job','{"appId":"foreign","groupId":"run","amId":"base","jobName":"foreign"}'),
('dp_appmodel_task_t','waiter','{"appId":"owner","jobId":"child","status":"running","execBody":{"startAmId":"base","startName":"ready","amName":"基础模板","secret":"never-return"}}'),
('dp_appmodel_task_t','foreign-task','{"appId":"foreign","jobId":"child","status":"success","execBody":{"startAmId":"foreign","startName":"never-return"}}')`); err != nil {
		t.Fatal(err)
	}
	m := http.NewServeMux()
	Register(m, db, func(h http.Handler) http.Handler { return h }, nil)
	out := appDeployFixture(t, m)("POST", ResourceStackPrefix+"/queryService", "owner", `{"operation":"queryTenant","id":"stack-deep"}`, "200")
	tree := out.objects("data")
	if len(tree) != 3 || tree[0].string("id") != "LiveOps" || tree[0].string("type") != "环境初始化" ||
		tree[1].string("begin") != "amIdType" || tree[1].string("id") != "cluster" ||
		tree[2].string("begin") != "jobIdType" || tree[2].string("id") != "parent" {
		t.Fatal(out)
	}
	pending := tree[1].objects("children")[0].objects("children")[0]
	if objectField(pending, "data")["isE4X"] != true || pending.string("status") != "create" || pending.string("taskId") == "" {
		t.Fatal(pending)
	}
	active := tree[2].objects("children")[0].objects("children")
	if len(active) != 2 || active[0].string("status") != "running" || active[0].string("startAmName") != "基础模板" ||
		active[0].objects("dependJobs")[0].string("jobId") != "signal" || active[0].string("startAmId") != "signal" || active[1]["status"] != nil {
		t.Fatal(active)
	}
	if strings.Contains(fmt.Sprint(out), "never-return") {
		t.Fatal("private template input or task data leaked")
	}
}
