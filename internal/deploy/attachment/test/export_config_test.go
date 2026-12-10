package attachment_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/configcenter"

	"hiops/internal/deploy/contract"
)

func TestAppModelJSONExportConfigs(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(configcenter.Schema + `
INSERT INTO legacy_config_center_docs(kind,id,payload) VALUES
('ops_configlabel_t','settings','{"appId":"owner","labelName":"应用配置"}'),
('ops_configparams_t','named','{"confId":"settings","key":"PORT","name":"端口","type":"string","value":"8080"}'),
('ops_configlabel_t','foreign','{"appId":"other","labelName":"其他应用"}'),
('ops_configlabel_t','credentials','{"appId":"owner","labelName":"密码配置"}'),
('ops_configparams_t','secret','{"confId":"credentials","key":"KEY","name":"密码","type":"pwd","value":"never-export-value"}');`); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerAttachmentMux(mux, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, mux)
	save := func(name, label string) string {
		t.Helper()
		payload := fmt.Sprintf(`{"amName":%q,"amVersion":"1","amType":"app","share":"N","defaultFlageId":%q,
"steps":[{"stepType":"startStep","stepName":"启动"}]}`, name, label)
		return call("POST", contract.Prefix+"/save", "owner", payload, "200").String("data")
	}
	export := func(endpoint, body string) contract.Document {
		t.Helper()
		req := httptest.NewRequest("POST", endpoint, strings.NewReader(body))
		req.Header.Set("appid", "owner")
		resp := httptest.NewRecorder()
		mux.ServeHTTP(resp, req)
		doc, err := contract.DecodeDocument(resp.Body.Bytes())
		if resp.Code != 200 || err != nil || strings.Contains(resp.Body.String(), "never-export-value") {
			t.Fatalf("invalid export response, status %d, error %v", resp.Code, err)
		}
		return doc
	}
	checkLabel := func(doc contract.Document) {
		t.Helper()
		config := contract.ObjectField(doc, "configData")
		values := config.Objects("configs")
		if config.String("confId") != "settings" || len(values) != 1 ||
			values[0].String("key") != "PORT" || values[0].String("value") != "8080" {
			t.Fatal("expected label and its configuration")
		}
	}
	id := save("附带标签", "settings")
	checkLabel(export(contract.FilePrefix+"/downLoadAppModel/json", fmt.Sprintf(`{"amId":%q}`, id)))
	call("POST", contract.GroupPrefix+"/save", "owner", fmt.Sprintf(`{"groupName":"配置组","groupVersion":"1","serviceName":"service","microService":"api",
"amMembers":[{"amId":%q,"aliaName":"API"}],"defaultFlageId":"settings"}`, id), "200")
	group := call("POST", contract.GroupPrefix+"/query", "owner", `{"groupName":"配置组"}`, "200").Objects("data")[0].String("id")
	bundle := export(contract.GroupPrefix+"/export/json", fmt.Sprintf(`{"id":%q}`, group))
	checkLabel(bundle)
	members := bundle.Objects("appMemberArray")
	if len(members) != 1 {
		t.Fatal("expected one template member")
	}
	checkLabel(members[0])
	foreign := save("外域标签", "foreign")
	if got := export(contract.FilePrefix+"/downLoadAppModel/json", fmt.Sprintf(`{"amId":%q}`, foreign)); got.String("code") != "201" {
		t.Fatal("expected restricted configuration export to fail")
	}
	protected := save("密码标签", "credentials")
	config := contract.ObjectField(export(contract.FilePrefix+"/downLoadAppModel/json", fmt.Sprintf(`{"amId":%q}`, protected)), "configData")
	entries := config.Objects("configs")
	if len(entries) != 1 || entries[0]["redacted"] != true || entries[0]["value"] != nil {
		t.Fatal("expected only a sanitized credential declaration", config)
	}
}
