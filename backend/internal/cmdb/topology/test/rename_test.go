package topology_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"hiops/internal/testkit/assettest"

	"hiops/internal/app"
	"hiops/internal/cmdb/catalog"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/testkit/sampleproduct"
)

func renameURL(h *sampleproduct.ClusterHarness, id string) string {
	return topoURL(h) + "/" + url.PathEscape(id)
}

func renameState(t *testing.T, h *sampleproduct.ClusterHarness) string {
	t.Helper()
	var state string
	err := h.EnvDB().QueryRowContext(t.Context(), `SELECT jsonb_build_array(
 (SELECT jsonb_agg(to_jsonb(n) ORDER BY id) FROM cmdb_topology_nodes n),
 (SELECT jsonb_agg(to_jsonb(a) ORDER BY id) FROM audit_env_events a
 WHERE environment_id=$1 AND action='cmdb.topology.update'))::text`, h.EnvID).Scan(&state)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func renameReject(t *testing.T, h *sampleproduct.ClusterHarness, id string, body any, status int, reason string) []byte {
	t.Helper()
	before := renameState(t, h)
	raw := topoCall(t, h, "PUT", renameURL(h, id), body, status)
	var env struct {
		Error struct {
			Code    string
			Details struct{ Violations []httpx.GateViolation }
		}
	}
	if renameState(t, h) != before || json.Unmarshal(raw, &env) != nil {
		t.Fatal("rejection changed data or audit, or invalid envelope")
	}
	if status == 409 {
		v := env.Error.Details.Violations
		if env.Error.Code != httpx.ErrCodeGateUnsatisfied || len(v) != 1 || v[0].Code != reason || v[0].Gate != "topology" || v[0].Message == "" {
			t.Fatal("missing topology conflict reason")
		}
	}
	return raw
}

func TestTopologyRenameRoundTripPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	other := *h
	other.EnvID = "main"
	id := addTopo(t, h, "old", "")
	topoSeed(t, &other, id, topologyDoc{"name": "old"})
	child := addTopo(t, h, "child", id)
	db := h.EnvDB()
	topoExec(t, db, `UPDATE cmdb_topology_nodes SET payload=payload||'{"description":"保留","hostIds":["host"],"custom":{"x":9007199254740995}}'::jsonb WHERE id=$1`, id)
	topoExec(t, db, `INSERT INTO cmdb_instances(kind,id,payload) VALUES('cmdb_host_t','host',jsonb_build_object('id','host','appid',$1::text,'topology_node',$2::text))`, h.EnvServer().LegacyAppID(), id)
	stable := func() string {
		var s string
		if err := db.QueryRow(`SELECT jsonb_agg(jsonb_build_array(id,seq,
 CASE WHEN id=$1 THEN payload-'name'-'updatedBy'-'updatedAt' ELSE payload END) ORDER BY seq,id)::text FROM cmdb_topology_nodes`, id).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before, remote := stable(), renameState(t, &other)
	member, uid := assettest.Login(t, h, "rename-ok")
	h.API("PUT", "/api/v1/system/environments/"+h.EnvID+"/members/"+uid, topologyDoc{"level": "operate"}, 200, nil)
	body := topologyDoc{"name": "  新名称　", "expectedName": " old\n"}
	req, _ := json.Marshal(body)
	status, raw := assettest.Raw(t, member, "PUT", renameURL(h, id), req, map[string]string{"X-Project-Id": "main", "X-User-Id": "forged"})
	var got map[string]string
	if status != 200 || json.Unmarshal(raw, &got) != nil || len(got) != 8 || got["name"] != "新名称" || got["appid"] != h.EnvServer().LegacyAppID() || got["updatedBy"] != uid || got["id"] != id {
		t.Fatalf("wrong rename response %d", status)
	}
	if _, err := time.Parse(time.RFC3339, got["updatedAt"]); err != nil {
		t.Fatal("invalid timestamp")
	}
	var page struct{ Items []topologyDoc }
	member.API("GET", topoURL(h), nil, 200, &page)
	var found int
	for _, it := range page.Items {
		switch it["id"] {
		case id:
			for _, key := range []string{"name", "updatedBy", "updatedAt", "appid"} {
				if it[key] != got[key] {
					t.Fatalf("tree differs at %s", key)
				}
			}
			found++
		case child:
			if it["parentId"] != id {
				t.Fatal("child detached")
			}
			found++
		}
	}
	if found != 2 || stable() != before || renameState(t, &other) != remote {
		t.Fatal("lost order, fields or environment isolation")
	}
	var audits int
	if err := db.QueryRow(`SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND actor_id=$2
 AND action='cmdb.topology.update' AND resource_type='cmdb' AND resource_id=$3 AND outcome='success'
 AND detail->'changes'->'名称'->>'from'='old' AND detail->>'name'='新名称'`, h.EnvID, uid, id).Scan(&audits); err != nil || audits != 1 {
		t.Fatal("missing rename audit")
	}
	renameReject(t, h, id, body, 409, "topology_name_changed")
	t.Log("evidence trimmed 200, 8 fields, same-ID isolation, preserved order, child, host IDs and large JSON number, audit once, stale 409")
}

func TestTopologyRenameScopePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	body := topologyDoc{"name": "private-marker", "expectedName": "old"}
	missing := renameReject(t, h, "missing", body, 404, "")
	for id, extra := range map[string]topologyDoc{
		"system": {"appid": "cmdb_system"}, "alias": {"appId": "foreign"}, "unowned": {"appid": nil}, "malformed": {"appid": 12},
		"env": {"envId": "main"}, "env-long": {"environmentId": "main"}, "project": {"projectId": "main"},
		"child": {"child": []any{topologyDoc{"instId": "shadow"}}}, "children": {"children": []any{topologyDoc{"id": "branch"}}},
		"malformed-legacy": {"child": true}, "builtin": {"scope": 0}, "idle": {"objId": "m_tenant"},
		"all": {}, "unassigned": {}, "biz:node/id:child": {}, "bad-name": {"name": false},
	} {
		t.Run(id, func(t *testing.T) {
			topoSeed(t, h, id, extra)
			if !bytes.Equal(missing, renameReject(t, h, id, body, 404, "")) {
				t.Fatal("protected node distinct from missing")
			}
		})
	}
	topoSeed(t, h, "shadow", nil)
	renameReject(t, h, "shadow", body, 404, "")
	topoSeed(t, h, "legacy-alias", topologyDoc{"appid": nil, "appId": h.EnvServer().LegacyAppID(), "child": []any{}})
	topoCall(t, h, "PUT", renameURL(h, "legacy-alias"), topologyDoc{"name": "changed", "expectedName": "name-legacy-alias"}, 200)
}

func TestTopologyRenameAssociationsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	db, appID := h.EnvDB(), h.EnvServer().LegacyAppID()
	for _, key := range []string{"topologyNode", "topology_node", "business_group", "businessGroup"} {
		t.Run(key, func(t *testing.T) {
			id := addTopo(t, h, "old-"+key, "")
			topoExec(t, db, `INSERT INTO cmdb_instances(kind,id,payload) VALUES('cmdb_host_t',$1,
 jsonb_build_object('id',$1::text,'appid',$2::text,$3::text,$4::text))`, "private-marker-"+key, appID, key, "\told-"+key+"　")
			// 主机改成按编号指，改名后还挂在这个节点上。
			topoCall(t, h, "PUT", renameURL(h, id), topologyDoc{"name": "next-" + key, "expectedName": "old-" + key}, 200)
			var linked bool
			if err := db.QueryRow(`SELECT payload=jsonb_build_object('id',$1::text,'appid',$2::text,'topology_node',$3::text) FROM cmdb_instances WHERE id=$1`,
				"private-marker-"+key, appID, id).Scan(&linked); err != nil || !linked {
				t.Fatal("host lost its node", err)
			}
		})
	}
	named := addTopo(t, h, "named", "")
	topoExec(t, db, `INSERT INTO cmdb_dynamic_groups(id,payload) VALUES('by-name',jsonb_build_object('id','by-name','appid',$1::text,
 'conditions','[{"field":"hostName","key":"","op":"equals","value":"named"},{"field":"topologyNode","key":"","op":"equals","value":"Named"}]'::jsonb))`, appID)
	topoExec(t, h.DB, `INSERT INTO cmdb_region_rules(id,environment_id,name,target_topology_node) VALUES('by-name',$1,'by-name','named')`, h.EnvID)
	topoCall(t, h, "PUT", renameURL(h, named), topologyDoc{"name": "renamed", "expectedName": "named"}, 200)
	var linked bool
	if err := db.QueryRow(`SELECT payload->'conditions'->0->>'value'='named' AND payload->'conditions'->1->>'value'=$1
 AND (SELECT target_topology_node FROM cmdb_region_rules WHERE id='by-name')=$1
 AND (SELECT detail->>'relinked'='2' FROM audit_env_events WHERE resource_id=$1 AND action='cmdb.topology.update')
 FROM cmdb_dynamic_groups WHERE id='by-name'`, named).Scan(&linked); err != nil || !linked {
		t.Fatal("group or rule lost its node", err)
	}
	// 有重名节点时说不清主机挂在谁下面，仍然不让改。
	twin := addTopo(t, h, "twin", "")
	topoSeed(t, h, "twin-2", topologyDoc{"name": "twin"})
	topoExec(t, db, `INSERT INTO cmdb_instances(kind,id,payload) VALUES('cmdb_host_t','on-twin',jsonb_build_object('id','on-twin','appid',$1::text,'topology_node','twin'))`, appID)
	renameReject(t, h, twin, topologyDoc{"name": "free", "expectedName": "twin"}, 409, "topology_name_referenced")
	id := addTopo(t, h, "original", "")
	topoExec(t, db, `INSERT INTO cmdb_instances(kind,id,payload) VALUES('cmdb_host_t','host','{"id":"host","service_group":[{"group_name":"legacy-group"}]}');
 INSERT INTO cmdb_dynamic_groups(id,payload) VALUES('d','{"id":"d","conditions":[{"field":"topologyNode","op":"contains","value":"DYNAMIC"}]}'),
 ('c','{"id":"c","conditions":[{"field":"topologyNode","op":"contains","value":"Condition"}]}')`)
	topoExec(t, h.DB, `INSERT INTO cmdb_region_rules(id,environment_id,name,target_topology_node) VALUES('r',$1,'private-marker','regional'),('r2','main','r2','other-env')`, h.EnvID)
	for _, name := range []string{"condition", "legacy-group", "dynamic", "regional"} {
		t.Run(name, func(t *testing.T) {
			renameReject(t, h, id, topologyDoc{"name": name, "expectedName": "original"}, 409, "topology_name_referenced")
		})
	}
	topoCall(t, h, "PUT", renameURL(h, id), topologyDoc{"name": "other-env", "expectedName": "original"}, 200)
	t.Log("evidence both old-name loss and new-name capture refused, foreign rule ignored")
}

func TestTopologyRenameValidationPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	id := addTopo(t, h, "old", "")
	before := renameState(t, h)
	for _, tc := range []struct{ body, fields string }{
		{`{}`, "name expectedName"},
		{`{"name":"　","expectedName":null}`, "name expectedName"},
		{`{"name":"private-marker\u0000","expectedName":[] }`, "name expectedName"},
		{`{"name":1,"expectedName":false}`, "name expectedName"},
		{`{"name":"private-marker","name":"a","expectedName":"old","expectedName":"old"}`, "name expectedName"},
		{`{"name":"private-marker","expectedName":"old","appid":"x","parentId":"y","not safe":true}`, "appid body"},
		{`[]`, "body"},
	} {
		code, raw := assettest.Raw(t, h, "PUT", renameURL(h, id), []byte(tc.body), nil)
		assettest.RequireFields(t, code, raw, []string{"private-marker", "not safe"}, strings.Fields(tc.fields)...)
	}
	for _, bad := range []string{`{"name":`, `{} {}`, `{}` + strings.Repeat(" ", (64<<10)-1)} {
		if code, _ := assettest.Raw(t, h, "PUT", renameURL(h, id), []byte(bad), nil); code != 400 {
			t.Fatalf("invalid body %d", code)
		}
	}
	if before != renameState(t, h) {
		t.Fatal("validation mutated data or audit")
	}
	good := `{"expectedName":"old","name":"new"}`
	if code, _ := assettest.Raw(t, h, "PUT", renameURL(h, id), []byte(good+strings.Repeat(" ", (64<<10)-len(good))), nil); code != 200 {
		t.Fatal("64 KiB should pass")
	}
}

