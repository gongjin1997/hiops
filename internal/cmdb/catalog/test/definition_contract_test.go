package catalog_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/testkit/sampleproduct"
)

var definitionMatchFields = []string{"", "hostName", "host_name", "address", "host_innerip", "regionCode", "region_code", "regionName", "region_name", "securityZoneName", "group_name", "businessGroup", "business_group", "topologyNode", "topology_node", "lifecycleStatus", "lifecycle_status"}

func checkDefinitionContracts(t *testing.T, specs []httpx.RouteSpec, doc openapi.Document) {
	t.Helper()
	const base = "/environments/{project}/cmdb/"
	type route struct{ model, permission, operation string }
	routes := map[string]route{
		"POST " + base + "processes":          {"CMDBProcess", "cmdb.asset:write", "postEnvironmentsProjectCmdbProcesses"},
		"PUT " + base + "processes/{id}":      {"CMDBProcess", "cmdb.asset:write", "putEnvironmentsProjectCmdbProcessesId"},
		"POST " + base + "dynamic-groups":     {"CMDBDynamicGroup", "cmdb.model:write", "postEnvironmentsProjectCmdbDynamicGroups"},
		"PUT " + base + "dynamic-groups/{id}": {"CMDBDynamicGroup", "cmdb.model:write", "putEnvironmentsProjectCmdbDynamicGroupsId"},
	}
	match := func(s httpx.RouteSpec) bool { _, ok := routes[s.Method+" "+s.Pattern]; return ok }
	if issues := openapi.ValidateDomainWriteContracts(specs, doc, match); len(issues) > 0 {
		t.Fatal(issues)
	}
	ref := func(obj any) any {
		return obj.(definitionDoc)["content"].(definitionDoc)["application/json"].(definitionDoc)["schema"].(definitionDoc)["$ref"]
	}
	count := 0
	for _, s := range specs {
		if !match(s) {
			continue
		}
		count++
		want := routes[s.Method+" "+s.Pattern]
		if s.Request == nil || s.Response == nil || s.EnvParam != "project" || s.Scope != httpx.ScopeEnvironment || s.Permission != want.permission || s.Idempotent {
			t.Fatalf("registration changed %s", s.Pattern)
		}
		op := doc.Paths[s.Pattern][strings.ToLower(s.Method)].(definitionDoc)
		body := op["requestBody"].(definitionDoc)
		if op["operationId"] != want.operation || body["required"] != true || ref(body) != "#/components/schemas/"+want.model+"Request" {
			t.Fatal("wrong request or operation")
		}
		status := "200"
		if s.Method == "POST" {
			status = "201"
		}
		responses := op["responses"].(definitionDoc)
		if ref(responses[status]) != "#/components/schemas/"+want.model+"Result" || ref(responses["422"]) != "#/components/schemas/ErrorEnvelope" {
			t.Fatal("wrong success or validation response")
		}
	}
	if count != 4 {
		t.Fatalf("expected 4 writes, got %d", count)
	}
	for _, resource := range []string{"processes", "dynamic-groups"} {
		if _, ok := doc.Paths[base+resource+"/{id}"]["delete"].(definitionDoc)["requestBody"]; ok {
			t.Fatal("DELETE gained a body")
		}
	}
	for model, labels := range map[string]map[string]string{
		"CMDBProcess":      {"name": "进程名称", "processName": "进程名", "port": "端口", "workDir": "工作目录", "hostNames": "主机名列表"},
		"CMDBDynamicGroup": {"name": "分组名称", "matchField": "匹配字段", "matchPattern": "匹配值", "description": "说明"},
	} {
		input := doc.Components.Schemas[model+"Request"].(definitionDoc)
		props := input["properties"].(definitionDoc)
		required, _ := json.Marshal(input["required"])
		if string(required) != `["name"]` || len(props) != len(labels) || input["additionalProperties"] != false {
			t.Fatal("request field set or optionality")
		}
		for key, label := range labels {
			if props[key].(definitionDoc)["title"] != label {
				t.Fatalf("title %s", key)
			}
		}
		name := props["name"].(definitionDoc)
		if name["minLength"] != float64(1) || name["pattern"] != `\S` {
			t.Fatal("name constraints")
		}
		result := doc.Components.Schemas[model+"Result"].(definitionDoc)["properties"].(definitionDoc)
		if len(result) != len(props)+4 {
			t.Fatal("incorrect write response fields")
		}
		for _, key := range []string{"id", "appid", "updatedBy", "updatedAt"} {
			if result[key] == nil || props[key] != nil {
				t.Fatalf("metadata %s", key)
			}
		}
		if model == "CMDBProcess" {
			p := props["port"].(definitionDoc)
			if p["minimum"] != float64(0) || p["maximum"] != float64(65535) || p["default"] != float64(0) || p["type"] != "integer" {
				t.Fatal("port contract")
			}
			hosts := props["hostNames"].(definitionDoc)
			if hosts["type"] != "array" || hosts["items"].(definitionDoc)["type"] != "string" || !reflect.DeepEqual(result["hostNames"].(definitionDoc)["type"], []any{"array", "null"}) {
				t.Fatal("host list contract")
			}
		} else {
			field := props["matchField"].(definitionDoc)
			raw, _ := json.Marshal(field["enum"])
			want, _ := json.Marshal(definitionMatchFields)
			if string(raw) != string(want) || field["default"] != "hostName" || result["matchedHosts"] != nil {
				t.Fatal("match field contract")
			}
		}
	}
}

func TestCMDBDefinitionContractsOffline(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()
	// Normalize JSON numbers and lists just as an HTTP client does.
	raw, err := json.Marshal(doc)
	var decoded openapi.Document
	if err != nil || json.Unmarshal(raw, &decoded) != nil {
		t.Fatal("invalid document")
	}
	checkDefinitionContracts(t, specs, decoded)
}

func TestCMDBDefinitionContractsRuntimePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	var doc openapi.Document
	h.API(http.MethodGet, "/api/v1/openapi.json", nil, 200, &doc)
	checkDefinitionContracts(t, h.Server.RegisteredAPIRoutes(), doc)
}
