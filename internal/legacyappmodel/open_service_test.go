package legacyappmodel

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestAppModelOpenServiceQueries(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
('op_service_model_t','service-a','{"appId":"owner","serverName":"验收服务","serverCode":"open-a","appModelID":"template","machineInfo":{"region":"region-a","secret":"must-omit"},"accountInfo":[{"account":"account-a","secret":"must-omit"}]}'),
('op_service_model_t','service-b','{"appId":"outside","serverName":"验收服务","serverCode":"open-a"}')`); err != nil {
		t.Fatal(err)
	}
	m := http.NewServeMux()
	Register(m, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, m)
	mode := OpenServicePrefix + "/queryOpenServer"
	result := call("POST", mode, "owner", `{"serverName":"验收","pageNum":1,"pageSize":15}`, "200")
	if result["total"] != float64(1) || len(result.objects("data")) != 1 || strings.Contains(fmt.Sprint(result), "must-omit") {
		t.Fatal(result)
	}
	entry := result.objects("data")[0]
	if entry.string("modeId") != "service-a" || objectField(entry, "machineInfo").string("region") != "region-a" {
		t.Fatal(entry)
	}
	result = call("POST", OpenServicePrefix+"/queryServerName", "owner", `{"serverCode":"open-a"}`, "200")
	if len(result.objects("data")) != 1 || result.objects("data")[0].string("serverName") != "验收服务" || result.objects("data")[0]["accountInfo"] != nil {
		t.Fatal(result)
	}
	result = call("POST", mode, "outside", `{"modeId":"service-a"}`, "200")
	if len(result.objects("data")) != 0 {
		t.Fatal(result)
	}
}
