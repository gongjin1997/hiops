package legacyappmodel

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"liveops/internal/legacyconfigcenter"
)

func TestAppModelJSONExportConfigs(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(legacyconfigcenter.Schema + `
INSERT INTO legacy_config_center_docs(kind,id,payload) VALUES
('ops_configlabel_t','settings','{"appId":"owner","labelName":"应用配置"}'),
('ops_configparams_t','named','{"confId":"settings","key":"PORT","name":"端口","type":"string","value":"8080"}'),
('ops_configlabel_t','foreign','{"appId":"other","labelName":"其他应用"}'),
('ops_configlabel_t','credentials','{"appId":"owner","labelName":"密码配置"}'),
('ops_configparams_t','secret','{"confId":"credentials","key":"KEY","name":"密码","type":"pwd","value":"never-export-value"}');`); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	Register(mux, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, mux)
	save := func(name, label string) string {
		t.Helper()
		payload := fmt.Sprintf(`{"amName":%q,"amVersion":"1","amType":"app","share":"N","defaultFlageId":%q,
"steps":[{"stepType":"startStep","stepName":"启动"}]}`, name, label)
		return call("POST", Prefix+"/save", "owner", payload, "200").string("data")
	}
	export := func(endpoint, body string) document {
		t.Helper()
		req := httptest.NewRequest("POST", endpoint, strings.NewReader(body))
		req.Header.Set("appid", "owner")
		resp := httptest.NewRecorder()
		mux.ServeHTTP(resp, req)
		doc, err := decodeDocument(resp.Body.Bytes())
		if resp.Code != 200 || err != nil || strings.Contains(resp.Body.String(), "never-export-value") {
			t.Fatalf("invalid export response, status %d, error %v", resp.Code, err)
		}
		return doc
	}
	checkLabel := func(doc document) {
		t.Helper()
		config := objectField(doc, "configData")
		values := config.objects("configs")
		if config.string("confId") != "settings" || len(values) != 1 ||
			values[0].string("key") != "PORT" || values[0].string("value") != "8080" {
			t.Fatal("expected label and its configuration")
		}
	}
	id := save("附带标签", "settings")
	checkLabel(export(FilePrefix+"/downLoadAppModel/json", fmt.Sprintf(`{"amId":%q}`, id)))
	call("POST", GroupPrefix+"/save", "owner", fmt.Sprintf(`{"groupName":"配置组","groupVersion":"1","serviceName":"service","microService":"api",
"amMembers":[{"amId":%q,"aliaName":"API"}],"defaultFlageId":"settings"}`, id), "200")
	group := call("POST", GroupPrefix+"/query", "owner", `{"groupName":"配置组"}`, "200").objects("data")[0].string("id")
	bundle := export(GroupPrefix+"/export/json", fmt.Sprintf(`{"id":%q}`, group))
	checkLabel(bundle)
	members := bundle.objects("appMemberArray")
	if len(members) != 1 {
		t.Fatal("expected one template member")
	}
	checkLabel(members[0])
	foreign := save("外域标签", "foreign")
	if got := export(FilePrefix+"/downLoadAppModel/json", fmt.Sprintf(`{"amId":%q}`, foreign)); got.string("code") != "201" {
		t.Fatal("expected restricted configuration export to fail")
	}
	protected := save("密码标签", "credentials")
	config := objectField(export(FilePrefix+"/downLoadAppModel/json", fmt.Sprintf(`{"amId":%q}`, protected)), "configData")
	entries := config.objects("configs")
	if len(entries) != 1 || entries[0]["redacted"] != true || entries[0]["value"] != nil {
		t.Fatal("expected only a sanitized credential declaration", config)
	}
}
