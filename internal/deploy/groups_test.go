package deploy

import (
	"encoding/json"
	"fmt"
	"hiops/internal/store"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func appDeployRequest(m http.Handler, method, path, app, body string) (document, error) {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("appid", app)
	r.Header.Set("userid", "trusted-account")
	w := httptest.NewRecorder()
	m.ServeHTTP(w, r)
	var out document
	if w.Code != http.StatusOK {
		return nil, fmt.Errorf("unexpected HTTP %d: %s", w.Code, w.Body)
	}
	return out, json.Unmarshal(w.Body.Bytes(), &out)
}

func TestAppModelGroupLifecycle(t *testing.T) {
	db := modelDB(t)
	m := http.NewServeMux()
	Register(m, db, func(h http.Handler) http.Handler { return h }, nil)
	call := func(method, path, app, body, code string) document {
		t.Helper()
		out, err := appDeployRequest(m, method, path, app, body)
		if err != nil || out.string("code") != code {
			t.Fatalf("%s: got %v, %v, want %s", path, out, err, code)
		}
		return out
	}
	const owner = "owner"
	model := `{"amName":"连接节点","amVersion":"1","amType":"app","share":"N","steps":[{"stepName":"开始","stepType":"startStep","hostInfos":"${group}"}]}`
	template := call("POST", Prefix+"/save", owner, model, "200").string("data")
	body := fmt.Sprintf(`{"groupName":"发布验证","groupVersion":"1.0","serviceName":"release","microService":"api","appId":"spoofed","amMembers":[{"amId":%q,"amName":"伪造","aliaName":"API"}]}`, template)
	call("POST", GroupPrefix+"/save", "foreign", body, "201")
	call("POST", GroupPrefix+"/save", owner, body, "200")
	call("POST", GroupPrefix+"/save", owner, body, "201")
	out := call("POST", GroupPrefix+"/query", owner, `{"serviceName":"release","pageSize":2}`, "200")
	group := out.objects("data")[0]
	if out["total"] != float64(1) || group.string("appId") != owner || group.objects("amMembers")[0].string("amName") != "连接节点" {
		t.Fatal(out)
	}
	id := group.string("id")
	out = call("GET", GroupPrefix+"/prepare/"+id, owner, "", "200")
	if document(out["data"].(map[string]any)).objects("stepParams")[0].string("name") != "group" {
		t.Fatal(out)
	}
	call("GET", GroupPrefix+"/prepare/"+id, "foreign", "", "201")
	body = strings.Replace(body, `"groupName":"发布验证"`, fmt.Sprintf(`"id":%q,"groupName":"新名称"`, id), 1)
	call("POST", GroupPrefix+"/update", owner, body, "200")
	out = call("POST", GroupPrefix+"/query", owner, fmt.Sprintf(`{"id":%q}`, id), "200")
	if out.objects("data")[0].string("groupName") != "新名称" || len(out.objects("data")[0].objects("stepParams")) != 1 {
		t.Fatal(out)
	}
	if _, err := db.Exec(`INSERT INTO `+store.LegacyTablePrefix+`deployment_doc(family,id,payload) VALUES
('dp_appmodelgroupjob_t','batch',jsonb_build_object('appId','owner','groupId',$1::text,'groupMembers','[{"jobId":"owned"},{"jobId":"foreign"}]'::jsonb)),
('dp_appmodel_job_t','owned','{"appId":"owner","status":"success"}'),
('dp_appmodel_job_t','foreign','{"appId":"foreign","status":"fail"}')`, id); err != nil {
		t.Fatal(err)
	}
	out = call("POST", GroupPrefix+"/jobStack", owner, `{"id":"batch"}`, "200")
	jobs := out.objects("data")[0].objects("groupMembers")
	if jobs[0]["job"] == nil || jobs[1]["job"] != nil {
		t.Fatal(out)
	}
	call("POST", Prefix+"/delete", owner, fmt.Sprintf(`{"amIds":[%q]}`, template), "200")
	call("GET", GroupPrefix+"/prepare/"+id, owner, "", "201")
	call("POST", GroupPrefix+"/delete", "foreign", fmt.Sprintf(`{"id":%q}`, id), "201")
	call("POST", GroupPrefix+"/delete", owner, fmt.Sprintf(`{"id":%q}`, id), "200")
	out = call("POST", GroupPrefix+"/query", owner, `{}`, "200")
	if out["total"] != float64(0) {
		t.Fatal(out)
	}
}
