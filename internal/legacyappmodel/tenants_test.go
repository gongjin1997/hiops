package legacyappmodel

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestAppModelTenantDataLifecycle(t *testing.T) {
	db := modelDB(t)
	m := http.NewServeMux()
	Register(m, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, m)
	fields := `"enterpriseId":"enterprise","enterpriseName":"企业","projectId":"project","projectName":"项目","account":"account","accountName":"账号","region":"region","regionName":"区域","azone":"a","azName":"AZ","securityAreaName":"安全区","securityArea":"security","flavorType":"type","flavor":"flavor","imageId":"image","number":2,"alias":"host","imageVolumes":[{"volume_size":30,"volume_category":"fast"}]`
	input := "{" + fields + ",\"e4xObject\":{" + fields + "}}"
	base := TenantPrefix
	call("POST", base+"/saveTenatDatas", "owner", strings.Replace(input, `"volume_category":"fast"`, `"extra":"fast"`, 1), "201")
	entry := call("POST", base+"/saveTenatDatas", "owner", input, "200")
	row := document(entry["data"].(map[string]any))
	id := row.string("tenantId")
	if len(id) != 32 || row.string("appId") != "owner" || row.string("createBy") != "trusted-account" {
		t.Fatal(row)
	}
	call("POST", base+"/saveTenatDatas", "owner", input, "201")
	call("POST", base+"/queryTenatDatas", "foreign", `{"appid":"owner"}`, "201")
	if found := call("POST", base+"/queryTenatDatas", "foreign", `{}`, "200").objects("data"); len(found) != 0 {
		t.Fatal(found)
	}
	update := fmt.Sprintf(`{"tid":%q,"enterpriseId":"enterprise","projectId":"project","account":"account","alias":"renamed","serviceList":[]}`, id)
	call("POST", base+"/modifyTenatDatas", "foreign", update, "201")
	call("POST", base+"/modifyTenatDatas", "owner", strings.Replace(update, `"account":"account"`, `"account":"unrelated"`, 1), "201")
	call("POST", base+"/modifyTenatDatas", "owner", update, "200")
	found := call("POST", base+"/queryTenatDatas", "owner", `{"enterpriseId":"enterprise","projectId":"project","account":"account","pageNum":1,"pageSize":1}`, "200").objects("data")
	if len(found) != 1 || found[0].string("alias") != "renamed" || found[0].string("createBy") != "trusted-account" {
		t.Fatal(found)
	}
}
