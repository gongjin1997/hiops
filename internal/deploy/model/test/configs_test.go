package model_test

import (
	"net/http"
	"testing"

	"hiops/internal/configcenter"

	"hiops/internal/deploy/contract"
)

func TestAppModelConfigQueries(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(configcenter.SplitSchema + `
INSERT INTO config_labels(id,payload) VALUES
('label-a','{"appId":"owner","labelName":"部署设置","attribute":"测试"}'),
('label-b','{"appId":"other","labelName":"部署设置","attribute":"测试"}');
INSERT INTO config_items(id,payload) VALUES
('a-1','{"confId":"label-a","name":"应用端口","type":"string","value":"8080"}'),
('a-2','{"confId":"label-a","name":"连接凭据","type":"pwd","value":"secret"}'),
('b-1','{"confId":"label-b","name":"外域配置","type":"string","value":"foreign"}');
INSERT INTO config_label_groups(id,payload) VALUES
('group-a','{"appId":"owner","type":"config","groupName":"部署配置"}'),
('group-b','{"appId":"other","type":"config","groupName":"外域配置"}');
`); err != nil {
		t.Fatal(err)
	}
	m := http.NewServeMux()
	registerModelMux(m, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, m)
	call("POST", contract.DeployPrefix+"/queryConfigs", "owner", `{"queryType":"configs"}`, "201")
	result := call("POST", contract.DeployPrefix+"/queryConfigs", "owner", `{"queryType":"labels","labelName1":"部署","attribute":"测试"}`, "200").Objects("data")
	if len(result) != 1 || result[0].String("confId") != "label-a" || result[0]["configs"] != nil {
		t.Fatal(result)
	}
	legacyList := call("POST", contract.StackPrefix+"/queryAppConfig", "owner", `{"labelName1":"部署","attribute":"测试"}`, "200").Objects("data")
	if len(legacyList) != 1 || legacyList[0].String("confId") != "label-a" || len(legacyList[0].Objects("configs")) != 2 {
		t.Fatal("existing label-only filter lost the deployment setting")
	}
	result = call("POST", contract.StackPrefix+"/queryAppConfig", "owner", `{"operationType":"configs","labels":"label-a,label-b"}`, "200").Objects("data")
	if len(result) != 1 {
		t.Fatal(result)
	}
	params := result[0].Objects("configs")
	if len(params) != 2 || params[0].String("value") != "" || params[1].String("value") != "8080" {
		t.Fatal(params)
	}
	result = call("POST", contract.DeployPrefix+"/queryGroup", "owner", `{"type":"config"}`, "200").Objects("group")
	if len(result) != 1 || result[0].String("groupId") != "group-a" {
		t.Fatal(result)
	}
}
