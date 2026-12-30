package upgrade_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/testkit/contracttest"
	"hiops/internal/upgrade"
)

func TestUpgradeOpenAPIContractsAndTitlesG01(t *testing.T) {
	raw, specs := app.CollectOpenAPIWithSpecs()
	doc := contracttest.New(t, raw, specs)
	localRoutes := httpx.NewRouteRegistry(nil)
	localMux := http.NewServeMux()
	(&upgrade.Service{}).RegisterV1Routes(localMux, localRoutes)
	bodylessRoutes := map[string]string{
		"POST /system/upgrades/actions/start":        "",
		"POST /system/upgrades/{id}/actions/confirm": "",
		"POST /system/upgrades/{id}/actions/cancel":  "",
		"POST /system/upgrades/{id}/actions/retry":   "",
	}

	doc.CheckRoutes(localRoutes.Specs(), bodylessRoutes, []string{
		"GET /system/upgrades",
		"GET /system/upgrades/{id}",
		"DELETE /system/upgrades/{id}",
	})
	for key := range bodylessRoutes {
		op := doc.Operation(key)
		if strings.HasSuffix(key, "/actions/start") || strings.HasSuffix(key, "/actions/retry") {
			params, _ := op["parameters"].([]map[string]any)
			responses, _ := op["responses"].(map[string]any)
			if !slices.ContainsFunc(params, func(p map[string]any) bool {
				return p["name"] == "If-Match" && p["in"] == "header" && p["required"] == true
			}) || responses["428"] == nil || responses["412"] == nil {
				t.Errorf("%s must pin the requested package", key)
			}
		}
	}
	// The same typed history item describes both the list and the detail.
	for _, field := range []struct {
		schema, key, ref string
		list             bool
	}{
		{"PlatformUpgradeStatus", "history", "PlatformUpgradeHistoryItem", true},
		{"PlatformUpgradeDetail", "info", "PlatformUpgradeHistoryItem", false},
		{"PlatformUpgradeDetail", "logs", "PlatformUpgradeEvent", true},
	} {
		model, _ := doc.Components.Schemas[field.schema].(map[string]any)
		props, _ := model["properties"].(map[string]any)
		node, _ := props[field.key].(map[string]any)
		if field.list {
			node, _ = node["items"].(map[string]any)
		}
		if node["$ref"] != "#/components/schemas/"+field.ref {
			t.Errorf("%s.%s ref=%v", field.schema, field.key, node["$ref"])
		}
	}
}
