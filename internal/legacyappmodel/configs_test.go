package legacyappmodel

import (
	"net/http"
	"testing"

	"liveops/internal/legacyconfigcenter"
)

func TestAppModelConfigQueries(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(legacyconfigcenter.Schema + `
INSERT INTO legacy_config_center_docs(kind,id,payload) VALUES
('ops_configlabel_t','label-a','{"appId":"owner","labelName":"部署设置","attribute":"测试"}'),
('ops_configlabel_t','label-b','{"appId":"other","labelName":"部署设置","attribute":"测试"}'),
('ops_configparams_t','a-1','{"confId":"label-a","name":"应用端口","type":"string","value":"8080"}'),
('ops_configparams_t','a-2','{"confId":"label-a","name":"连接凭据","type":"pwd","value":"secret"}'),
('ops_configparams_t','b-1','{"confId":"label-b","name":"外域配置","type":"string","value":"foreign"}'),
('ops_configgrouplabel_t','group-a','{"appId":"owner","type":"config","groupName":"部署配置"}'),
('ops_configgrouplabel_t','group-b','{"appId":"other","type":"config","groupName":"外域配置"}');
`); err != nil {
		t.Fatal(err)
	}
	m := http.NewServeMux()
	Register(m, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, m)
	call("POST", DeployPrefix+"/queryConfigs", "owner", `{"queryType":"configs"}`, "201")
	result := call("POST", DeployPrefix+"/queryConfigs", "owner", `{"queryType":"labels","labelName1":"部署","attribute":"测试"}`, "200").objects("data")
	if len(result) != 1 || result[0].string("confId") != "label-a" || result[0]["configs"] != nil {
		t.Fatal(result)
	}
	legacyList := call("POST", StackPrefix+"/querAppConfig", "owner", `{"labelName1":"部署","attribute":"测试"}`, "200").objects("data")
	if len(legacyList) != 1 || legacyList[0].string("confId") != "label-a" || len(legacyList[0].objects("configs")) != 2 {
		t.Fatal("existing label-only filter lost the deployment setting")
	}
	result = call("POST", StackPrefix+"/querAppConfig", "owner", `{"operationType":"configs","labels":"label-a,label-b"}`, "200").objects("data")
	if len(result) != 1 {
		t.Fatal(result)
	}
	params := result[0].objects("configs")
	if len(params) != 2 || params[0].string("value") != "" || params[1].string("value") != "8080" {
		t.Fatal(params)
	}
	result = call("POST", DeployPrefix+"/queryGroup", "owner", `{"type":"config"}`, "200").objects("group")
	if len(result) != 1 || result[0].string("groupId") != "group-a" {
		t.Fatal(result)
	}
}