func queueRename(t *testing.T, ctx context.Context, h *sampleproduct.ClusterHarness, id string, i int, result chan<- int) {
	t.Helper()
	r, err := http.NewRequestWithContext(ctx, "PUT", h.HTTP.URL+renameURL(h, id), strings.NewReader(fmt.Sprintf(`{"name":"new-%d","expectedName":"old"}`, i)))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/json")
	r.AddCookie(h.AdminCookie)
	r.AddCookie(h.CSRFCookie)
	r.Header.Set("X-CSRF-Token", h.CSRFCookie.Value)
	go func() {
		resp, e := h.HTTP.Client().Do(r)
		if e != nil {
			result <- 0
			return
		}
		resp.Body.Close()
		result <- resp.StatusCode
	}()
}

func TestTopologyRenameConcurrencyPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	id := addTopo(t, h, "old", "")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	gate, err := h.EnvDB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback()
	if err = catalog.CatalogLock(ctx, gate, h.EnvServer().LegacyAppID()); err != nil {
		t.Fatal(err)
	}
	result := make(chan int, 2)
	for i := 1; i <= 2; i++ {
		queueRename(t, ctx, h, id, i, result)
		waitTopologyQueue(t, ctx, gate, result, i)
	}
	if err = gate.Commit(); err != nil {
		t.Fatal(err)
	}
	codes := []int{<-result, <-result}
	slices.Sort(codes)
	var ok bool
	if err = h.EnvDB().QueryRow(`SELECT count(*)=1 AND bool_and(a.detail->>'name'=n.payload->>'name')
 FROM audit_env_events a JOIN cmdb_topology_nodes n ON n.id=a.resource_id
 WHERE a.environment_id=$1 AND a.resource_id=$2 AND a.action='cmdb.topology.update'`, h.EnvID, id).Scan(&ok); err != nil || !ok || !slices.Equal(codes, []int{200, 409}) {
		t.Fatalf("unexpected queued results %v", codes)
	}
	t.Log("evidence two observed lock waiters with one expectedName, one 200 and one 409, one matching audit")
}

func TestTopologyRenameAfterWaitPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	member, uid := assettest.Login(t, h, "queued-rename")
	role := "/api/v1/system/environments/" + h.EnvID + "/members/" + uid
	h.API("PUT", role, topologyDoc{"level": "operate"}, 200, nil)
	for _, tc := range []struct {
		name   string
		status int
	}{{"owner", 404}, {"name", 409}, {"association", 409}, {"permission", 403}} {
		t.Run(tc.name, func(t *testing.T) {
			id := addTopo(t, h, "old", "")
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			gate, err := h.EnvDB().BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer gate.Rollback()
			if err = catalog.CatalogLock(ctx, gate, h.EnvServer().LegacyAppID()); err != nil {
				t.Fatal(err)
			}
			done := make(chan int, 1)
			queueRename(t, ctx, member, id, 1, done)
			waitTopologyQueue(t, ctx, gate, done, 1)
			want := "old"
			switch tc.name {
			case "owner":
				_, err = gate.ExecContext(ctx, `UPDATE cmdb_topology_nodes SET payload=payload||'{"appId":"elsewhere"}' WHERE id=$1`, id)
			case "name":
				want = "newer"
				_, err = gate.ExecContext(ctx, `UPDATE cmdb_topology_nodes SET payload=payload||'{"name":"newer"}' WHERE id=$1`, id)
			case "association":
				_, err = gate.ExecContext(ctx, `INSERT INTO cmdb_instances(kind,id,payload) VALUES('cmdb_host_t','queued-host','{"id":"queued-host","business_group":"old"}')`)
			case "permission":
				h.API("DELETE", role, nil, 200, nil)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err = gate.Commit(); err != nil {
				t.Fatal(err)
			}
			if code := <-done; code != tc.status {
				t.Fatalf("queued rename %d", code)
			}
			var ok bool
			if err = h.EnvDB().QueryRow(`SELECT payload->>'name'=$2 AND NOT EXISTS (SELECT 1 FROM audit_env_events
 WHERE environment_id=$3 AND action='cmdb.topology.update' AND resource_id=$1) FROM cmdb_topology_nodes WHERE id=$1`, id, want, h.EnvID).Scan(&ok); err != nil || !ok {
				t.Fatal("rejected queued write mutated row or audit")
			}
		})
	}
	t.Log("evidence queued owner/name/association/permission changes 404/409/409/403, no successful audit")
}

