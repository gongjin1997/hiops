package definition_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"

	"hiops/internal/cmdb/definition"
	"hiops/internal/httpx"
	"hiops/internal/testkit/assettest"
	"hiops/internal/testkit/sampleproduct"
)

type definitionDoc = map[string]any

func definitionURL(env, resource string) string {
	return "/api/v1/environments/" + env + "/cmdb/" + resource
}

func definitionCall(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, body any, status int) definitionDoc {
	t.Helper()
	res := h.DoRaw(method, path, body, nil)
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	var out definitionDoc
	if err != nil || res.StatusCode != status || json.Unmarshal(data, &out) != nil {
		t.Fatalf("%s %s status=%d, expected %d and JSON", method, path, res.StatusCode, status)
	}
	if status >= 400 && bytes.Contains(data, []byte("private-marker")) {
		t.Fatal("request content reflected in error")
	}
	return out
}

// Include seq, every stored document and the successful domain audits. A
// rejected PUT must leave the old document intact, not just the row count.
func definitionState(t *testing.T, db *sql.DB, env string) string {
	t.Helper()
	var state string
	err := db.QueryRowContext(t.Context(), `SELECT jsonb_build_array(
 (SELECT jsonb_agg(to_jsonb(p) ORDER BY id) FROM cmdb_processes p),
 (SELECT jsonb_agg(to_jsonb(g) ORDER BY id) FROM cmdb_dynamic_groups g),
 (SELECT jsonb_agg(to_jsonb(a) ORDER BY id) FROM audit_env_events a WHERE environment_id=$1
 AND action IN ('cmdb.process.save','cmdb.dynamic_group.save') AND outcome='success'))::text`, env).Scan(&state)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func assertDefinitionFields(t *testing.T, out definitionDoc, want ...string) {
	t.Helper()
	problem := out["error"].(definitionDoc)
	if problem["code"] != httpx.ErrCodeValidationFailed || problem["message"] == "" {
		t.Fatal("missing validation failure")
	}
	var got []string
	for _, entry := range problem["details"].(definitionDoc)["fields"].([]any) {
		field := entry.(definitionDoc)
		if strings.TrimSpace(field["message"].(string)) == "" {
			t.Fatal("missing field message")
		}
		got = append(got, field["field"].(string))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("fields %v, want %v", got, want)
	}
}

func definitionInput(resource, name string) definitionDoc {
	in := definitionDoc{"name": name}
	if resource == "dynamic-groups" {
		in["conditions"] = texts()
	}
	return in
}

func TestCMDBDefinitionRejectedWritesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	for _, resource := range []string{"processes", "dynamic-groups"} {
		base := definitionURL(h.EnvID, resource)
		good := definitionCall(t, h, "POST", base, definitionInput(resource, "保留记录"), 201)
		id := good["id"].(string)
		state := definitionState(t, h.EnvDB(), h.EnvID)
		reject := func(method, path string, in any, status int, fields ...string) {
			t.Helper()
			out := definitionCall(t, h, method, path, in, status)
			if status == 422 {
				assertDefinitionFields(t, out, fields...)
			}
			if state != definitionState(t, h.EnvDB(), h.EnvID) {
				t.Fatal("rejected write changed storage or audit")
			}
		}
		for _, method := range []string{"POST", "PUT"} {
			path := base
			if method == "PUT" {
				path += "/" + id
			}
			if resource == "processes" {
				reject(method, path, definitionDoc{}, 422, "name")
				reject(method, path, definitionDoc{"name": "　 ", "port": 65536, "hostIds": []string{"ok", " ", "private-marker\x00"}, "workDir": "private-marker\x00", "processName": "private-marker\x00"}, 422, "name", "processName", "port", "workDir", "hostIds[1]", "hostIds[2]")
				reject(method, path, definitionDoc{"name": "private-marker", "port": -1}, 422, "port")
				reject(method, path, definitionDoc{"name": "private-marker", "port": 1.5}, 422, "port")
				reject(method, path, definitionDoc{"name": "private-marker", "hostNames": texts("node-one")}, 422, "hostNames")
				reject(method, path, definitionDoc{"name": "invalid", "hostIds": nil}, 422, "hostIds")
			} else {
				reject(method, path, definitionDoc{}, 422, "name", "conditions")
				reject(method, path, definitionDoc{"name": "有效", "conditions": nil}, 422, "conditions")
				reject(method, path, definitionDoc{"name": "有效", "matchField": "hostName", "matchPattern": "x"}, 422, "conditions", "matchField", "matchPattern")
				reject(method, path, definitionDoc{"name": "有效", "conditions": texts(), "description": "private-marker\x00"}, 422, "description")
			}
			for _, key := range []string{"id", "appid", "appId", "projectId", "envId", "updatedBy", "updatedAt", "matchedHosts"} {
				in := definitionInput(resource, "保留记录")
				in[key] = "private-marker"
				reject(method, path, in, 422, key)
			}
			reject(method, path, definitionDoc{"name": strings.Repeat("z", 64<<10)}, 400)
			reject(method, path, nil, 400)
		}
		reject("PUT", base+"/%20", definitionInput(resource, "private-marker"), 422, "id")
	}
	t.Log("four writes rejected semantic, malformed, oversized and identity inputs with unchanged documents and success audits")
}

