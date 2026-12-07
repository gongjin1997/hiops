package legacycmdb

import (
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestInstanceAndMasterDataContract(t *testing.T) {
	db := modelDB(t)
	mux := http.NewServeMux()
	Register(mux, db, nil)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ends := []side{{srv.URL, map[string]string{}}}
	if j := os.Getenv("LIVEOPS_CMDB_ORACLE_URL"); j != "" {
		ends = append(ends, side{j, map[string]string{}})
	}
	n := 0
	call := func(method, path string, in any, track string, expected bool) map[string]any {
		t.Helper()
		n++
		var first map[string]any
		for _, e := range ends {
			out := e.req(t, method, path, in)
			if track != "" && out["ret"] == float64(0) {
				var row map[string]any
				switch data := out["data"].(type) {
				case map[string]any:
					row = data
				case []any:
					if len(data) > 0 {
						row = data[0].(map[string]any)
					}
				}
				if row == nil {
					t.Fatalf("missing %s in %v", track, out)
				}
				for _, k := range []string{"id", "inst_id"} {
					if id, ok := row[k].(string); ok {
						if !cmUUID.MatchString(id) {
							t.Fatalf("expected generated %s", k)
						}
						e.ids[track+"-"+k] = id
					}
				}
			}
			out = e.clean(t, out).(map[string]any)
			if first == nil {
				first = out
			} else if !reflect.DeepEqual(first, out) {
				t.Errorf("case %d %s %s\nGo %v\nrelease %v", n, method, path, first, out)
			}
		}
		if (first["ret"] == float64(0)) != expected {
			t.Fatalf("case %d %s %s: %v", n, method, path, first)
		}
		return first
	}
	const root = "/modelinstance"
	const roles = "/authority/role"
	call("POST", "/modelgroup", map[string]any{"uniqueId": "g_perm", "groupName": "授权验收", "appid": "cm-app"}, "group", true)
	role := map[string]any{"roleCode": "officialUser", "roleName": "正式用户", "w3AccountList": []string{"cm-editor"}}
	call("POST", roles, role, "role", true)
	call("POST", roles, role, "", false)
	call("GET", roles+"?roleCode=officialUser", nil, "", true)
	role["id"] = "$role-id"
	role["description"] = "验收权限"
	call("PUT", roles, role, "", true)
	model := map[string]any{"uniqueId": "instance_native", "modelName": "数据实例", "appid": "cm-app", "scope": 1}
	call("POST", "/model", model, "model", true)
	call("POST", root, map[string]any{"model_id": "instance_native", "account_id": "one", "obj_name": "待授权", "association_type": "bound"}, "", false)
	call("PUT", roles+"/updatePerm", map[string]any{"id": "$role-id", "modelConfig": []any{map[string]any{"uniqueId": "g_perm", "modelPermList": []any{map[string]any{"uniqueId": "instance_native", "operations": []string{"save", "update", "delete"}}}}}}, "", true)
	call("GET", roles+"?id=$role-id", nil, "", true)
	call("POST", "/modelcolumns", map[string]any{"uniqueId": "instance_native", "propertyId": "size", "propertyName": "大小", "fieldType": 1, "source": "0"}, "field", true)
	call("POST", root, map[string]any{"model_id": "instance_native", "obj_name": "样例", "association_type": "bound"}, "", false)
	sample := map[string]any{"model_id": "instance_native", "account_id": "one", "obj_name": "样例", "association_type": "bound", "size": "42", "custom": "原始", "appid": "forged", "created_by": "spoof"}
	call("POST", root, sample, "asset", true)
	qs := root + "/list?model_id=instance_native"
	read := call("GET", qs+"&keyword=on&pageNumber=1&pageSize=10", nil, "", true)
	row := read["data"].([]any)[0].(map[string]any)
	if row["size"] != float64(42) || row["created_by"] != "cm-editor" || row["appid"] != "cm-app" {
		t.Fatal(row)
	}
	call("PUT", root, map[string]any{"id": "$asset-id", "model_id": "instance_native", "size": "43", "obj_name": "修改"}, "", true)
	call("GET", qs+"&inst_id=$asset-inst_id", nil, "", true)
	call("PUT", root, map[string]any{"id": "$asset-id", "model_id": "instance_native", "size": "bad"}, "", false)
	call("PUT", root, map[string]any{"id": "missing", "model_id": "instance_native"}, "", false)
	feed := map[string]any{"enterprise": map[string]any{"appId": "cm-app", "sourceName": "企业", "data": "corp"}, "region": []any{map[string]any{"appId": "cm-app", "sourceName": "区域", "data": "r1"}}, "security": []any{map[string]any{"appId": "cm-app", "sourceName": "安全域", "data": "s1", "belong": "r1#s1"}}}
	call("POST", root+"/receiveMainData", feed, "", true)
	call("GET", root+"/list?model_id=m_tenant&keyword=corp", nil, "enterprise", true)
	call("GET", root+"/detail?model_id=m_tenant&association_type=m_region_bk_mainline_m_tenant&inst_id=$enterprise-inst_id", nil, "region", true)
	call("GET", root+"/detail?model_id=m_region&association_type=m_security_area_bk_mainline_m_region&inst_id=$region-inst_id", nil, "security", true)
	call("POST", root+"/receiveMainData", feed, "", true)
	call("GET", root+"/list?model_id=m_security_area&belong=$region-inst_id", nil, "", true)
	var count int
	if err := db.QueryRow("SELECT count(*) FROM legacy_cmdb_documents WHERE kind IN ('cmdb_m_region_t','cmdb_m_security_area_t','cmdb_m_tenant_t')").Scan(&count); err != nil || count != 3 {
		t.Fatal(count, err)
	}
	call("POST", "/model", map[string]any{"uniqueId": "m_grant_placeholder", "modelName": "测试模型", "appid": "cm-app", "scope": 1}, "unrelated", true)
	denied := ends[0].req(t, "POST", root, map[string]any{"model_id": "m_grant_placeholder", "obj_name": "受限资源", "account_id": "tenant", "association_type": "bound"})
	if denied["msg"] != "暂无修改权限!" || denied["status"] != float64(400) {
		t.Fatalf("wrong-model grant: %v", denied)
	}
	// The published install ships m_tenant as a built-in model. Seed that catalog object in both isolated stores.
	if _, err := db.Exec(`INSERT INTO legacy_cmdb_documents(kind,id,payload) VALUES('model','cm-tenant-builtin','{"id":"cm-tenant-builtin","uniqueId":"m_tenant","appid":"cmdb_system"}')`); err != nil {
		t.Fatal(err)
	}
	if len(ends) == 2 {
		seed := `{"cmdb_model_t":[{"id":"cm-tenant-builtin","unique_id":"m_tenant","appid":"cmdb_system"}]}`
		resp, err := http.Post(ends[1].url+"/liveops/cmdb/__oracle/seed", "application/json", strings.NewReader(seed))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	call("PUT", roles+"/updatePerm", map[string]any{"id": "$role-id", "modelConfig": []any{map[string]any{"uniqueId": "g_perm", "modelPermList": []any{map[string]any{"uniqueId": "instance_native", "operations": []string{"save", "update", "delete"}}, map[string]any{"uniqueId": "m_tenant", "operations": []string{"delete"}}}}}}, "", true)
	call("DELETE", root+"?model_id=m_tenant&id=$enterprise-id", nil, "", true)
	for _, k := range []string{"m_tenant", "m_region", "m_security_area"} {
		v := call("GET", root+"/list?model_id="+k, nil, "", true)
		if len(v["data"].([]any)) != 0 {
			t.Fatal(v)
		}
	}
	call("DELETE", root+"?model_id=instance_native&id=$asset-id", nil, "", true)
	call("DELETE", root+"?model_id=instance_native&id=$asset-id", nil, "", false)
	call("DELETE", "/modelcolumns?id=$field-id", nil, "", true)
	call("DELETE", "/model?id=$model-id", nil, "", true)
	if e := db.QueryRow("SELECT count(*) FROM legacy_cmdb_documents WHERE kind LIKE 'cmdb_%_t'").Scan(&count); e != nil || count != 0 {
		t.Fatal(count, e)
	}
	call("DELETE", roles+"?id=$role-id", nil, "", true)
	call("DELETE", "/model?id=$unrelated-id", nil, "", true)
	call("DELETE", "/modelgroup?id=$group-id", nil, "", true)
	t.Logf("%d HTTP comparisons across instance operations and modeling prerequisites, %d implementations", n, len(ends))
}
