package legacyappmodel

import (
	"net/http"
	"testing"
)

func TestAppModelIACJobLogs(t *testing.T) {
	db := modelDB(t)
	for _, row := range []struct{ family, id, payload string }{
		{iacJobFamily, "iac-job", `{"id":"iac-job","appid":"owner","status":"success","createdDate":"2025-03-01","lastUpdatedDate":"2025-03-02","outputs":{"result":"actual"},"component":{"sensitive":"foo"}}`},
		{iacJobFamily, "iac-empty", `{"id":"iac-empty","appId":"owner","status":"create"}`},
		{iacSubJobFamily, "iac-host-one", `{"id":"iac-host-one","appid":"owner","parentJobId":"iac-job","host":"fixture-1","logs":[{"type":"info","text":"finished-1"}]}`},
		{iacSubJobFamily, "iac-host-two", `{"id":"iac-host-two","parentJobId":"iac-job","host":"fixture-2","logs":[{"type":"info","text":"finished-2"}]}`},
		{iacSubJobFamily, "iac-foreign", `{"id":"iac-foreign","appid":"foreign","parentJobId":"iac-job","host":"foreign","logs":[]}`},
	} {
		if _, err := db.Exec("INSERT INTO liveops_deployment_doc(family,id,payload) VALUES($1,$2,$3::jsonb)", row.family, row.id, row.payload); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	Register(mux, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, mux)
	const route = IACJobPrefix + "/logs/"
	call("GET", route+"iac-job", "foreign", "", "201")
	call("GET", route+"missing", "owner", "", "201")
	result := objectField(call("GET", route+"iac-job", "owner", "", "200"), "data")
	logs := objectField(result, "logs")
	if result.string("id") != "iac-job" || result.string("status") != "success" ||
		result.string("createdDate") != "2025-03-01" || result.string("lastUpdatedDate") != "2025-03-02" ||
		objectField(result, "outputs").string("result") != "actual" || result["component"] != nil || len(logs) != 2 ||
		logs.objects("fixture-1")[0].string("text") != "finished-1" || logs.objects("fixture-2")[0].string("text") != "finished-2" {
		t.Fatal("IaC job did not return safe application-owned logs and outputs", result)
	}
	result = objectField(call("GET", route+"iac-empty", "owner", "", "200"), "data")
	logs = objectField(result, "logs")
	if result.string("status") != "create" || logs == nil || len(logs) != 0 {
		t.Fatal("empty job logs should be a JSON object")
	}
}
