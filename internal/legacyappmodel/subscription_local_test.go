package legacyappmodel

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestAppModelLocalSubscription(t *testing.T) {
	db := modelDB(t)
	m := http.NewServeMux()
	Register(m, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, m)
	template := call("POST", Prefix+"/save", "owner", `{"amName":"本地订购","amVersion":"1","amType":"app","share":"N","steps":[{"stepType":"startStep","stepName":"启动"}]}`, "200").string("data")
	call("POST", SubscribePrefix+"/config/save", "owner", fmt.Sprintf(`{"service":"sample","serviceName":"验收","projectId":"provisioning","amId":%q}`, template), "200")
	const request = `{"data":[{"type":"subscribe","attributes":{"subscription_id":"order-a","sub_subscription_id":"sub-a","service_project_id":"owner","project_id":"consumer","enterprise_id":"valid","private_attrs":{}}}]}`
	const route = "/liveops/opsAppDeploy/sample/subcribe"
	call("POST", route, "owner", request, "200")
	call("POST", route, "owner", request, "200")
	call("POST", route, "foreign", request, "201")
	call("POST", route, "owner", strings.Replace(request, "sub-a", "sub-b", 1), "201")
	list := call("POST", SubscribePrefix+"/list", "owner", `{"status":"success"}`, "200").objects("data")
	if len(list) != 1 || list[0].string("executor") != "local-control" {
		t.Fatal(list)
	}
	jobID := list[0].string("jobId")
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM liveops_deployment_doc
WHERE family=$1 AND id=$2 AND payload->>'subSubscribeId'='sub-a' AND payload->>'status'='success'`, modelJobFamily, jobID).Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	unsupported := call("POST", Prefix+"/save", "owner", `{"amName":"外部模板","amVersion":"1","amType":"app","share":"N","steps":[{"stepType":"script","stepName":"外部","execUser":"ops","script":"echo fixture"}]}`, "200").string("data")
	call("POST", SubscribePrefix+"/config/save", "owner", fmt.Sprintf(`{"service":"other-job","serviceName":"外部验收","projectId":"provisioning","amId":%q}`, unsupported), "200")
	call("POST", "/liveops/opsAppDeploy/other-job/subcribe", "owner", strings.Replace(request, "sub-a", "sub-c", 1), "201")
	if err := db.QueryRow(`SELECT count(*) FROM liveops_deployment_doc WHERE family=$1 AND payload->>'subSubscriptionId'='sub-c'`, subscriptionFamily).Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}
