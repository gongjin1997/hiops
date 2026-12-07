package legacyappmodel

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
)

func TestAppModelIACTemplateJob(t *testing.T) {
	db := modelDB(t)
	mux := http.NewServeMux()
	Register(mux, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, mux)
	deploy := func(app, format, model, code string) document {
		t.Helper()
		body, err := json.Marshal(document{"kittingVersion": "1.9.13.296", "inputParams": document{}, "modelFormat": format, "model": model})
		if err != nil {
			t.Fatal(err)
		}
		return objectField(call("POST", IACTemplatePrefix+"/deploy", app, string(body), code), "data")
	}
	query := func(app, id, group, code string) document {
		t.Helper()
		path := IACTemplatePrefix + "/job?jobId=" + url.QueryEscape(id) + "&isGroup=" + group
		return objectField(call("GET", path, app, "", code), "data")
	}

	const model = `{"amId":"iac-app","amName":"控制模板","amVersion":"1","amType":"app","share":"Y","steps":[{"stepType":"startStep","stepName":"继续"}]}`
	single := deploy("owner", "json", model, "200")
	if single.string("jobId") == "" || single["isGroup"] != false {
		t.Fatal("single deployment omitted its persisted job reference", single)
	}
	firstID := single.string("jobId")
	query("foreign", firstID, "false", "201")
	query("owner", firstID, "true", "201")
	record := query("owner", firstID, "false", "200")
	subs := record.objects("subJobs")
	if record.string("status") != "success" || record.string("timeout") != "1500" || len(subs) != 1 || subs[0].string("amId") != "iac-app" {
		t.Fatal("IaC single job read did not reflect execution", record)
	}
	tasks := subs[0].objects("tasks")
	if len(tasks) != 1 || tasks[0].string("taskName") != "继续" || len(tasks[0].objects("logs")) != 1 {
		t.Fatal("IaC single job read did not include its persisted task log", subs)
	}
	repeat := deploy("owner", "json", model, "200")
	if repeat.string("jobId") == "" || repeat.string("jobId") == firstID {
		t.Fatal("repeated deployment did not create another inspectable job")
	}
	deploy("foreign", "json", model, "201")

	const group = `id: iac-group
groupName: 控制运行组
groupVersion: "1"
serviceName: service
microService: component
amMembers:
  - amId: iac-child
    aliaName: child
appMemberArray:
  - amId: iac-child
    amName: 测试子模板
    amVersion: "1"
    amType: app
    steps:
      - stepType: startStep
        stepName: 继续部署
`
	run := deploy("owner", "yaml", group, "200")
	if run.string("jobId") == "" || run["isGroup"] != true {
		t.Fatal("group deployment omitted its persisted job reference", run)
	}
	record = query("owner", run.string("jobId"), "true", "200")
	subs = record.objects("subJobs")
	if record.string("status") != "success" || record.string("timeout") != "3000" || record["isGroup"] != true ||
		len(subs) != 1 || subs[0].string("amId") != "iac-child" || len(subs[0].objects("tasks")[0].objects("logs")) != 1 {
		t.Fatal("IaC group job read did not include member and task outcome", record)
	}
	query("foreign", run.string("jobId"), "true", "201")

	unsupported := `{"amId":"iac-app","amName":"不应覆盖成功模板","amVersion":"1","amType":"app",
"steps":[{"stepType":"script","stepName":"外部任务","script":"echo fixture","execUser":"ops"}]}`
	deploy("owner", "json", unsupported, "201")
	var name, share, count string
	if err := db.QueryRow("SELECT payload->>'amName',payload->>'share',payload->>'deployNum' FROM liveops_deployment_doc WHERE family=$1 AND id='iac-app'", modelFamily).Scan(&name, &share, &count); err != nil ||
		name != "控制模板" || share != "N" || count != "2" {
		t.Fatal("failed planning did not roll back the replacement or cross-app write", name, share, count, err)
	}
	query("owner", firstID, "false", "200")
	deploy("owner", "yaml", group+"---\nappMemberArray: []\n", "201")
}

func TestAppModelIACTemplateLegacyJobRead(t *testing.T) {
	db := modelDB(t)
	rows := []struct {
		family, id, data string
	}{
		{modelGroupJobFamily, "history", `{"id":"history","appId":"owner","status":"fail","timeout":1300,"groupMembers":[{"jobId":"historical-member"},{"jobId":"other-member"}]}`},
		{modelJobFamily, "historical-member", `{"jobId":"historical-member","appId":"owner","amId":"model","status":"fail","timeOut":"1500","taskList":[{"taskId":"historical-task","taskName":"部署","taskType":"config"}]}`},
		{modelJobFamily, "other-member", `{"jobId":"other-member","appId":"other","status":"success"}`},
		{taskFamily, "historical-task", `{"taskId":"historical-task","jobId":"historical-member","status":"fail","createDate":"2025-02-03"}`},
		{taskLogFamily, "historical-log", `{"logId":"historical-log","taskId":"historical-task","status":"fail","hostName":"fixture","token":"internal-token","execResult":[{"message":"实际失败文本"}]}`},
		{taskLogFamily, "other-log", `{"logId":"other-log","taskId":"historical-task","appId":"other"}`},
	}
	for _, row := range rows {
		if _, err := db.Exec("INSERT INTO liveops_deployment_doc(family,id,payload) VALUES($1,$2,$3::jsonb)", row.family, row.id, row.data); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	Register(mux, db, func(h http.Handler) http.Handler { return h }, nil)
	result := appDeployFixture(t, mux)("GET", IACTemplatePrefix+"/job?jobId=history&isGroup=true", "owner", "", "200")
	group := objectField(result, "data")
	subs := group.objects("subJobs")
	if group.string("status") != "fail" || len(subs) != 1 || subs[0].string("jobId") != "historical-member" {
		t.Fatal("historical job or ownership changed", group)
	}
	tasks := subs[0].objects("tasks")
	if len(tasks) != 1 || tasks[0].string("createDate") != "2025-02-03" {
		t.Fatal("historical task metadata missing", tasks)
	}
	logs := tasks[0].objects("logs")
	if len(logs) != 1 || logs[0].string("logId") != "historical-log" ||
		logs[0].string("token") != "" || logs[0].objects("execResult")[0].string("message") != "实际失败文本" {
		t.Fatal("historical logs did not preserve actual outcome and ownership")
	}
}
