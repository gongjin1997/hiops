package observe_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"hiops/internal/app"
	"hiops/internal/observe"
	"hiops/internal/testkit/contracttest"
)

func TestObserveDomainG01ContractsAndTitlesOffline(t *testing.T) {
	raw, specs := app.CollectOpenAPIWithSpecs()
	doc := contracttest.New(t, raw, specs)

	if _, dup := doc.Components.Schemas["ObserveObserveCheckRunRequest"]; dup {
		t.Fatal("unexpected duplicate ObserveObserveCheckRunRequest schema")
	}

	doc.Operation("GET /environments/{environment}/overview/attention")
	doc.Operation("GET /environments/{environment}/overview")
	doc.Operation("GET /environments/{environment}/metrics/business")
	doc.Operation("GET /system/metrics/business")
	doc.Operation("GET /environments/{environment}/telemetry")
	doc.Operation("GET /environments/{environment}/incidents")
	doc.Operation("GET /environments/{environment}/incidents/{incident}")
	doc.Operation("POST /environments/{environment}/incidents/{incident}/actions")
	doc.Validate("POST /environments/{environment}/incidents/{incident}/actions")
	doc.Operation("GET /environments/{environment}/checks")
	doc.Operation("POST /environments/{environment}/checks")
	doc.Validate("POST /environments/{environment}/checks")
	doc.Operation("PUT /environments/{environment}/checks/{checkId}")
	doc.Validate("PUT /environments/{environment}/checks/{checkId}")
	doc.Operation("DELETE /environments/{environment}/checks/{checkId}")
	props := doc.Request("POST /environments/{environment}/checks/{checkId}/run", "ObserveCheckRunRequest", false)
	doc.Operation("GET /environments/{environment}/check-runs")
	doc.Operation("GET /environments/{environment}/check-runs/{runId}")
	doc.Operation("GET /environments/{environment}/check-metrics")
	targetProp, ok := props["targetHosts"].(map[string]any)
	if !ok {
		t.Fatal("ObserveCheckRunRequest missing targetHosts property")
	}
	if title, _ := targetProp["title"].(string); !contracttest.HasHan(title) {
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
		"EnvironmentOverview": overviewKeys,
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