func assertDefinitionSaved(t *testing.T, h *sampleproduct.ClusterHarness, resource string, doc definitionDoc, expectedAudits int) {
	t.Helper()
	id := doc["id"].(string)
	if id == "" || doc["appid"] != h.EnvServer().LegacyAppID() || doc["updatedBy"] == "" {
		t.Fatal("server metadata")
	}
	if _, err := time.Parse(time.RFC3339, doc["updatedAt"].(string)); err != nil {
		t.Fatal("update time")
	}
	from, action, details := "cmdb_processes", "cmdb.process.save", `jsonb_build_object('processName',process_name,'port',port,'workDir',work_dir)`
	if resource == "dynamic-groups" {
		from, action, details = "cmdb_dynamic_groups", "cmdb.dynamic_group.save", `jsonb_build_object('conditions',conditions,'description',description)`
	}
	var app, actor, name string
	var at time.Time
	var raw []byte
	var stored definitionDoc
	err := h.EnvDB().QueryRowContext(t.Context(), "SELECT app_id,updated_by,updated_at,name,"+details+" FROM "+from+" WHERE id=$1", id).Scan(&app, &actor, &at, &name, &raw)
	if err != nil || json.Unmarshal(raw, &stored) != nil || app != doc["appid"] || name != doc["name"] || actor != doc["updatedBy"] || at.UTC().Format(time.RFC3339) != doc["updatedAt"] {
		t.Fatal("stored definition and response disagree", err)
	}
	for key, value := range stored {
		if !reflect.DeepEqual(value, doc[key]) {
			t.Fatalf("stored %s=%v, response %v", key, value, doc[key])
		}
	}
	var count int
	if err := h.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action=$2 AND resource_id=$3 AND resource_type='cmdb' AND actor_id=$4 AND outcome='success' AND detail->>'name'=$5`, h.EnvID, action, id, doc["updatedBy"], doc["name"]).Scan(&count); err != nil || count != expectedAudits {
		t.Fatalf("unexpected %s audit count %d, err=%v", resource, count, err)
	}
}

// addHost 登记一台主机，返回它的编号。
func addHost(t *testing.T, h *sampleproduct.ClusterHarness, name, address string, fields definitionDoc) string {
	t.Helper()
	body := definitionDoc{"hostName": name, "address": address}
	maps.Copy(body, fields)
	return definitionCall(t, h, "POST", "/api/v1/environments/"+h.EnvID+"/hosts", body, 201)["id"].(string)
}

func texts(values ...string) []any {
	out := []any{}
	for _, value := range values {
		out = append(out, value)
	}
	return out
}

func TestCMDBProcessWritesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	one, two := addHost(t, h, "node-one", "192.0.2.11", nil), addHost(t, h, "node-two", "192.0.2.12", nil)
	procs := definitionURL(h.EnvID, "processes")
	p := definitionCall(t, h, "POST", procs, definitionDoc{"name": " 订单接口 "}, 201)
	if p["name"] != "订单接口" || p["port"] != float64(0) || !reflect.DeepEqual(p["hosts"], texts()) || p["hostNames"] != nil || p["processName"] != "" || p["workDir"] != "" {
		t.Fatalf("process defaults %v", p)
	}
	assertDefinitionSaved(t, h, "processes", p, 1)
	path := procs + "/" + p["id"].(string)
	// 只存主机编号，去重保序。
	p = definitionCall(t, h, "PUT", path, definitionDoc{"name": "订单接口", "port": 65535, "workDir": " /demo/work ", "processName": " sample worker ",
		"hostIds": texts(two, one, two)}, 200)
	if p["port"] != float64(65535) || p["workDir"] != "/demo/work" || p["processName"] != "sample worker" || len(p["hosts"].([]any)) != 2 {
		t.Fatalf("process input changed: %v", p)
	}
	var ids []string
	if err := h.EnvDB().QueryRowContext(t.Context(), `SELECT host_ids FROM cmdb_processes WHERE id=$1`, p["id"]).Scan(pq.Array(&ids)); err != nil || !reflect.DeepEqual(ids, []string{two, one}) {
		t.Fatalf("stored hosts %v, err=%v", ids, err)
	}
	assertDefinitionSaved(t, h, "processes", p, 2)

	// 主机改名后，进程跟着显示新名称。
	definitionCall(t, h, "PUT", "/api/v1/environments/"+h.EnvID+"/hosts/"+one, definitionDoc{"revision": 1, "hostName": "node-first"}, 200)
	list := definitionCall(t, h, "GET", procs, nil, 200)
	item := list["items"].([]any)[0].(definitionDoc)
	if list["total"] != float64(1) || len(item["hosts"].([]any)) != 2 || item["hosts"].([]any)[0].(definitionDoc)["hostName"] != "node-two" {
		t.Fatalf("process list %v", list)
	}
	if first := item["hosts"].([]any)[1].(definitionDoc); first["id"] != one || first["hostName"] != "node-first" || first["address"] != "192.0.2.11" || first["state"] != "unknown" {
		t.Fatalf("host without an agent must be unknown: %v", first)
	}

	out := definitionCall(t, h, "PUT", path, definitionDoc{"name": "订单接口", "hostIds": []string{one, "missing"}}, 422)
	assertDefinitionFields(t, out, "hostIds[1]")
	p = definitionCall(t, h, "PUT", path, definitionDoc{"name": "订单接口", "hostIds": []string{one, one}}, 200)
	if len(p["hosts"].([]any)) != 1 || p["hosts"].([]any)[0].(definitionDoc)["hostName"] != "node-first" || p["workDir"] != "" {
		t.Fatalf("host ids %v", p)
	}
	definitionCall(t, h, "PUT", procs+"/missing", definitionDoc{"name": "订单接口"}, 404)
	definitionCall(t, h, "DELETE", path, nil, 200)
	definitionCall(t, h, "DELETE", path, nil, 404)
}

// 接入了 hiops-agent 的主机，按最近一次采集到的进程名核对。
func TestCMDBProcessObservedStatePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	id := addHost(t, h, "node-one", "192.0.2.11", nil)
	if _, err := h.DB.ExecContext(t.Context(), `INSERT INTO node_agents(id,environment_id,name,address,host_asset_id,token_hash) VALUES('agent-1',$1,'node-one','192.0.2.11',$2,'process-state')`, h.EnvID, id); err != nil {
		t.Fatal(err)
	}
	report := func(at time.Time, names ...string) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), `INSERT INTO cmdb_instances(kind,id,payload) VALUES('node_asset_inventory','agent-1',
 jsonb_build_object('id','agent-1','observedAt',$1::text,'snapshot',jsonb_build_object('processes',$2::jsonb)))
 ON CONFLICT(kind,id) DO UPDATE SET payload=EXCLUDED.payload`, at.UTC().Format(time.RFC3339Nano), string(encode(t, names))); err != nil {
			t.Fatal(err)
		}
	}
	procs := definitionURL(h.EnvID, "processes")
	state := func(name string) any {
		t.Helper()
		p := definitionCall(t, h, "POST", procs, definitionDoc{"name": "核对", "processName": name, "hostIds": []string{id}}, 201)
		return p["hosts"].([]any)[0].(definitionDoc)["state"]
	}
	report(time.Now(), "nginx", "very-long-proce")
	for name, want := range map[string]string{
		"nginx": "running", "/usr/sbin/nginx -g": "running", "very-long-process-name": "running", "redis-server": "missing", "": "unknown",
	} {
		if got := state(name); got != want {
			t.Fatalf("%q is %v, want %s", name, got, want)
		}
	}
	for state, want := range map[string]int{"running": 3, "missing": 1, "unknown": 1} {
		var list definition.CMDBProcessList
		h.API("GET", procs+"?filter[state]="+state+"&pageSize=1", nil, 200, &list)
		if list.Total != want || len(list.Items) != 1 || list.Items[0].Hosts[0].State != state {
			t.Fatalf("state %s got %+v", state, list)
		}
	}
	report(time.Now().Add(time.Hour), "nginx")
	if got := state("nginx"); got != "unknown" {
		t.Fatalf("future report says %v", got)
	}
	report(time.Now().Add(-time.Hour), "nginx")
	if got := state("nginx"); got != "unknown" {
		t.Fatalf("stale report says %v", got)
	}
	report(time.Now())
	if got := state("nginx"); got != "unknown" {
		t.Fatalf("empty report says %v", got)
	}
}

func encode(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestCMDBDynamicGroupWritesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	groups := definitionURL(h.EnvID, "dynamic-groups")
	g := definitionCall(t, h, "POST", groups, definitionInput("dynamic-groups", " 业务分组 "), 201)
	if g["name"] != "业务分组" || !reflect.DeepEqual(g["conditions"], texts()) || g["description"] != "" {
		t.Fatalf("group defaults %v", g)
	}
	assertDefinitionSaved(t, h, "dynamic-groups", g, 1)
	path := groups + "/" + g["id"].(string)
	g = definitionCall(t, h, "PUT", path, definitionDoc{"name": "业务分组", "conditions": []definitionDoc{{"field": "hostName", "op": "contains", "value": " [Ab].* "}}, "description": " 说明 "}, 200)
	if g["description"] != "说明" || g["conditions"].([]any)[0].(definitionDoc)["value"] != "[Ab].*" {
		t.Fatal(g)
	}
	assertDefinitionSaved(t, h, "dynamic-groups", g, 2)
	for _, input := range []definitionDoc{{}, {"conditions": nil}, {"conditions": "wrong"}, {"conditions": make([]any, 11)}} {
		assertDefinitionFields(t, definitionCall(t, h, "POST", groups+"/preview", input, 422), "conditions")
	}
	for _, bad := range []struct {
		condition any
		field     string
	}{
		{"x", "conditions[0]"},
		{definitionDoc{"field": "hostName", "op": "contains", "value": "a", "extra": "b"}, "conditions[0]"},
		{definitionDoc{"field": "unknown", "op": "contains", "value": "a"}, "conditions[0].field"},
		{definitionDoc{"field": "hostName", "op": "like", "value": "a"}, "conditions[0].op"},
		{definitionDoc{"field": "hostName", "op": "equals", "value": " "}, "conditions[0].value"},
		{definitionDoc{"field": "label", "op": "equals", "value": "a"}, "conditions[0].key"},
		{definitionDoc{"field": "hostName", "key": "a", "op": "equals", "value": "a"}, "conditions[0].key"},
	} {
		assertDefinitionFields(t, definitionCall(t, h, "PUT", path, definitionDoc{"name": "业务分组", "conditions": []any{bad.condition}}, 422), bad.field)
	}
	assertDefinitionFields(t, definitionCall(t, h, "PUT", path, definitionDoc{"name": "业务分组", "conditions": texts(), "matchField": "hostName"}, 422), "matchField")
	definitionCall(t, h, "PUT", groups+"/missing", definitionInput("dynamic-groups", "业务分组"), 404)
}

func TestCMDBDynamicGroupConditionsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	topology := definitionURL(h.EnvID, "topology")
	node := func(name, level, parent string) string {
		return definitionCall(t, h, "POST", topology, definitionDoc{"name": name, "level": level, "parentId": parent}, 201)["id"].(string)
	}
	business := node("交易", "business", "")
	module := node("支付", "module", node("主集群", "cluster", business))
	groups := definitionURL(h.EnvID, "dynamic-groups")
	// 还没有主机时也能按已有业务节点建立分组和预览。
	target := definitionDoc{"field": "topologyNode", "op": "equals", "value": business}
	if got := definitionCall(t, h, "POST", groups+"/preview", definitionDoc{"conditions": []any{target}}, 200); got["total"] != float64(0) {
		t.Fatal(got)
	}
	web := addHost(t, h, "web-1", "192.0.2.21", definitionDoc{"topologyNodeId": module, "labels": definitionDoc{"env": "Prod", "空": ""}})
	job := addHost(t, h, "job-1", "192.0.2.22", definitionDoc{"lifecycleStatus": "maintenance", "labels": definitionDoc{"env": "test"}})
	gone := addHost(t, h, "web-2", "192.0.2.23", definitionDoc{"topologyNodeId": module})
	definitionCall(t, h, "PUT", "/api/v1/environments/"+h.EnvID+"/hosts/"+gone+"/lifecycle", definitionDoc{"revision": 1, "status": "retired"}, 200)

	condition := func(field, op, value string) definitionDoc {
		return definitionDoc{"field": field, "op": op, "value": value}
	}
	label := func(key, op, value string) definitionDoc {
		return definitionDoc{"field": "label", "key": key, "op": op, "value": value}
	}
	for _, tc := range []struct {
		conditions []any
		want       []any
	}{
		{[]any{}, texts(job, web)},
		{[]any{condition("hostName", "contains", "WEB")}, texts(web)},
		{[]any{condition("hostName", "notEquals", "web-1")}, texts(job)},
		{[]any{condition("topologyNode", "equals", module)}, texts(web)},
		{[]any{condition("topologyNode", "equals", business)}, texts(web)},
		{[]any{condition("topologyNode", "notEquals", business)}, texts(job)},
		{[]any{condition("lifecycleStatus", "equals", "maintenance")}, texts(job)},
		{[]any{label("env", "equals", "prod")}, texts(web)},
		{[]any{label("env", "notEquals", "prod")}, texts(job)},
		{[]any{label("空", "equals", "")}, texts(web)},
		{[]any{condition("hostName", "contains", "-1"), label("env", "equals", "test")}, texts(job)},
		{[]any{condition("hostName", "contains", "web"), label("env", "equals", "test")}, texts()},
	} {
		var got definition.CMDBGroupMembers
		h.API("POST", groups+"/preview", definitionDoc{"conditions": tc.conditions}, 200, &got)
		ids := make([]any, len(got.Items))
		for i, member := range got.Items {
			ids[i] = member.ID
		}
		if !reflect.DeepEqual(ids, tc.want) || got.Total != len(tc.want) {
			t.Fatalf("%v matched %v, want %v", tc.conditions, got, tc.want)
		}
	}
	before := definitionState(t, h.EnvDB(), h.EnvID)
	for _, tc := range []struct{ op, value, key string }{
		{"notEquals", "missing", "value"}, {"equals", "交易", "value"}, {"contains", business, "op"},
	} {
		bad := definitionDoc{"conditions": []any{condition("topologyNode", tc.op, tc.value)}}
		key := "conditions[0]." + tc.key
		assertDefinitionFields(t, definitionCall(t, h, "POST", groups+"/preview", bad, 422), key)
		bad["name"] = "错误分组"
		assertDefinitionFields(t, definitionCall(t, h, "POST", groups, bad, 422), key)
	}
	if before != definitionState(t, h.EnvDB(), h.EnvID) {
		t.Fatal("错误条件写入了动态分组")
	}
	saved := definitionCall(t, h, "POST", groups, definitionDoc{"name": "交易主机", "conditions": []any{condition("topologyNode", "equals", business)}}, 201)
	if saved["matchedCount"] != float64(1) || saved["matchedHostIds"] != nil || saved["matchedHosts"] != nil || before == definitionState(t, h.EnvDB(), h.EnvID) {
		t.Fatalf("saved group %v", saved)
	}
	var members definition.CMDBGroupMembers
	h.API("GET", groups+"/"+saved["id"].(string)+"/members", nil, 200, &members)
	if len(members.Items) != 1 || members.Items[0].ID != web || members.Items[0].HostName != "web-1" {
		t.Fatalf("unexpected members: %+v", members)
	}
	h.API("GET", groups+"/missing/members", nil, 404, nil)
	list := definitionCall(t, h, "GET", definitionURL(h.EnvID, "dynamic-groups"), nil, 200)
	if !reflect.DeepEqual(list["items"], []any{any(saved)}) {
		t.Fatalf("group list %v", list)
	}
}

func TestCMDBDefinitionAuthorityAndScopePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	other := *h
	other.EnvID = assettest.Environment(t, h, "definitions-elsewhere")
	a, b := h.EnvDB(), other.EnvDB()
	var account struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	h.API("POST", "/api/v1/accounts", definitionDoc{"username": "definition-editor", "name": "定义维护员"}, 201, &account)
	user := *h
	user.AdminCookie, user.CSRFCookie = nil, nil
	member := "/api/v1/system/environments/" + h.EnvID + "/members/" + account.Account.ID
	setLevel := func(level string) { h.API("PUT", member, definitionDoc{"level": level}, 200, nil) }
	login := func(password string) {
		t.Helper()
		user.AdminCookie, user.CSRFCookie = nil, nil
		res := user.DoRaw("POST", "/api/v1/login", definitionDoc{"username": "definition-editor", "password": password}, nil)
		defer res.Body.Close()
		for _, cookie := range res.Cookies() {
			switch cookie.Name {
			case httpx.SessionCookieName:
				user.AdminCookie = cookie
			case httpx.CSRFCookieName:
				user.CSRFCookie = cookie
			}
		}
		if res.StatusCode != 200 || user.AdminCookie == nil || user.CSRFCookie == nil {
			t.Fatal("login failed")
		}
	}
	denied := func(env string, code int, resources ...string) {
		t.Helper()
		beforeA, beforeB := definitionState(t, a, h.EnvID), definitionState(t, b, other.EnvID)
		for _, resource := range resources {
			url := definitionURL(env, resource)
			definitionCall(t, &user, "POST", url, definitionDoc{"name": "private-marker"}, code)
			definitionCall(t, &user, "PUT", url+"/original", definitionDoc{"name": "private-marker"}, code)
		}
		if beforeA != definitionState(t, a, h.EnvID) || beforeB != definitionState(t, b, other.EnvID) {
			t.Fatal("denied request changed state")
		}
	}
	denied(h.EnvID, 401, "processes", "dynamic-groups")
	setLevel("read")
	login(account.TemporaryPassword)
	pass := "Edit!6" + account.Account.ID
	definitionCall(t, &user, "POST", "/api/v1/me/password", definitionDoc{"current": account.TemporaryPassword, "new": pass}, 200)
	login(pass)
	denied(h.EnvID, 403, "processes", "dynamic-groups")
	setLevel("operate")
	denied(h.EnvID, 403, "dynamic-groups")
	for _, resource := range []string{"processes", "dynamic-groups"} {
		if resource == "dynamic-groups" {
			setLevel("manage")
		}
		url := definitionURL(h.EnvID, resource)
		doc := definitionCall(t, &user, "POST", url, definitionInput(resource, "本人登记"), 201)
		id := doc["id"].(string)
		// The same record key in a different authorized schema is independent.
		if _, err := b.ExecContext(t.Context(), seedDefinition[resource], id, other.EnvServer().LegacyAppID()); err != nil {
			t.Fatal(err)
		}
		remote := definitionCall(t, &other, "PUT", definitionURL(other.EnvID, resource)+"/"+id, definitionInput(resource, "另一环境"), 200)
		assertDefinitionSaved(t, &other, resource, remote, 1)
		beforeB := definitionState(t, b, other.EnvID)
		headers := map[string]string{"X-User-Id": "private-marker", "X-Project-Id": other.EnvID}
		res := user.DoRaw("PUT", url+"/"+id, definitionInput(resource, "本人登记"), headers)
		var updated definitionDoc
		err := json.NewDecoder(res.Body).Decode(&updated)
		res.Body.Close()
		if res.StatusCode != 200 || err != nil || updated["id"] != id || updated["updatedBy"] != account.Account.ID || doc["updatedBy"] != account.Account.ID {
			t.Fatal("wrong actor or resource")
		}
		assertDefinitionSaved(t, h, resource, updated, 2)
		if beforeB != definitionState(t, b, other.EnvID) {
			t.Fatal("other environment changed")
		}
	}
	denied(other.EnvID, 404, "processes", "dynamic-groups")
	h.API("DELETE", member, nil, 200, nil)
	denied(h.EnvID, 404, "processes", "dynamic-groups")
	t.Log("anonymous 401, read 403, operate process only, manage both, foreign and revoked 404, same keys isolated and actor-bound audits")
}

var seedDefinition = map[string]string{
	"processes":      `INSERT INTO cmdb_processes(id,app_id,name,updated_by) VALUES($1,$2,'归属核对','op')`,
	"dynamic-groups": `INSERT INTO cmdb_dynamic_groups(id,app_id,name,conditions,updated_by) VALUES($1,$2,'归属核对','[]','op')`,
}

func TestCMDBDefinitionOwnershipPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db := h.EnvDB()
	app := h.EnvServer().LegacyAppID()
	for resource, insert := range seedDefinition {
		for _, bad := range []any{nil, "", "  "} {
			_, err := db.ExecContext(t.Context(), insert, "invalid", bad)
			var pg *pq.Error
			if !errors.As(err, &pg) || pg.Code != "23514" && pg.Code != "23502" {
				t.Fatalf("%s must reject missing or blank owner: %v", resource, err)
			}
		}
		for _, owner := range []string{app, "foreign"} {
			if _, err := db.ExecContext(t.Context(), insert, owner, owner); err != nil {
				t.Fatal(err)
			}
			before := definitionState(t, db, h.EnvID)
			path := definitionURL(h.EnvID, resource) + "/" + owner
			if owner == app {
				saved := definitionCall(t, h, "PUT", path, definitionInput(resource, "更新记录"), 200)
				assertDefinitionSaved(t, h, resource, saved, 1)
			} else {
				definitionCall(t, h, "PUT", path, definitionInput(resource, "private-marker"), 404)
				if before != definitionState(t, db, h.EnvID) {
					t.Fatal("foreign owner overwritten")
				}
			}
		}
	}
}
