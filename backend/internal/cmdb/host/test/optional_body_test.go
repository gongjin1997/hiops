package host_test

import (
	"net/http"
	"testing"

	"hiops/internal/app"
	"hiops/internal/openapi"
	"hiops/internal/testkit/sampleproduct"
)

func assertHostBodyPresence(t *testing.T, doc openapi.Document) {
	t.Helper()
	const hosts = "/environments/{environment}/hosts"
	for _, route := range []struct {
		method, path, model string
		required            bool
	}{
		{"post", hosts, "CreateHostRequest", true},
		{"put", hosts + "/{hostId}/lifecycle", "UpdateHostLifecycleRequest", true},
		{"post", hosts + "/{hostId}/requests", "CreateHostUsageRequest", true},
		{"post", hosts + "/{hostId}/requests/{requestId}/return", "ReturnHostUsageRequest", false},
	} {
		op, _ := doc.Paths[route.path][route.method].(map[string]any)
		body, _ := op["requestBody"].(map[string]any)
		if body["required"] != route.required {
			t.Errorf("%s %s requestBody.required=%v, want %t", route.method, route.path, body["required"], route.required)
		}
		content, _ := body["content"].(map[string]any)
		jsonBody, _ := content["application/json"].(map[string]any)
		schema, _ := jsonBody["schema"].(map[string]any)
		if schema["$ref"] != "#/components/schemas/"+route.model {
			t.Errorf("%s %s request reference changed", route.method, route.path)
		}
	}
	model := doc.Components.Schemas["ReturnHostUsageRequest"].(map[string]any)
	reason := model["properties"].(map[string]any)["reason"].(map[string]any)
	// The decoded HTTP document represents numbers as float64.
	max := reason["maxLength"]
	if _, required := model["required"]; required || reason["title"] != "归还原因" || reason["type"] != "string" || max != 2400 && max != float64(2400) {
		t.Fatal("optional reason contract changed")
	}
}

func TestHostBodyPresenceOffline(t *testing.T) {
	assertHostBodyPresence(t, app.CollectOpenAPIDocument())
}

func TestHostBodyPresenceRuntimePG16(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	var doc openapi.Document
	h.API(http.MethodGet, "/api/v1/openapi.json", nil, http.StatusOK, &doc)
	assertHostBodyPresence(t, doc)
}
