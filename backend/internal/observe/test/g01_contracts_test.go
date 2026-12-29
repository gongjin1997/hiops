package observe_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"unicode"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/observe"
	"hiops/internal/openapi"
)

func hasHanObserve(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func TestObserveDomainG01ContractsAndTitlesOffline(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()
	if typos := openapi.CheckISS24Typos(doc); len(typos) != 0 {
		t.Fatalf("unexpected ISS-24 typos: %v", typos)
	}

	matchObserveWrites := func(spec httpx.RouteSpec) bool {
		switch strings.ToUpper(spec.Method) + " " + spec.Pattern {
		case "POST /environments/{environment}/checks",
			"PUT /environments/{environment}/checks/{checkId}",
			"POST /environments/{environment}/checks/{checkId}/run",
			"POST /environments/{environment}/incidents/{incident}/actions":
			return true
		default:
			return false
		}
	}
	if problems := openapi.ValidateDomainWriteContracts(specs, doc, matchObserveWrites); len(problems) != 0 {
		t.Fatalf("ValidateDomainWriteContracts failed for observe domain: %v", problems)
	}

	// Ensure no duplicate package-prefixed schema was emitted for ObserveCheckRunRequest.
	if _, dup := doc.Components.Schemas["ObserveObserveCheckRunRequest"]; dup {
		t.Fatal("unexpected duplicate ObserveObserveCheckRunRequest schema")
	}

	observeRoutes := []struct {
		method, path string
	}{
		{"GET", "/environments/{environment}/overview/attention"},
		{"GET", "/environments/{environment}/overview"},
		{"GET", "/environments/{environment}/metrics/business"},
		{"GET", "/system/metrics/business"},
		{"GET", "/environments/{environment}/telemetry"},
		{"GET", "/environments/{environment}/incidents"},
		{"GET", "/environments/{environment}/incidents/{incident}"},
		{"POST", "/environments/{environment}/incidents/{incident}/actions"},
		{"GET", "/environments/{environment}/checks"},
		{"POST", "/environments/{environment}/checks"},
		{"PUT", "/environments/{environment}/checks/{checkId}"},
		{"DELETE", "/environments/{environment}/checks/{checkId}"},
		{"POST", "/environments/{environment}/checks/{checkId}/run"},
		{"GET", "/environments/{environment}/check-runs"},
		{"GET", "/environments/{environment}/check-runs/{runId}"},
		{"GET", "/environments/{environment}/check-metrics"},
	}

	for _, rt := range observeRoutes {
		op, ok := doc.Paths[rt.path][strings.ToLower(rt.method)].(map[string]any)
		if !ok {
			t.Fatalf("missing operation %s %s in OpenAPI", rt.method, rt.path)
		}
		summary, _ := op["summary"].(string)
		if !hasHanObserve(summary) || summary == rt.method+" "+rt.path {
			t.Fatalf("%s %s missing Chinese summary: %q", rt.method, rt.path, summary)
		}
	}

	// Verify POST /checks/{checkId}/run uses ObserveCheckRunRequest with optional body.
	runOp := doc.Paths["/environments/{environment}/checks/{checkId}/run"]["post"].(map[string]any)
	rb := runOp["requestBody"].(map[string]any)
	if req, _ := rb["required"].(bool); req {
		t.Fatalf("POST /checks/{checkId}/run requestBody.required = true, want false (optional for platform checks)")
	}
	ref := rb["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["$ref"]
	if ref != "#/components/schemas/ObserveCheckRunRequest" {
		t.Fatalf("POST /checks/{checkId}/run schema $ref = %v, want ObserveCheckRunRequest", ref)
	}
	props := doc.Components.Schemas["ObserveCheckRunRequest"].(map[string]any)["properties"].(map[string]any)
	targetProp, ok := props["targetHosts"].(map[string]any)
	if !ok {
		t.Fatal("ObserveCheckRunRequest missing targetHosts property")
	}
	if title, _ := targetProp["title"].(string); !hasHanObserve(title) {
		t.Fatalf("ObserveCheckRunRequest.targetHosts missing Chinese title: %q", title)
	}
	if len(props) != reflect.TypeOf(observe.ObserveCheckRunRequest{}).NumField() {
		t.Fatalf("ObserveCheckRunRequest properties count mismatch")
	}

	// Verify JSON decode round-trip matches the declared ObserveCheckRunRequest struct.
	var decoded observe.ObserveCheckRunRequest
	if err := json.Unmarshal([]byte(`{"targetHosts":["host-a","host-b"]}`), &decoded); err != nil {
		t.Fatalf("unmarshal ObserveCheckRunRequest: %v", err)
	}
	if len(decoded.TargetHosts) != 2 || decoded.TargetHosts[0] != "host-a" || decoded.TargetHosts[1] != "host-b" {
		t.Fatalf("unexpected decoded ObserveCheckRunRequest: %+v", decoded)
	}
	if _, hasBody := doc.Paths["/environments/{environment}/checks/{checkId}"]["delete"].(map[string]any)["requestBody"]; hasBody {
		t.Fatal("DELETE /checks/{checkId} must not declare a requestBody")
	}
	if _, ok := doc.Paths["/environments/{environment}/checks"]["post"].(map[string]any)["responses"].(map[string]any)[http.StatusText(http.StatusCreated)]; ok {
		t.Fatal("unexpected status key")
	}
}

func TestMonitorResponseSchemas(t *testing.T) {
	doc, _ := app.CollectOpenAPIWithSpecs()
	for _, tc := range []struct{ method, path, model string }{
		{"get", "/metrics/business", "BusinessMetricsReport"},
		{"get", "/overview", "EnvironmentOverview"},
		{"get", "/telemetry", "TelemetryReport"},
		{"get", "/incidents/{incident}", "IncidentDetail"},
		{"post", "/checks/{checkId}/run", "CheckRun"},
		{"get", "/check-runs", "CheckRunList"},
		{"get", "/check-runs/{runId}", "CheckRun"},
		{"get", "/check-metrics", "CheckMetricsReport"},
	} {
		path := "/environments/{environment}" + tc.path
		raw, err := json.Marshal(doc.Paths[path][tc.method])
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), "#/components/schemas/"+tc.model+`"`) {
			t.Errorf("%s %s 缺少 %s", tc.method, path, tc.model)
		}
	}
	props := func(model string) map[string]any {
		schema, _ := doc.Components.Schemas[model].(map[string]any)
		fields, _ := schema["properties"].(map[string]any)
		return fields
	}
	for model, fields := range map[string][]string{
		"TelemetryPoint":      {"hour", "calls", "clientErrors", "serverErrors", "averageMs", "maxMs"},
		"TelemetryRoute":      {"route", "calls", "clientErrors", "serverErrors", "averageMs", "maxMs"},
		"IncidentDetail":      {"incident", "history"},
		"EnvironmentOverview": {"total", "active", "online", "nodes", "configs", "artifacts", "days", "timezone", "business", "recentDeliveries"},
		"Day":                 {"day", "total", "done", "failed", "jobTotal", "jobDone", "jobFailed"},
		"CheckRun":            {"passRate", "passedItems", "totalItems", "results"},
	} {
		p := props(model)
		for _, k := range fields {
			if p[k] == nil {
				t.Errorf("%s 缺少 %s", model, k)
			}
		}
	}
	for _, name := range []string{"IncidentSummary", "IncidentActionView"} {
		id, _ := props(name)["id"].(map[string]any)
		if id["type"] != "integer" {
			t.Errorf("%s 的告警编号应为整数: %v", name, id)
		}
	}
}
