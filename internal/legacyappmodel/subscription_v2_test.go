package legacyappmodel

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestAppModelLocalV2Subscription(t *testing.T) {
	db := modelDB(t)
	m := http.NewServeMux()
	Register(m, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, m)
	template := call("POST", Prefix+"/save", "owner", `{"amName":"V2 控制","amVersion":"1","amType":"app","share":"N",
"steps":[{"stepType":"startStep","stepName":"ready"}]}`, "200").string("data")
	call("POST", GroupPrefix+"/save", "owner", fmt.Sprintf(`{"groupName":"V2 运行组","groupVersion":"1","serviceName":"sample","microService":"m",
"amMembers":[{"amId":%q,"aliaName":"api"}]}`, template), "200")
	id := call("POST", GroupPrefix+"/query", "owner", `{"groupName":"V2 运行组"}`, "200").objects("data")[0].string("id")
	call("POST", SubscribePrefix+"/config/save", "owner", fmt.Sprintf(`{"service":"sample","serviceName":"验收","projectId":"provisioning",
"subscribeType":1,"pkg":"basic","groupId":%q,"mapping":{"api":"tenant.service"}}`, id), "200")
	const config = "subscribe_type: 1\npackage: basic\nplugin_type: saltstack\ntenant:\n  components:\n    service:\n      alias: qa-instance\n"
	request := func(sub, key, yaml string) string {
		data, _ := json.Marshal(map[string]any{"data": []any{map[string]any{"type": "subscribe", "attributes": map[string]any{
			"subscription_id": "order", "sub_subscription_id": sub, "service_project_id": "owner", "project_id": "consumer",
			"subscribe_project_id": key, "enterprise_id": "enterprise", "private_attrs": map[string]any{"configs": yaml},
		}}}})
		return string(data)
	}
	const route = "/liveops/opsAppDeploy/sample/subcribe"
	call("POST", route, "owner", request("s1", "", config), "201")
	call("POST", route, "owner", request("s1", "collaboration", strings.Replace(config, "basic", "unregistered", 1)), "201")
	call("POST", route, "owner", request("s1", "collaboration", strings.Replace(config, "    service:", "    missing:", 1)), "201")
	call("POST", route, "foreign", request("s1", "collaboration", config), "201")
	call("POST", route, "owner", request("s1", "collaboration", config), "200")
	call("POST", route, "owner", request("s1", "collaboration", config), "200")
	call("POST", route, "owner", request("s2", "collaboration", config), "201")
	list := call("POST", SubscribePrefix+"/list", "owner", `{"subscribeType":1,"status":"success"}`, "200").objects("data")
	if len(list) != 1 || list[0].string("subSubscriptionId") != "s1" || strings.Contains(fmt.Sprint(list), "qa-instance") {
		t.Fatal(list)
	}
	run := call("POST", GroupPrefix+"/jobStack", "owner", fmt.Sprintf(`{"id":%q}`, list[0].string("jobId")), "200").objects("data")[0]
	if run.string("subSubscribeId") != "s1" || run.string("status") != "success" ||
		objectField(run.objects("groupMembers")[0], "job").string("status") != "success" {
		t.Fatal(run)
	}
}
