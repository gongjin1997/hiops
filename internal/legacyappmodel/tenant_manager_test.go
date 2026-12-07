package legacyappmodel

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestAppModelTenantManagerLifecycle(t *testing.T) {
	db := modelDB(t)
	mux := http.NewServeMux()
	var audited []string
	Register(mux, db, func(h http.Handler) http.Handler { return h }, func(_ *http.Request, op, id string) {
		audited = append(audited, op+" "+id)
	})
	call := appDeployFixture(t, mux)
	const body = `{"appId":"foreign","createdBy":"claimed","tenantObject":{"enterpriseName":"企业","enterprise":"enterprise-a","enterpriseType":"test","accountName":"测试账号","account":"account-a"},"e4xObject":{"regionInfo":{"region":"region-a"},"e4xTenant":{"enterprise":"enterprise-a"},"serviceList":[{"serviceName":"app-a"}]},"e4pObject":{"regionInfo":{"region":"region-a"},"serviceList":[]}}`
	call("POST", TenantManagerPrefix+"/save", "owner", strings.Replace(body, `{"serviceName":"app-a"}`, `{"serviceName":"app-a"},{"serviceName":"app-a"}`, 1), "201")
	res := call("POST", TenantManagerPrefix+"/save", "owner", body, "200")
	row := document(res["data"].(map[string]any))
	id := row.string("id")
	if row.string("appId") != "owner" || row.string("createdBy") != "trusted-account" || len(id) != 32 {
		t.Fatal(row)
	}
	const search = `{"enterprise":"enterprise-a","account_name":"测试账号","pageNum":"1","pageSize":10}`
	found := call("POST", TenantManagerPrefix+"/query", "owner", search, "200").objects("data")
	if len(found) != 1 || found[0].string("id") != id {
		t.Fatal(found)
	}
	if foreign := call("POST", TenantManagerPrefix+"/query", "foreign", search, "200").objects("data"); len(foreign) != 0 {
		t.Fatal(foreign)
	}
	edit := fmt.Sprintf(`{"id":%q,%s`, id, strings.TrimPrefix(strings.Replace(body, "测试账号", "改名", 1), "{"))
	call("POST", TenantManagerPrefix+"/modify", "foreign", edit, "201")
	res = call("POST", TenantManagerPrefix+"/modify", "owner", edit, "200")
	row = document(res["data"].(map[string]any))
	if objectField(row, "tenantObject").string("accountName") != "改名" || row.string("createdBy") != "trusted-account" {
		t.Fatal(row)
	}
	target := fmt.Sprintf(`{"id":%q}`, id)
	call("POST", TenantManagerPrefix+"/delete", "foreign", target, "201")
	call("POST", TenantManagerPrefix+"/delete", "owner", target, "200")
	if rows := call("POST", TenantManagerPrefix+"/query", "owner", "{}", "200").objects("data"); len(rows) != 0 {
		t.Fatal(rows)
	}
	if len(audited) != 3 {
		t.Fatal(audited)
	}
}
