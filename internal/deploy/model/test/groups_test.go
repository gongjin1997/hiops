package model_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"hiops/internal/deploy/contract"
)

func TestAppModelGroupLifecycle(t *testing.T) {
	db := modelDB(t)
	m := http.NewServeMux()
	registerModelMux(m, db, func(h http.Handler) http.Handler { return h }, nil)
	call := func(method, path, app, body, code string) contract.Document {
		t.Helper()
		out, err := appDeployRequest(m, method, path, app, body)
		if err != nil || out.String("code") != code {
			t.Fatalf("%s: got %v, %v, want %s", path, out, err, code)
		}
		return out
	}
	const owner = "owner"
	model := `{"amName":"连接节点","amVersion":"1","amType":"app","share":"N","steps":[{"stepName":"开始","stepType":"startStep","hostInfos":"${group}"}]}`
	template := call("POST", contract.Prefix+"/save", owner, model, "200").String("data")
	body := fmt.Sprintf(`{"groupName":"发布验证","groupVersion":"1.0","serviceName":"release","microService":"api","appId":"spoofed","amMembers":[{"amId":%q,"amName":"伪造","aliaName":"API"}]}`, template)
	call("POST", contract.GroupPrefix+"/save", "foreign", body, "201")
	call("POST", contract.GroupPrefix+"/save", owner, body, "200")
	call("POST", contract.GroupPrefix+"/save", owner, body, "201")
	out := call("POST", contract.GroupPrefix+"/query", owner, `{"serviceName":"release","pageSize":2}`, "200")
	group := out.Objects("data")[0]
	if out["total"] != float64(1) || group.String("appId") != owner || group.Objects("amMembers")[0].String("amName") != "连接节点" {
		t.Fatal(out)
	}
	id := group.String("id")
	out = call("GET", contract.GroupPrefix+"/prepare/"+id, owner, "", "200")
	if contract.Document(out["data"].(map[string]any)).Objects("stepParams")[0].String("name") != "group" {
		t.Fatal(out)
	}
	call("GET", contract.GroupPrefix+"/prepare/"+id, "foreign", "", "201")
	body = strings.Replace(body, `"groupName":"发布验证"`, fmt.Sprintf(`"id":%q,"groupName":"新名称"`, id), 1)
	call("POST", contract.GroupPrefix+"/update", owner, body, "200")
	out = call("POST", contract.GroupPrefix+"/query", owner, fmt.Sprintf(`{"id":%q}`, id), "200")
	if out.Objects("data")[0].String("groupName") != "新名称" || len(out.Objects("data")[0].Objects("stepParams")) != 1 {
		t.Fatal(out)
	}
	if _, err := db.Exec(`INSERT INTO deploy_run_group_stacks(id,payload) VALUES
('batch',jsonb_build_object('appId','owner','groupId',$1::text,'groupMembers','[{"jobId":"owned"},{"jobId":"foreign"}]'::jsonb))`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO deploy_stacks(family,id,payload) VALUES
('dp_appmodel_job_t','owned','{"appId":"owner","status":"success"}'),
('dp_appmodel_job_t','foreign','{"appId":"foreign","status":"fail"}')`); err != nil {
		t.Fatal(err)
	}
	out = call("POST", contract.GroupPrefix+"/jobStack", owner, `{"id":"batch"}`, "200")
	jobs := out.Objects("data")[0].Objects("groupMembers")
	if jobs[0]["job"] == nil || jobs[1]["job"] != nil {
		t.Fatal(out)
	}
	call("POST", contract.Prefix+"/delete", owner, fmt.Sprintf(`{"amIds":[%q]}`, template), "200")
	call("GET", contract.GroupPrefix+"/prepare/"+id, owner, "", "201")
	call("POST", contract.GroupPrefix+"/delete", "foreign", fmt.Sprintf(`{"id":%q}`, id), "201")
	call("POST", contract.GroupPrefix+"/delete", owner, fmt.Sprintf(`{"id":%q}`, id), "200")
	out = call("POST", contract.GroupPrefix+"/query", owner, `{}`, "200")
	if out["total"] != float64(0) {
		t.Fatal(out)
	}
}