func TestTopologyRenamePermissionsAndRollbackPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	id := addTopo(t, h, "old", "")
	before := renameState(t, h)
	req := topologyDoc{"expectedName": "old", "name": "private-marker"}
	guest := *h
	guest.AdminCookie, guest.CSRFCookie = nil, nil
	topoCall(t, &guest, "PUT", renameURL(h, id), req, 401)
	user, uid := assettest.Login(t, h, "rename-denied")
	path := "/api/v1/system/environments/" + h.EnvID + "/members/" + uid
	h.API("PUT", path, topologyDoc{"level": "read"}, 200, nil)
	topoCall(t, user, "PUT", renameURL(h, id), req, 403)
	h.API("DELETE", path, nil, 200, nil)
	topoCall(t, user, "PUT", renameURL(h, id), req, 404)
	topoExec(t, h.DB, `CREATE FUNCTION reject_rename() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF NEW.action='cmdb.topology.update' THEN RAISE EXCEPTION 'private-marker'; END IF; RETURN NEW; END $$;
 CREATE TRIGGER reject_rename BEFORE INSERT ON audit_env_events FOR EACH ROW EXECUTE FUNCTION reject_rename()`)
	raw := renameReject(t, h, id, req, 500, "")
	if !bytes.Contains(raw, []byte("INTERNAL_ERROR")) || bytes.Contains(raw, []byte("pq:")) || before != renameState(t, h) {
		t.Fatal("permission or audit failure changed state or leaked SQL")
	}
	t.Log("evidence anonymous 401, viewer 403, revoked 404, audit rejected 500 with rollback")
}

func TestTopologyRenameContractPostgres(t *testing.T) {
	const path = topologyCreatePath + "/{id}"
	h := sampleproduct.NewClusterHarness(t, 0)
	var runtime openapi.Document
	h.API("GET", "/api/v1/openapi.json", nil, 200, &runtime)
	offline, specs := app.CollectOpenAPIWithSpecs()
	match := func(r httpx.RouteSpec) bool { return r.Method == "PUT" && r.Pattern == path }
	found := 0
	for _, r := range specs {
		if match(r) {
			found++
			if r.Idempotent || r.Permission != "cmdb.asset:write" || r.Scope != httpx.ScopeEnvironment || r.Request == nil || r.Response == nil {
				t.Fatal("wrong rename contract")
			}
		}
	}
	if found != 1 {
		t.Fatal("expected rename route")
	}
	for _, d := range []openapi.Document{offline, runtime} {
		if issues := openapi.ValidateDomainWriteContracts(specs, d, match); len(issues) != 0 {
			t.Fatal(issues)
		}
		op := d.Paths[path]["put"].(definitionDoc)
		responses := op["responses"].(definitionDoc)
		ref := func(x any) any {
			return x.(definitionDoc)["content"].(definitionDoc)["application/json"].(definitionDoc)["schema"].(definitionDoc)["$ref"]
		}
		if ref(op["requestBody"]) != "#/components/schemas/CMDBTopologyUpdateRequest" || ref(responses["200"]) != "#/components/schemas/CMDBTopologyUpdateResult" {
			t.Fatal("unexpected schema refs")
		}
		for _, code := range []string{"400", "401", "403", "404", "409", "422", "500"} {
			if ref(responses[code]) != "#/components/schemas/ErrorEnvelope" {
				t.Fatal("missing error schema")
			}
		}
		for k, want := range map[string][]string{"Request": {"expectedName", "name"}, "Result": {"appid", "description", "id", "level", "name", "parentId", "updatedAt", "updatedBy"}} {
			o := d.Components.Schemas["CMDBTopologyUpdate"+k].(definitionDoc)
			if len(o["properties"].(definitionDoc)) != map[string]int{"Request": 5, "Result": 8}[k] || o["additionalProperties"] != false || !reflect.DeepEqual(assettest.SchemaTypes(o["required"]), want) {
				t.Fatal("unexpected rename fields")
			}
		}
	}
}
