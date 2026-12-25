package topology_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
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

const topologyCreatePath = "/environments/{project}/cmdb/topology"

func checkTopologyCreateContract(t *testing.T, specs []httpx.RouteSpec, doc openapi.Document) {
	t.Helper()
	match := func(s httpx.RouteSpec) bool {
		return s.Pattern == topologyCreatePath && s.Method == http.MethodPost
	}
	if issues := openapi.ValidateDomainWriteContracts(specs, doc, match); len(issues) > 0 {
		t.Fatal(issues)
	}
	count := 0
	const req, res = "CMDBTopologyNodeRequest", "CMDBTopologyNodeResult"
	for _, s := range specs {
		if !match(s) {
			continue
		}
		count++
		if s.Scope != httpx.ScopeEnvironment || s.EnvParam != "project" || s.Permission != "cmdb.asset:write" || s.Idempotent ||
			s.Request == nil || s.Response == nil || reflect.TypeOf(s.Request).Name() != req || reflect.TypeOf(s.Response).Name() != res {
			t.Fatal("wrong topology create registration")
		}
	}
	if count != 1 {
		t.Fatal("expected exactly one topology create route")
	}
	ref := func(body any) any {
		return body.(definitionDoc)["content"].(definitionDoc)["application/json"].(definitionDoc)["schema"].(definitionDoc)["$ref"]
	}
	op := doc.Paths[topologyCreatePath]["post"].(definitionDoc)
	body := op["requestBody"].(definitionDoc)
	replies := op["responses"].(definitionDoc)
	if op["operationId"] != "postEnvironmentsProjectCmdbTopology" || body["required"] != true ||
		ref(body) != "#/components/schemas/"+req || replies["200"] != nil || ref(replies["201"]) != "#/components/schemas/"+res {
		t.Fatal("wrong request or create response")
	}
	for _, code := range []string{"400", "401", "403", "404", "409", "422", "500"} {
		if ref(replies[code]) != "#/components/schemas/ErrorEnvelope" {
			t.Fatalf("missing error envelope %s", code)
		}
	}
	for _, key := range []string{req, res} {
		schema := doc.Components.Schemas[key].(definitionDoc)
		props := schema["properties"].(definitionDoc)
		required := []string{"name"}
		size := 5
		if key == res {
			size = 9
			required = []string{"appid", "description", "hostIds", "id", "level", "name", "parentId", "updatedAt", "updatedBy"}
			if props["updatedAt"].(definitionDoc)["format"] != "date-time" {
				t.Fatal("missing updatedAt format")
			}
		}
		if len(props) != size || !slices.Equal(assettest.SchemaTypes(schema["required"]), required) || schema["additionalProperties"] != false {
			t.Fatalf("unexpected fields in %s", key)
		}
		for _, field := range []string{"name", "parentId", "level", "description", "hostIds", "id", "appid", "updatedBy", "updatedAt"}[:size] {
			prop := props[field].(definitionDoc)
			types := []string{"string"}
			if field == "hostIds" {
				types = []string{"array", "null"}
				item := prop["items"].(definitionDoc)
				if item["type"] != "string" || item["pattern"] != `\S` || fmt.Sprint(item["minLength"]) != "1" {
					t.Fatal("wrong hostIds item type")
				}
			} else if key == req && field != "name" {
				types = []string{"string", "null"}
				if prop["default"] != "" {
					t.Fatalf("wrong default %s", field)
				}
			}
			label, _ := prop["title"].(string)
			if label == "" || !slices.Equal(assettest.SchemaTypes(prop["type"]), types) {
				t.Fatalf("wrong label or nullability for %s.%s", key, field)
			}
		}
		name := props["name"].(definitionDoc)
		if fmt.Sprint(name["minLength"]) != "1" || name["pattern"] != `\S` {
			t.Fatal("name constraints missing")
		}
	}
}

func TestTopologyCreateContractOffline(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()
	checkTopologyCreateContract(t, specs, doc)
}

func TestTopologyCreateContractRuntimePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	var live openapi.Document
	h.API("GET", "/api/v1/openapi.json", nil, 200, &live)
	checkTopologyCreateContract(t, h.Server.RegisteredAPIRoutes(), live)
	fragment := func(doc openapi.Document) []byte {
		raw, err := json.Marshal([]any{doc.Paths[topologyCreatePath]["post"], doc.Components.Schemas["CMDBTopologyNodeRequest"], doc.Components.Schemas["CMDBTopologyNodeResult"]})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	if !bytes.Equal(fragment(live), fragment(app.CollectOpenAPIDocument())) {
		t.Fatal("runtime and offline topology contracts differ")
	}
}

func TestTopologyCreateCompatibilityPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	other := *h
	other.EnvID = "main"
	remote := topologyState(t, &other)
	actor, uid := assettest.Login(t, h, "topo-create")
	h.API("PUT", "/api/v1/system/environments/"+h.EnvID+"/members/"+uid, topologyDoc{"level": "operate"}, 200, nil)
	parent := addTopo(t, h, "parent", "")
	for _, tc := range []struct {
		title, body, name, parent, level, description string
		hosts                                         any
	}{
		{"omitted", `{"name":"  根　"}`, "根", "", "", "", nil},
		{"null", `{"name":"node","parentId":null,"description":null,"level":null,"hostIds":null}`, "node", "", "", "", nil},
		{"empty", `{"name":"empty","parentId":" \t","level":" ","description":"","hostIds":[]}`, "empty", "", "", "", []any{}},
		{"child", fmt.Sprintf(`{"name":" 子节点 ","parentId":"  %s\n","level":" 自定义层级 ","description":"  第一行\n第二行\t","hostIds":[" z ","a","a"]}`, parent), "子节点", parent, "自定义层级", "第一行\n第二行", []any{" z ", "a", "a"}},
		{"exact-limit", `{"name":"limit"}` + strings.Repeat(" ", (64<<10)-len(`{"name":"limit"}`)), "limit", "", "", "", nil},
	} {
		t.Run(tc.title, func(t *testing.T) {
			code, raw := assettest.Raw(t, actor, "POST", topoURL(h), []byte(tc.body), map[string]string{"X-Project-Id": other.EnvID, "X-User-Id": "forged"})
			var result topologyDoc
			if code != 201 || json.Unmarshal(raw, &result) != nil {
				t.Fatalf("unexpected create status %d or invalid JSON", code)
			}
			id, _ := result["id"].(string)
			at, _ := result["updatedAt"].(string)
			if _, err := time.Parse(time.RFC3339, at); err != nil || id == "" {
				t.Fatal("missing server metadata")
			}
			want := topologyDoc{"id": id, "name": tc.name, "parentId": tc.parent, "level": tc.level, "description": tc.description, "hostIds": tc.hosts,
				"appid": h.EnvServer().LegacyAppID(), "updatedBy": uid, "updatedAt": at}
			if !reflect.DeepEqual(result, want) {
				t.Fatal("create response fields or normalization differ")
			}
			var stored bool
			var audits int
			if err := h.EnvDB().QueryRowContext(t.Context(), `SELECT payload=$2::jsonb FROM cmdb_topology_nodes WHERE id=$1`, id, string(raw)).Scan(&stored); err != nil || !stored {
				t.Fatal("stored payload differs from 201")
			}
			if err := h.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM audit_env_events
 WHERE project_id=$1 AND resource_type='cmdb' AND resource_id=$2 AND actor_id=$3
 AND action='cmdb.topology.create' AND outcome='success' AND detail->>'name'=$4`, h.EnvID, id, uid, tc.name).Scan(&audits); err != nil || audits != 1 {
				t.Fatal("expected one matching create audit")
			}
			var page struct{ Items []topologyDoc }
			h.API("GET", topoURL(h), nil, 200, &page)
			want["editable"] = true // 列表多告诉页面这个节点能改
			matches := 0
			for _, item := range page.Items {
				if item["id"] == id {
					matches++
					if !reflect.DeepEqual(item, want) {
						t.Fatal("tree readback differs from 201")
					}
				}
			}
			if matches != 1 || topologyState(t, &other) != remote {
				t.Fatal("readback or isolation failed")
			}
		})
	}
	t.Log("201 nine fields, storage, GET and actor audit checked, other environment unchanged")
}

func TestTopologyCreateValidationPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	other := *h
	other.EnvID = "main"
	topoSeed(t, &other, "other-only", nil)
	topoSeed(t, h, "wrong-app", topologyDoc{"appId": "private-marker"})
	for _, tc := range []struct {
		title, body string
		status      int
		fields      string
	}{
		{"absent", "", 400, ""},
		{"malformed", `{"name":"private-marker",`, 400, ""},
		{"trailing", `{"name":"private-marker"} {}`, 400, ""},
		{"over-limit", `{"name":"large"}` + strings.Repeat(" ", (64<<10)+1-len(`{"name":"large"}`)), 400, ""},
		{"over-in-string", `{"name":"` + strings.Repeat("中", 22000) + `"}`, 400, ""},
		{"non-object", `[]`, 422, "body"},
		{"null-body", `null`, 422, "body"},
		{"missing", `{}`, 422, "name"},
		{"null-name", `{"name":null}`, 422, "name"},
		{"blank-name", `{"name":"\t　\n"}`, 422, "name"},
		{"types", `{"name":1,"parentId":true,"level":[],"description":{},"hostIds":"private-marker"}`, 422, "name parentId level hostIds description"},
		{"nul", `{"name":"private-marker\u0000","parentId":"a\u0000","level":"\u0000","description":"\u0000","hostIds":["ok","\u0000"]}`, 422, "name parentId level hostIds[1] description"},
		{"hosts", `{"name":"private-marker","hostIds":["ok",null,{},true,3,[],"","\t "]}`, 422, "hostIds[1] hostIds[2] hostIds[3] hostIds[4] hostIds[5] hostIds[6] hostIds[7]"},
		{"host-null-item", `{"name":"private-marker","hostIds":["valid",null]}`, 422, "hostIds[1]"},
		{"host-blank-item", `{"name":"private-marker","hostIds":["valid","　"]}`, 422, "hostIds[1]"},
		{"host-invalid-container", `{"name":"private-marker","hostIds":{}}`, 422, "hostIds"},
		{"duplicate", `{"name":"private-marker","\u006eame":"next","parentId":"absent","parentId":"","level":null,"level":"x","hostIds":null,"hostIds":[],"description":"x","description":null}`, 422, "name parentId level hostIds description"},
		{"metadata", `{"name":"private-marker","appid":"fake","id":"fake","updatedAt":0,"updatedBy":"fake"}`, 422, "appid id updatedAt updatedBy"},
		{"unknown", `{"name":"private-marker","Name":"alias","extra":1,"private-marker key":1}`, 422, "Name extra body"},
		{"missing-parent", `{"name":"child","parentId":"private-marker"}`, 422, "parentId"},
		{"cross-environment", `{"name":"child","parentId":" other-only "}`, 422, "parentId"},
		{"cross-app", `{"name":"child","parentId":"wrong-app"}`, 422, "parentId"},
	} {
		t.Run(tc.title, func(t *testing.T) {
			before, remote := topologyState(t, h), topologyState(t, &other)
			code, raw := assettest.Raw(t, h, "POST", topoURL(h), []byte(tc.body), nil)
			if before != topologyState(t, h) || remote != topologyState(t, &other) {
				t.Fatalf("rejection changed data or audit, status=%d", code)
			}
			var problem assettest.FieldsEnvelope
			if code != tc.status || json.Unmarshal(raw, &problem) != nil || problem.Error.Code != httpx.DefaultErrorCode(tc.status) {
				t.Fatalf("unexpected error envelope or status %d, want %d", code, tc.status)
			}
			for _, s := range []string{"private-marker", "cmdb_topology_nodes", "SQLSTATE", "pq:"} {
				if bytes.Contains(raw, []byte(s)) {
					t.Fatal("request content or SQL disclosed")
				}
			}
			var got []string
			for _, f := range problem.Error.Details.Fields {
				if strings.TrimSpace(f.Message) == "" {
					t.Fatal("empty field error")
				}
				got = append(got, f.Field)
			}
			if !slices.Equal(got, strings.Fields(tc.fields)) {
				t.Fatalf("expected field paths %s", tc.fields)
			}
		})
	}
}

func TestTopologyCreateQueuedPermissionAndAuditPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	id := addTopo(t, h, "root", "")
	member, uid := assettest.Login(t, h, "topo-recheck")
	path := "/api/v1/system/environments/" + h.EnvID + "/members/" + uid
	h.API("PUT", path, topologyDoc{"level": "operate"}, 200, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	gate, err := h.EnvDB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback()
	if err := catalog.CatalogLock(ctx, gate, h.EnvServer().LegacyAppID()); err != nil {
		t.Fatal(err)
	}
	before := topologyState(t, h)
	queued := queuedTopologyRequest(t, ctx, member, id, true)
	waitTopologyQueue(t, ctx, gate, queued, 1)
	h.API("DELETE", path, nil, 200, nil)
	if err := gate.Commit(); err != nil {
		t.Fatal(err)
	}
	if code := <-queued; code != 403 || topologyState(t, h) != before {
		t.Fatalf("queued POST after revocation status=%d", code)
	}
	topoCall(t, member, "POST", topoURL(h), topologyDoc{"name": "private-marker", "parentId": id}, 404)
	topoExec(t, h.DB, `CREATE FUNCTION reject_create_audit() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF NEW.action='cmdb.topology.create' THEN RAISE EXCEPTION 'private-marker'; END IF; RETURN NEW; END $$;
 CREATE TRIGGER reject_create BEFORE INSERT ON audit_env_events FOR EACH ROW EXECUTE FUNCTION reject_create_audit()`)
	raw := topoCall(t, h, "POST", topoURL(h), topologyDoc{"parentId": id, "name": "private-marker"}, 500)
	var problem httpx.ErrorEnvelope
	if json.Unmarshal(raw, &problem) != nil || problem.Error.Code != httpx.ErrCodeInternal || bytes.Contains(raw, []byte("pq:")) || before != topologyState(t, h) {
		t.Fatal("expected sanitized error and full rollback")
	}
	t.Log("queued POST 403 after revocation, unbound 404, audit failure 500, no data or success audit changes")
}
