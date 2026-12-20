package cmdb_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jamesdrando/xlsgo"
	"hiops/internal/agentproto"
	"hiops/internal/audit"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/configcenter"
)

func TestAssetCatalogPostgres(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("HIOPS_TEST_DATABASE_URL is unset")
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := "cmdb_it_" + newID(true)
	if _, err := admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec("DROP SCHEMA " + schema + " CASCADE")
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	params := u.Query()
	params.Set("search_path", schema)
	u.RawQuery = params.Encode()
	db, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(Schema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(InventoryRetentionSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(SplitSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(configcenter.SplitSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE OR REPLACE FUNCTION deny_frozen_overwrite() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'frozen'; END $$;` + "\n" + audit.UnifiedAuditSchema + "\n" + audit.SignKeyIDSchema); err != nil {
		t.Fatal(err)
	}
	if err := audit.RefreshPartitionState(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	// 旧接口删主机走标记删除（决策 D59），要查占用、把关联节点和资产清单标为退役：补上这几张平台表的最小结构。
	if _, err := db.Exec(`CREATE TABLE node_agents (
 id text PRIMARY KEY, project_id text NOT NULL, name text NOT NULL, address text, disabled_at timestamptz,last_seen timestamptz,
 token_hash text NOT NULL DEFAULT 'fixture', host_asset_id text, retired_at timestamptz);
CREATE TABLE approval_resource_requests (project_id text NOT NULL, asset_id text NOT NULL, state text NOT NULL);
CREATE TABLE release_tasks (node_id text, status text);
CREATE TABLE node_service_operations (node_id text, status text);
CREATE TABLE node_agent_installs (node_id text, status text);
CREATE TABLE cmdb_inventory_assets (project_id text, id text, node_id text, retired_at timestamptz, revision bigint NOT NULL DEFAULT 1, business_group text);`); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	Register(mux, db, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.SetPathValue("project", "fixture-environment")
			if RequiresAdmin(r) && r.Header.Get("Test-Role") != "admin" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}, Options{
		DisableInstancePermissions: true,
		TransferTarget: func(ctx context.Context, r *http.Request, requested string, transfer func(*sql.Tx, string, string) error) error {
			if requested != "destination" || requestApp(r) != "app" {
				return invalid("forbidden fixture destination")
			}
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			defer tx.Rollback()
			if err := transfer(tx, "destination", "destination"); err != nil {
				return err
			}
			return tx.Commit()
		},
	})
	request := func(method, path, body, app, role string, status int) doc {
		t.Helper()
		req := httptest.NewRequest(method, Prefix+path, strings.NewReader(body))
		req.Header.Set("ops-appid", app)
		req.Header.Set("userid", "tester")
		req.Header.Set("Test-Role", role)
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		if status == 403 {
			if res.Code != 403 {
				t.Fatalf("%s %s permission got HTTP %d", method, path, res.Code)
			}
			return nil
		}
		var out struct {
			Status  int             `json:"status"`
			Data    json.RawMessage `json:"data"`
			Message string          `json:"msg"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil || res.Code != 200 || out.Status != status {
			t.Fatalf("%s %s got %d %s (%v), want %d", method, path, res.Code, res.Body.String(), err, status)
		}
		var data any
		if len(out.Data) != 0 {
			if err := json.Unmarshal(out.Data, &data); err != nil {
				t.Fatal(err)
			}
		}
		return doc{"data": data, "message": out.Message}
	}
	req := func(method, path, body string) doc { return request(method, path, body, "app", "admin", 200) }
	seed := func(kind, id, payload string) {
		t.Helper()
		if kind == cmdbAuditCatalog {
			if _, err := db.Exec(`INSERT INTO audit_env_events(project_id,actor_type,actor_id,actor_name,action,resource_type,resource_id,outcome,detail,legacy_ref)
 VALUES('fixture-environment','user','tester','tester','cmdb.seed','cmdb','/seed','success',$1::jsonb,'cmdb_log:'||$2)`, payload, id); err != nil {
				t.Fatal(err)
			}
			return
		}
		table, hasKind := tableForKind(kind)
		var err error
		if hasKind {
			_, err = db.Exec("INSERT INTO "+table+"(kind,id,payload) VALUES($1,$2,$3)", kind, id, payload)
		} else {
			_, err = db.Exec("INSERT INTO "+table+"(id,payload) VALUES($1,$2)", id, payload)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	object := func(out doc) map[string]any {
		t.Helper()
		parsed, ok := out["data"].(map[string]any)
		if !ok {
			t.Fatalf("expected response object, got %v", out)
		}
		return parsed
	}
	rows := func(out doc) []any {
		t.Helper()
		parsed, ok := out["data"].([]any)
		if !ok {
			t.Fatalf("expected response array, got %v", out)
		}
		return parsed
	}

	process := object(req("POST", "/process", `{"name":"app","processRule":"app-main"}`))
	pid := process["id"].(string)
	processOID := process["processId"].(string)
	req("PUT", "/process", `{"id":"`+pid+`","port":"9090"}`)
	req("POST", "/process/bind", `[{"id":"`+pid+`","group_id":"module","group_name":"模块"}]`)
	p := rows(req("GET", "/process?process_rule=app", ""))
	if len(p) != 1 || p[0].(map[string]any)["group_id"] != "module" {
		t.Fatalf("process result %v", p)
	}
	if found := rows(req("POST", "/process/find", `{"process_id":"`+processOID+`"}`)); len(found) != 1 || found[0].(map[string]any)["id"] != pid {
		t.Fatalf("process find should return matching process, got %v", found)
	}
	req("POST", "/process/unbind", `{"id":"`+pid+`"}`)
	request("PUT", "/process", `{"id":"`+pid+`","port":"9999"}`, "other", "admin", -1)
	seed(hostKind, "host", `{"id":"host","appid":"app","host_name":"host-a"}`)
	seed(hostProcessCatalog, "seen", `{"id":"seen","appid":"app","host_name":"host-a","process_id":"`+processOID+`"}`)
	if len(rows(req("GET", "/processhost/list?process_id="+processOID, ""))) != 1 {
		t.Fatal("process host missing")
	}
	if host := rows(req("GET", "/processhost/findHostProcess?host_name=host-a", "")); len(host) != 1 || len(host[0].(map[string]any)["processList"].([]any)) != 1 ||
		host[0].(map[string]any)["processList"].([]any)[0].(map[string]any)["process_id"] != processOID {
		t.Fatalf("host process should include bound process: %v", host)
	}
	req("DELETE", "/process?id="+pid, "")
	if len(rows(req("GET", "/processhost/list?process_id="+processOID, ""))) != 0 {
		t.Fatal("relation survived process deletion")
	}

	request("POST", "/systemuser", `{"name":"svc"}`, "app", "operator", 403)
	usr := object(req("POST", "/systemuser", `{"name":"svc","accountType":"程序运行账号"}`))
	uid := usr["id"].(string)
	req("PUT", "/systemuser", `{"id":"`+uid+`","description":"updated"}`)
	if len(rows(req("GET", "/systemuser?name=svc", ""))) != 1 {
		t.Fatal("account missing")
	}
	relation := object(req("POST", "/systemuserhost", `{"host_name":"host-a","name":"svc","home_dir":"/home/svc","uid":1101}`))
	rid := relation["id"].(string)
	req("PUT", "/systemuserhost", `{"id":"`+rid+`","gid":1102}`)
	request("DELETE", "/systemuser?id="+uid, "", "app", "admin", -1)
	if len(rows(req("GET", "/systemuserhost?host_name=host-a", ""))) != 1 {
		t.Fatal("host account missing")
	}
	req("DELETE", "/systemuserhost?id="+rid, "")
	req("DELETE", "/systemuser?id="+uid, "")

	seed(instanceKind("m_biz"), "biz", `{"id":"biz","appid":"app","inst_id":"biz"}`)
	seed(instanceKind("m_set"), "set", `{"id":"set","appid":"app","inst_id":"set","belong":"biz"}`)
	seed(instanceKind("m_module"), "module", `{"id":"module","appid":"app","inst_id":"module","belong":"set"}`)
	group := rows(req("GET", "/businessmanager", ""))
	if len(group) != 1 || len(group[0].(map[string]any)["child"].([]any)) != 1 {
		t.Fatalf("business tree %v", group)
	}

	seed(topology, "root-topo", `{"id":"root-topo","appId":"cmdb_system","objId":"m_biz","objName":"Business","nextObjId":"m_set"}`)
	seed(topology, "set-topo", `{"id":"set-topo","appId":"cmdb_system","objId":"m_set","objName":"Set","preObjId":"m_biz"}`)
	seed(models, "root-model", `{"id":"root-model","appid":"cmdb_system","uniqueId":"m_biz","modelName":"Business","modelGroup":"biz","type":0}`)
	seed(models, "set-model", `{"id":"set-model","appid":"cmdb_system","uniqueId":"m_set","modelName":"Set","modelGroup":"biz","type":0}`)
	if len(rows(req("GET", "/businessmodel", ""))) != 2 {
		t.Fatal("system template missing")
	}
	node := object(req("POST", "/businessmodel/add", `{"objId":"m_segment","objName":"Segment","preObjId":"m_biz","nextObjId":"m_set"}`))
	if node["objId"] != "m_segment" || len(rows(req("GET", "/businessmodel", ""))) != 3 {
		t.Fatalf("business model insertion: %v", node)
	}
	request("PUT", "/modeltopology", `{"id":"root-model","objId":"m_biz","positionX":"20","positionY":"10"}`, "app", "operator", 403)
	req("PUT", "/modeltopology", `{"id":"root-model","objId":"m_biz","positionX":"20","positionY":"10"}`)
	view := rows(req("GET", "/modeltopology", ""))
	if len(view) != 3 || view[0].(map[string]any)["positionX"] != "20" {
		t.Fatalf("topology view: %v", view)
	}
	other := rows(request("GET", "/modeltopology", "", "other", "viewer", 200))
	if len(other) != 2 || other[0].(map[string]any)["positionX"] == "20" {
		t.Fatalf("shared layout leak: %v", other)
	}
	req("POST", "/modeltableshow/apply", `{"modelId":"m_set","type":"detail","orders":[{"propertyId":"name"}]}`)
	if len(rows(req("GET", "/modeltableshow?modelId=m_set&type=detail", ""))) != 1 {
		t.Fatal("display layout missing")
	}

	groupItem := object(req("POST", "/bizgroup", `{"instName":"Custom","objId":"custom","objName":"Custom Group","groupType":0,"child":[{"instName":"a"}]}`))
	gid := groupItem["id"].(string)
	req("PUT", "/bizgroup", `{"id":"`+gid+`","instName":"custom-v2"}`)
	if len(rows(req("GET", "/bizgroup/list?groupType=0&instName=custom-v2", ""))) != 1 {
		t.Fatal("business group not saved")
	}
	request("DELETE", "/bizgroup?id="+gid, "", "other", "admin", -1)
	// The old entry point shares storage with the V1 tree. A parent with
	// embedded children must not be deletable through either route.
	request("DELETE", "/bizgroup?id="+gid, "", "app", "admin", -1)
	var nested int
	if err := db.QueryRow("SELECT jsonb_array_length(payload->'child') FROM cmdb_topology_nodes WHERE id=$1", gid).Scan(&nested); err != nil || nested != 1 {
		t.Fatalf("legacy child changed: %d (%v)", nested, err)
	}

	seedMeta := func(id, payload string) {
		t.Helper()
		if _, err := db.Exec(`INSERT INTO config_master_data(id,payload) VALUES($1,$2::jsonb)`, id, payload); err != nil {
			t.Fatal(err)
		}
	}
	seedMeta("tenant", `{"sourceId":"tenant","appId":"app","sourceName":"tenant","sourceType":"enterprise","sourceParentId":"default","sourceObj":{"data":"tenant"}}`)
	seedMeta("region", `{"sourceId":"region","appId":"app","sourceName":"region","sourceType":"region","sourceParentId":"tenant","sourceObj":{"data":"region"}}`)
	seedMeta("area", `{"sourceId":"area","appId":"app","sourceName":"area","sourceType":"security_domain","sourceParentId":"region","sourceGrandId":"tenant","sourceObj":{"data":"area"}}`)
	seed(hostKind, "grouped-host", `{"id":"grouped-host","appid":"app","host_name":"visible","group_id":"area"}`)
	seed(hostKind, "foreign-host", `{"id":"foreign-host","appid":"other","host_name":"invisible","group_id":"area"}`)
	groupRules := object(req("POST", "/dynamicgroup", `{"groupType":"0","businessId":"tenant","modelId":"m_host","groupName":"prod","columns":"host_name","type":0,"conditions":[{"column":"host_name","operation":"is","value":"visible"}]}`))
	ruleID := groupRules["id"].(string)
	req("PUT", "/dynamicgroup", `{"id":"`+ruleID+`","groupName":"production"}`)
	if len(rows(req("GET", "/dynamicgroup/list?groupName=duct", ""))) != 1 {
		t.Fatal("group filtering")
	}
	preview := rows(req("POST", "/dynamicgroup/preview", `{"groupType":"0","businessId":"tenant","conditions":[{"column":"host_name","operation":"is","value":"visible"}]}`))
	if len(preview) != 1 || preview[0].(map[string]any)["id"] != "grouped-host" {
		t.Fatalf("preview: %v", preview)
	}
	req("DELETE", "/dynamicgroup?id="+ruleID, "")
	viewTree := rows(req("GET", "/sourcemanager/machineView?appid=other", ""))
	areaItem := viewTree[0].(map[string]any)["child"].([]any)[0].(map[string]any)["child"].([]any)[0].(map[string]any)
	fieldHosts := areaItem["hosts"].([]any)
	if len(fieldHosts) != 1 || fieldHosts[0].(map[string]any)["id"] != "grouped-host" {
		t.Fatalf("machineView: %v", viewTree)
	}

	host := object(req("POST", "/host", `{"host_name":"alpha","host_innerip":"192.0.2.25"}`))
	hid := host["id"].(string)
	request("POST", "/host", `{"host_name":"beta","host_innerip":"192.0.2.25"}`, "app", "operator", -1)
	request("PUT", "/host", `{"id":"`+hid+`","description":"foreign"}`, "other", "operator", -1)
	req("PUT", "/host", `{"id":"`+hid+`","description":"one"}`)
	request("POST", "/host/batchUpdate", `[{"id":"`+hid+`","description":"rolled-back"},{"id":"absent"}]`, "app", "operator", -1)
	var description string
	if err := db.QueryRow("SELECT payload->>'description' FROM cmdb_instances WHERE kind=$1 AND id=$2", hostKind, hid).Scan(&description); err != nil || description != "one" {
		t.Fatalf("batch rollback: %q %v", description, err)
	}
	req("POST", "/host/batchUpdate", `[{"id":"`+hid+`","description":"two"}]`)
	req("POST", "/host/serviceBind", `[{"id":"`+hid+`","service_group":[{"appid":"app","group_id":"module"}]}]`)
	var groupID string
	if err := db.QueryRow("SELECT payload->'service_group'->0->>'group_id' FROM cmdb_instances WHERE kind=$1 AND id=$2", hostKind, hid).Scan(&groupID); err != nil || groupID != "module" {
		t.Fatalf("binding: %q %v", groupID, err)
	}
	// 旧接口的三种删法都只打删除标记（决策 D59）：主机行留在库里，类型改成 cmdb_host_deleted。
	deletedAs := func(id string) {
		t.Helper()
		var kind, by, at string
		if err := db.QueryRow(`SELECT kind, coalesce(payload->>'deleted_by',''), coalesce(payload->>'deleted_at','') FROM cmdb_instances WHERE id=$1`, id).Scan(&kind, &by, &at); err != nil {
			t.Fatalf("host %s row gone: %v", id, err)
		}
		if kind != catalog.DeletedHostKind || by != "tester" || at == "" {
			t.Fatalf("host %s kind=%q deleted_by=%q deleted_at=%q", id, kind, by, at)
		}
	}
	if _, err := db.Exec(`INSERT INTO node_agents(id,project_id,name,address) VALUES('node-alpha','fixture-environment','alpha','192.0.2.25')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO approval_resource_requests(project_id,asset_id,state) VALUES('fixture-environment',$1,'assigned')`, hid); err != nil {
		t.Fatal(err)
	}
	busy := request("POST", "/host/deleteByIpAndHostname", `{"host_name":"alpha","host_innerip":"192.0.2.25"}`, "app", "operator", -1)
	if msg, _ := busy["message"].(string); !strings.Contains(msg, "无法删除") || !strings.Contains(msg, "这一批都没有删除") {
		t.Fatalf("busy legacy delete message: %v", busy)
	}
	var liveKind string
	if err := db.QueryRow(`SELECT kind FROM cmdb_instances WHERE id=$1`, hid).Scan(&liveKind); err != nil || liveKind != hostKind {
		t.Fatalf("busy host changed: %q %v", liveKind, err)
	}
	if _, err := db.Exec(`DELETE FROM approval_resource_requests`); err != nil {
		t.Fatal(err)
	}
	req("POST", "/host/deleteByIpAndHostname", `{"host_name":"alpha","host_innerip":"192.0.2.25"}`)
	deletedAs(hid)
	var nodeRetired bool
	if err := db.QueryRow(`SELECT retired_at IS NOT NULL FROM node_agents WHERE id='node-alpha'`).Scan(&nodeRetired); err != nil || !nodeRetired {
		t.Fatalf("linked node not retired: %v %v", nodeRetired, err)
	}
	var deleteAudits int
	if err := db.QueryRow(`SELECT count(*) FROM audit_env_events WHERE action='cmdb.host.delete' AND resource_id='alpha'`).Scan(&deleteAudits); err != nil || deleteAudits != 1 {
		t.Fatalf("delete audit: %d %v", deleteAudits, err)
	}
	// 删除后同名同地址可以再登记，得到新的主机
	again := object(req("POST", "/host", `{"host_name":"alpha","host_innerip":"192.0.2.25"}`))["id"].(string)
	if again == hid {
		t.Fatalf("re-registered host reused deleted id %s", hid)
	}
	second := object(req("POST", "/host", `{"host_name":"gamma","host_innerip":"192.0.2.26"}`))["id"].(string)
	req("POST", "/host/batchDelete", `["`+second+`","`+again+`"]`)
	deletedAs(second)
	deletedAs(again)
	third := object(req("POST", "/host", `{"host_name":"delta","host_innerip":"192.0.2.27"}`))["id"].(string)
	req("DELETE", "/host?id="+third, "")
	deletedAs(third)
	request("DELETE", "/host?id="+third, "", "app", "operator", -1)
	seed(models, "local-menu", `{"id":"local-menu","appid":"app","uniqueId":"m_custom","modelGroup":"biz","modelName":"Menu","type":0}`)
	seed(instanceKind("m_custom"), "asset-separate", `{"id":"asset-separate","appid":"app","model_id":"m_custom","account_id":"alias","obj_name":"other store"}`)
	req("POST", "/dynamicmenu/save/m_custom", `{"obj_name":"instance","account_id":"alias","association_type":"main"}`)
	instances := rows(req("GET", "/dynamicmenu/list/m_custom?keyword=alias", ""))
	if len(instances) != 1 {
		t.Fatalf("dynamic menu read: %v", instances)
	}
	menuID := instances[0].(map[string]any)["id"].(string)
	req("PUT", "/dynamicmenu/put/m_custom", `{"id":"`+menuID+`","appid":"app","obj_name":"changed"}`)
	request("PUT", "/dynamicmenu/put/m_custom", `{"id":"`+menuID+`","appid":"other"}`, "other", "admin", -1)
	if len(rows(req("GET", "/dynamicmenu/list/m_custom?obj_name=changed", ""))) != 1 {
		t.Fatal("dynamic menu patch")
	}
	req("DELETE", "/dynamicmenu/del/m_custom?id="+menuID, "")
	if len(rows(req("GET", "/dynamicmenu/list/m_custom", ""))) != 0 {
		t.Fatal("dynamic menu delete")
	}
	seed(hostKind, "stat-host", `{"id":"stat-host","appid":"app","host_name":"inside","created_date":"2026-11-26 08:00:00","enterprise_id":"enterprise","region_name":"region","group_name":"zone"}`)
	seed(hostKind, "other-stat-host", `{"id":"other-stat-host","appid":"other","host_name":"outside","created_date":"2026-11-26 08:00:00","enterprise_id":"other-enterprise","region_name":"other-region","group_name":"zone"}`)
	menu := object(req("GET", "/business/statistics/dropMenu", ""))
	if javaValue(menu["tenants"]) != "[enterprise]" || javaValue(menu["appInstances"]) != "[app]" || javaValue(menu["regions"]) != "[region]" {
		t.Fatalf("business stats menu: %v", menu)
	}
	chart := object(req("POST", "/business/statistics/chartdata", `{"startTime":"2026-11-26 00:00:00","endTime":"2026-11-26 23:59:59"}`))
	if len(chart["nodes"].([]any)) != 4 || len(chart["edges"].([]any)) != 3 || chart["compData"].(map[string]any)["hostsCount"] != float64(1) {
		t.Fatalf("business stats chart: %v", chart)
	}
	initialHeaders := req("POST", "/host/fine-header-rows", "")
	if initialHeaders["data"] != defaultHostHeaders {
		t.Fatalf("initial headers: %v", initialHeaders)
	}
	request("POST", "/host/save-header-rows", `{"headerRows":["host_name","host_innerip"]}`, "app", "operator", 403)
	req("POST", "/host/save-header-rows", `{"headerRows":["host_name","host_innerip"]}`)
	if headers := rows(req("POST", "/host/fine-template-headers", "{}")); len(headers) != 1 {
		t.Fatalf("saved headers: %v", headers)
	}
	bookRequest := func(method, endpoint, payload string) []byte {
		t.Helper()
		req := httptest.NewRequest(method, Prefix+endpoint, strings.NewReader(payload))
		req.Header.Set("ops-appid", "app")
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		if res.Code != 200 || res.Header().Get("Content-Type") != "application/octet-stream" ||
			!bytes.HasPrefix(res.Body.Bytes(), compoundMagic[:]) || !strings.Contains(res.Header().Get("Content-Disposition"), ".xls") {
			t.Fatalf("workbook %s returned %d with %s", endpoint, res.Code, res.Header().Get("Content-Type"))
		}
		return res.Body.Bytes()
	}
	template, err := xlsgo.Read(bytes.NewReader(bookRequest("GET", "/host/downloadModel", "")))
	if err != nil {
		t.Fatal(err)
	}
	if header, _ := template.Sheet(0).Get(0, 0); header != "host_name" {
		t.Fatalf("workbook template header: %v", header)
	}
	workbook := bytes.NewBuffer(nil)
	source := xlsgo.NewWorkbook()
	for _, row := range [][]any{
		{"host_name", "host_innerip", "description"},
		{"from-workbook", "192.0.2.55", "北京服务"},
		{"from-workbook", "192.0.2.55", "北京服务"},
	} {
		if err := source.Sheet(0).AppendRow(row...); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := source.WriteTo(workbook); err != nil {
		t.Fatal(err)
	}
	var formBody bytes.Buffer
	form := multipart.NewWriter(&formBody)
	part, err := form.CreateFormFile("file", "import.xls")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(workbook.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	importReq := httptest.NewRequest("POST", Prefix+"/host/upload", &formBody)
	importReq.Header.Set("ops-appid", "app")
	importReq.Header.Set("userid", "tester")
	importReq.Header.Set("Content-Type", form.FormDataContentType())
	importRes := httptest.NewRecorder()
	mux.ServeHTTP(importRes, importReq)
	if !strings.Contains(importRes.Body.String(), "主机已存在") || !strings.Contains(importRes.Body.String(), "from-workbook") {
		t.Fatalf("import workbook: %s", importRes.Body.String())
	}
	var imports int
	if err := db.QueryRow("SELECT count(*) FROM cmdb_instances WHERE kind=$1 AND payload->>'host_name'='from-workbook'", hostKind).Scan(&imports); err != nil || imports != 1 {
		t.Fatalf("import count %d: %v", imports, err)
	}
	var importedDescription string
	if err := db.QueryRow("SELECT payload->>'description' FROM cmdb_instances WHERE kind=$1 AND payload->>'host_name'='from-workbook'", hostKind).Scan(&importedDescription); err != nil || importedDescription != "北京服务" {
		t.Fatalf("imported text %q: %v", importedDescription, err)
	}
	_ = bookRequest("GET", "/host/download?appid=app&columnNames=host_name-host_innerip-description", "")
	bookRequest("POST", "/host/downloadDetail", `{"detail":[{"host_name":"from-workbook","host_innerip":"192.0.2.55"}]}`)
	emptyRequest := httptest.NewRequest("GET", Prefix+"/host/download?appid=empty&columnNames=host_name-host_innerip", nil)
	emptyRequest.Header.Set("ops-appid", "empty")
	emptyResult := httptest.NewRecorder()
	mux.ServeHTTP(emptyResult, emptyRequest)
	if emptyResult.Code != 200 || emptyResult.Header().Get("Content-Type") != "application/octet-stream" ||
		!strings.Contains(emptyResult.Header().Get("Content-Disposition"), ".xls") ||
		!bytes.HasPrefix(emptyResult.Body.Bytes(), []byte("PK")) {
		t.Fatalf("empty workbook fallback: status=%d contentType=%s", emptyResult.Code, emptyResult.Header().Get("Content-Type"))
	}

	reported := rows(req("POST", "/host/report", `[{"host_name":"reported","host_innerip":"192.0.2.60","appid":"other"},{"host_name":"reported","host_innerip":"192.0.2.60"}]`))
	if len(reported) != 2 || reported[0].(map[string]any)["appid"] != "app" {
		t.Fatalf("reported hosts: %v", reported)
	}
	request("POST", "/host/report", `[{"host_name":"rollback-report","host_innerip":"192.0.2.61"},{"host_name":"invalid"}]`, "app", "operator", -1)
	if err := db.QueryRow("SELECT count(*) FROM cmdb_instances WHERE kind=$1 AND payload->>'host_name'='rollback-report'", hostKind).Scan(&imports); err != nil || imports != 0 {
		t.Fatalf("report rollback count %d: %v", imports, err)
	}
	migrationBody := `[
		{"type":"host","value":"reported/192.0.2.60","properties":{"description":"已同步","host_name":"ignore","appid":"other"}},
		{"type":"security_area","value":"tenant/region/area","properties":{"description":"区域属性"}},
		{"type":"host","value":"missing-host/192.0.2.99","properties":{"description":"outside"}}
	]`
	request("POST", "/migrationhost/receive", migrationBody, "app", "operator", 403)
	migrationResponse := rows(req("POST", "/migrationhost/receive", migrationBody))
	if len(migrationResponse) != 1 {
		t.Fatalf("migration response %v", migrationResponse)
	}
	var synced string
	if err := db.QueryRow("SELECT payload->>'description' FROM cmdb_instances WHERE kind=$1 AND payload->>'host_name'='reported' AND payload->>'appid'='app'", hostKind).Scan(&synced); err != nil || synced != "已同步" {
		t.Fatalf("migrated host description %q, %v", synced, err)
	}
	if err := db.QueryRow("SELECT payload->'sourceObj'->>'description' FROM config_master_data WHERE id='area'").Scan(&synced); err != nil || synced != "区域属性" {
		t.Fatalf("migrated zone description %q, %v", synced, err)
	}
	seed(assetMigrationFlag, "legacy-init-flag", `{"id":"legacy-init-flag","sync_status":1}`)
	seed(assetMigrationFlag, "app-init-flag", `{"id":"app-init-flag","appid":"app","syncStatus":1}`)
	seed(assetMigrationFlag, "foreign-init-flag", `{"id":"foreign-init-flag","appid":"other","sync_status":1}`)
	request("GET", "/init/resetsyncstatus", "", "app", "operator", 403)
	var flags int
	if err := db.QueryRow("SELECT count(*) FROM cmdb_instances WHERE kind=$1", assetMigrationFlag).Scan(&flags); err != nil || flags != 3 {
		t.Fatalf("unauthorized reset initialization flags: %d (%v)", flags, err)
	}
	req("GET", "/init/resetsyncstatus", "")
	req("GET", "/init/resetsyncstatus", "")
	for id, expected := range map[string]string{"legacy-init-flag": "0", "app-init-flag": "0", "foreign-init-flag": "1"} {
		var actual string
		err := db.QueryRow("SELECT payload->>'sync_status' FROM cmdb_instances WHERE kind=$1 AND id=$2", assetMigrationFlag, id).Scan(&actual)
		if err != nil || actual != expected {
			t.Fatalf("reset initialization flag %s: %q (%v), expected %s", id, actual, err, expected)
		}
	}

	var compat, updated string
	if err := db.QueryRow("SELECT payload->>'syncStatus',payload->>'last_updated_date' FROM cmdb_instances WHERE kind=$1 AND id='app-init-flag'", assetMigrationFlag).Scan(&compat, &updated); err != nil || compat != "0" || updated == "" {
		t.Fatalf("reset prior Go flag %q, changed at %q (%v)", compat, updated, err)
	}
	if err := db.QueryRow("SELECT count(*) FROM cmdb_instances WHERE kind=$1", hostKind).Scan(&flags); err != nil || flags < 1 {
		t.Fatalf("reset removed unrelated host state: %d (%v)", flags, err)
	}
	request("GET", "/init", "", "", "admin", -1)
	if _, err := db.Exec(`CREATE TABLE ops_system_user_t (
 ops_system_user_oid text,name text,disabled boolean,delay_execute boolean,account_type text,"group" text,
 home_dir text,uid integer,gid integer,app_id text,description text,created_date timestamp,created_by text,
 last_updated_date timestamp,last_updated_by text);
 CREATE TABLE ops_sys_user_host_t (
 id text,ops_system_user_oid text,app_id text,host_name text,home_dir text,group_name text,uid integer,gid integer,
 created_by text,created_date timestamp,last_updated_by text,last_updated_date timestamp);
 INSERT INTO ops_system_user_t(ops_system_user_oid,name,app_id) VALUES
 ('sql-user-oid','sql-imported-user','app'),('other-user-oid','sql-foreign-user','other');
 INSERT INTO ops_sys_user_host_t(id,ops_system_user_oid,app_id,host_name) VALUES
 ('sql-host-link','sql-user-oid','app','reported'),('other-host-link','other-user-oid','other','foreign-host');`); err != nil {
		t.Fatal(err)
	}
	seed(systemUser, "legacy-init-user", `{"id":"legacy-init-user","appid":"app","name":"legacy-user"}`)
	seed(systemUser, "foreign-init-user", `{"id":"foreign-init-user","appid":"other","name":"foreign-user"}`)
	request("GET", "/init", "", "app", "operator", 403)
	req("GET", "/init", "")
	for _, reference := range []struct {
		kind    string
		minimum int
	}{
		{models, 8}, {groups, 6}, {columns, 81}, {types, 6}, {associations, 5}, {topology, 4}, {headerCatalog, 1}, {assetScanJobCatalog, 8},
	} {
		size, err := countCMDBKind(db, reference.kind)
		if err != nil || size < reference.minimum {
			t.Fatalf("verified initial models kind=%s size=%d: %v", reference.kind, size, err)
		}
	}
	var idle, username string
	if err := db.QueryRow("SELECT payload->>'sourceId' FROM config_master_data WHERE payload->'sourceObj'->>'data'='free_group'").Scan(&idle); err != nil || idle == "" {
		t.Fatalf("initial idle group: %q (%v)", idle, err)
	}
	if err := db.QueryRow("SELECT coalesce(payload->>'system_user_oid','') FROM cmdb_accounts WHERE id='legacy-init-user'").Scan(&username); err != nil || username == "" {
		t.Fatalf("prior account ID migration: %q (%v)", username, err)
	}
	var restoredOID string
	if err := db.QueryRow("SELECT payload->>'system_user_oid' FROM cmdb_accounts WHERE payload->>'name'='sql-imported-user'").Scan(&restoredOID); err != nil || restoredOID != "sql-user-oid" {
		t.Fatalf("restored original SQL account: %q (%v)", restoredOID, err)
	}
	if err := db.QueryRow("SELECT payload->>'system_user_oid' FROM cmdb_account_hosts WHERE id='sql-host-link'").Scan(&restoredOID); err != nil || restoredOID != "sql-user-oid" {
		t.Fatalf("restored original SQL account link: %q (%v)", restoredOID, err)
	}
	var foreignRestores int
	if err := db.QueryRow("SELECT (SELECT count(*) FROM cmdb_accounts WHERE payload->>'system_user_oid'='other-user-oid') + (SELECT count(*) FROM cmdb_account_hosts WHERE id='other-host-link' OR payload->>'system_user_oid'='other-user-oid')").Scan(&foreignRestores); err != nil || foreignRestores != 0 {
		t.Fatalf("foreign SQL account records imported: %d (%v)", foreignRestores, err)
	}
	beforeRows, err := countAllCMDBRows(db)
	if err != nil {
		t.Fatal(err)
	}
	req("GET", "/init", "")
	req("GET", "/init/resetsyncstatus", "")
	req("GET", "/init", "")
	afterRows, err := countAllCMDBRows(db)
	if err != nil || afterRows != beforeRows {
		t.Fatalf("reinitialization changed document count: %d -> %d (%v)", beforeRows, afterRows, err)
	}
	pushBody := `{"data":[
		{"host_name":"reported","host_innerip":"192.0.2.60","enterprise":"tenant","region_code":"region","security_area":"area","description":"属性更新"},
		{"host_name":"migration-new","host_innerip":"192.0.2.71","enterprise":"tenant","region_code":"region","security_area":"area","description":"新增"},
		{"host_name":"migration-foreign","host_innerip":"192.0.2.72","appid":"other"},
		{"host_name":"invalid-area","host_innerip":"192.0.2.73","enterprise":"tenant","region_code":"missing","security_area":"area"}
	]}`
	request("POST", "/migrationhost/push", pushBody, "app", "operator", 403)
	req("POST", "/migrationhost/push", `{}`)
	request("POST", "/migrationhost/push", `{"data":{"host_name":"not-an-array"}}`, "app", "admin", -1)
	req("POST", "/migrationhost/push", pushBody)
	req("POST", "/migrationhost/push", pushBody)
	for host, description := range map[string]string{"reported": "属性更新", "migration-new": "新增"} {
		var actual, parent string
		if err := db.QueryRow("SELECT payload->>'description',payload->>'group_id' FROM cmdb_instances WHERE kind=$1 AND payload->>'host_name'=$2 AND payload->>'appid'='app'", hostKind, host).Scan(&actual, &parent); err != nil || actual != description || parent != "area" {
			t.Fatalf("pushed host %s description %q group %q (%v)", host, actual, parent, err)
		}
	}
	var filteredCount int
	if err := db.QueryRow("SELECT count(*) FROM cmdb_instances WHERE kind=$1 AND payload->>'host_name' IN ('migration-new','migration-foreign','invalid-area')", hostKind).Scan(&filteredCount); err != nil || filteredCount != 1 {
		t.Fatalf("push isolation and repetition %d (%v)", filteredCount, err)
	}
	transferBody := `{"appids":["destination"],"hosts":[{"hostName":"reported","hostInnerip":"192.0.2.60"}]}`
	request("POST", "/transferhost", transferBody, "app", "operator", 403)
	request("POST", "/transferhost", strings.Replace(transferBody, "destination", "other", 1), "app", "admin", -1)
	request("POST", "/transferhost", transferBody, "other", "admin", -1)
	req("POST", "/transferhost", transferBody)
	request("POST", "/transferhost", transferBody, "app", "admin", -1)
	var copies int
	if err := db.QueryRow("SELECT count(*) FROM cmdb_instances WHERE kind=$1 AND payload->>'host_name'='reported' AND payload->>'appid' IN ('app','destination')", hostKind).Scan(&copies); err != nil || copies != 2 {
		t.Fatalf("authorized transfer should retain source and add one destination record: %d (%v)", copies, err)
	}
	// asset inventory fixture PostgreSQL
	if _, err := db.Exec(` INSERT INTO node_agents(id,project_id,name,address,disabled_at) VALUES
 ('registered-node','fixture-environment','reported','192.0.2.60',NULL),
 ('disabled-node','fixture-environment','migration-new','192.0.2.71',now()),
 ('foreign-node','foreign-environment','migration-new','192.0.2.71',NULL);`); err != nil {
		t.Fatal(err)
	}
	record := func(app, node, name, address string, found bool) {
		t.Helper()
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		snapshot := agentproto.InventorySnapshot{Hostname: name, OS: "linux", Arch: "amd64", CPUCount: 4, MemoryBytes: 1073741824,
			Accounts: []agentproto.HostAccount{{Name: "opsuser", UID: 1011, GID: 1012, Home: "/home/opsuser"}}, Processes: []string{"no-match"}}
		if found {
			snapshot.Processes = []string{"collect-worker"}
		}
		if err := RecordNodeInventory(t.Context(), tx, app, node, name, address, snapshot); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	record("app", "registered-node", "reported", "192.0.2.60", true)
	record("app", "disabled-node", "migration-new", "192.0.2.71", true)
	record("app", "foreign-node", "migration-new", "192.0.2.71", true)
	installation := `{"hostName":"reported","hostIp":"192.0.2.60","user":"fixture","pwd":"unused-fixture-value"}`
	request("POST", "/host/installAgent", installation, "app", "operator", 403)
	out := request("POST", "/host/installAgent", installation, "app", "admin", -1)
	if strings.Contains(javaValue(out), "unused-fixture-value") {
		t.Fatal("installation status exposed a legacy request credential")
	}
	if _, err := db.Exec("UPDATE node_agents SET last_seen=now() WHERE id='registered-node'"); err != nil {
		t.Fatal(err)
	}
	status := object(req("POST", "/host/installAgent", installation))
	if status["nodeId"] != "registered-node" || status["status"] != "online" {
		t.Fatalf("bound agent readiness: %v", status)
	}
	request("POST", "/host/installAgent", installation, "foreign", "admin", -1)

	req("POST", "/migrationhost/push", pushBody)
	var fromMigration string
	if err := db.QueryRow("SELECT payload->>'uname' FROM cmdb_instances WHERE kind=$1 AND payload->>'appid'='app' AND payload->>'host_name'='reported'", hostKind).Scan(&fromMigration); err != nil || fromMigration != "amd64" {
		t.Fatalf("migration push did not refresh current node snapshot: %q (%v)", fromMigration, err)
	}

	req("POST", "/host/report", `[{"host_name":"reported","host_innerip":"192.0.2.60"}]`)
	var fromReport string
	if err := db.QueryRow("SELECT payload->>'uname' FROM cmdb_instances WHERE kind=$1 AND payload->>'appid'='app' AND payload->>'host_name'='reported'", hostKind).Scan(&fromReport); err != nil || fromReport != "amd64" {
		t.Fatalf("host report did not refresh current node snapshot: %q (%v)", fromReport, err)
	}

	req("POST", "/host/rescan", `["reported","migration-new"]`)
	var cpu, arch string
	if err := db.QueryRow("SELECT payload->>'cpu',payload->>'uname' FROM cmdb_instances WHERE kind=$1 AND payload->>'host_name'='reported' AND payload->>'appid'='app'", hostKind).Scan(&cpu, &arch); err != nil || cpu != "4" || arch != "amd64" {
		t.Fatalf("host inventory update: %q %q (%v)", cpu, arch, err)
	}
	var untouched int
	if err := db.QueryRow("SELECT count(*) FROM cmdb_instances WHERE kind=$1 AND payload->>'host_name'='migration-new' AND payload ? 'cpu'", hostKind).Scan(&untouched); err != nil || untouched != 0 {
		t.Fatalf("disabled or foreign node inventory applied: %d (%v)", untouched, err)
	}
	proc := object(req("POST", "/process", `{"name":"fixture","processRule":"collect-worker"}`))
	processID := proc["processId"].(string)
	request("GET", "/process/scan?ids="+processID+"&host_names=reported", "", "app", "viewer", 403)
	req("GET", "/process/scan?ids="+processID+"&host_names=reported", "")
	assertProcessCount := func(want int) {
		t.Helper()
		var count int
		err := db.QueryRow("SELECT count(*) FROM cmdb_processes WHERE kind=$1 AND payload->>'process_id'=$2 AND payload->>'host_name'='reported'", hostProcessCatalog, processID).Scan(&count)
		if err != nil || count != want {
			t.Fatalf("process observation count %d, expected %d (%v)", count, want, err)
		}
	}
	assertProcessCount(1)
	assetScanBody := `[{"id":"` + processID + `","hostNames":"reported"}]`
	req("POST", "/process/businessScan", assetScanBody)
	assertProcessCount(1)
	record("app", "registered-node", "reported", "192.0.2.60", false)
	req("POST", "/process/businessScan", assetScanBody)
	assertProcessCount(0)
	seed(hostProcessCatalog, "manual-process", `{"id":"manual-process","appid":"app","host_name":"reported","process_id":"`+processID+`"}`)
	req("POST", "/process/businessScan", assetScanBody)
	assertProcessCount(1)

	seed(systemUser, "collected-account", `{"id":"collected-account","system_user_oid":"collected-oid","appid":"app","name":"opsuser"}`)
	request("GET", "/systemuserhost/scan?appid=other&ids=collected-oid", "", "app", "admin", -1)
	req("GET", "/systemuserhost/scan?appid=app&ids=collected-oid", "")
	req("GET", "/systemuserhost/scan?appid=app&ids=collected-oid", "")
	var observedUID, observedGID int
	var home string
	if err := db.QueryRow("SELECT (payload->>'uid')::integer,(payload->>'gid')::integer,payload->>'home_dir' FROM cmdb_account_hosts WHERE payload->>'system_user_oid'='collected-oid' AND payload->>'host_name'='reported'").Scan(&observedUID, &observedGID, &home); err != nil || observedUID != 1011 || observedGID != 1012 || home != "/home/opsuser" {
		t.Fatalf("observed account relation: %d %d %q (%v)", observedUID, observedGID, home, err)
	}
	seed(hostKind, "fixture-region-sync", `{"id":"fixture-region-sync","appid":"app","host_name":"region-sync","host_innerip":"192.0.2.85","enterprise_id":"tenant","region_code":"region","security_area":"area"}`)
	seed(hostKind, "fixture-foreign-region-sync", `{"id":"fixture-foreign-region-sync","appid":"other","host_name":"region-sync","enterprise_id":"tenant","region_code":"region","security_area":"area"}`)
	request("POST", "/migrationhost/regionSync", `["region-sync"]`, "app", "operator", 403)
	request("POST", "/migrationhost/regionSync", `["region-sync"]`, "other", "admin", -1)
	req("POST", "/migrationhost/regionSync", `["region-sync","region-sync"]`)
	var assigned string
	if err := db.QueryRow("SELECT payload->>'group_id' FROM cmdb_instances WHERE kind=$1 AND id='fixture-region-sync'", hostKind).Scan(&assigned); err != nil || assigned != "area" {
		t.Fatalf("region assignment %q (%v)", assigned, err)
	}
	var crossScope int
	if err := db.QueryRow("SELECT count(*) FROM cmdb_instances WHERE kind=$1 AND id='fixture-foreign-region-sync' AND payload ? 'group_id'", hostKind).Scan(&crossScope); err != nil || crossScope != 0 {
		t.Fatalf("region sync changed another application's asset: %d (%v)", crossScope, err)
	}
	seed(cmdbAuditCatalog, "audit", `{"id":"audit","opsAppid":"app","message":"record"}`)
	if len(rows(req("GET", "/log", ""))) != 1 {
		t.Fatal("log record missing")
	}
	request("DELETE", "/log?id=audit", "", "app", "operator", 403)
	request("DELETE", "/log?id=audit", "", "app", "admin", -1)
	if len(rows(req("GET", "/log", ""))) != 1 {
		t.Fatal("immutable audit log record must not be deleted")
	}

	// The real registration emits a scoped CMDB log entry for mutations.
	// This legacy test loads only split CMDB tables. Include the independent
	// inventory and rule columns consulted by the shared topology guard
	// (cmdb_inventory_assets is created above with the host delete fixture).
	if _, err := db.Exec(`
CREATE TABLE cmdb_inventory_groups(project_id text,tree text,id text,parent_id text);
CREATE TABLE cmdb_region_rules(project_id text,target_topology_node text);`); err != nil {
		t.Fatal(err)
	}
	leaf := object(req("POST", "/bizgroup", `{"instName":"Single","objId":"single","objName":"Leaf Group","groupType":0}`))
	leafID := leaf["id"].(string)
	if _, err := db.Exec("INSERT INTO cmdb_inventory_assets(project_id,business_group) VALUES('fixture-environment',$1)", leafID); err != nil {
		t.Fatal(err)
	}
	request("DELETE", "/bizgroup?id="+leafID, "", "app", "admin", -1)
	if _, err := db.Exec("DELETE FROM cmdb_inventory_assets WHERE project_id='fixture-environment' AND business_group=$1", leafID); err != nil {
		t.Fatal(err)
	}
	req("DELETE", "/bizgroup?id="+leafID, "")
	if len(rows(req("GET", "/bizgroup/list?groupType=0&instName=Single", ""))) != 0 {
		t.Fatal("independent group was not deleted")
	}

	// Request bodies can contain confidential fields and are excluded.
	mux = http.NewServeMux()
	var platformAuditCount int
	Register(mux, db, nil, Options{Audit: func(*http.Request, int, string) { platformAuditCount++ }})
	req("POST", "/process", `{"name":"tracked","processRule":"private-fixture"}`)
	req("POST", "/process/find", `{"process_id":"lookup"}`)
	logs := rows(req("GET", "/log?operation="+Prefix+"/process", ""))
	if platformAuditCount != 1 || len(logs) != 1 || logs[0].(map[string]any)["w3Account"] != "tester" ||
		strings.Contains(javaValue(logs), "private-fixture") {
		t.Fatalf("operation audit: %d %v", platformAuditCount, logs)
	}
	if logs := rows(req("GET", "/log?operation="+Prefix+"/process/find", "")); len(logs) != 1 ||
		logs[0].(map[string]any)["operation"] != "创建" {
		t.Fatalf("original POST query audit: %v", logs)
	}
	if len(rows(request("GET", "/log", "", "other", "viewer", 200))) != 0 {
		t.Fatal("operation audit is visible in another application")
	}
}
