package upgrade_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"unicode"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/upgrade"
)

func upgradeHasHan(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return unicode.Is(unicode.Han, r) })
}

func TestUpgradeOpenAPIContractsAndTitlesG01(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()

	if typos := openapi.CheckISS24Typos(doc); len(typos) > 0 {
		t.Fatalf("CheckISS24Typos found unexpected hits: %v", typos)
	}

	// 1. Bodyless platform upgrade action routes must keep Chinese summaries and must NOT fabricate Request structs.
	bodylessRoutes := map[string]bool{
		"POST /system/upgrades/actions/start":        true,
		"POST /system/upgrades/{id}/actions/confirm": true,
		"POST /system/upgrades/{id}/actions/cancel":  true,
		"POST /system/upgrades/{id}/actions/retry":   true,
	}
	seenBodyless := 0
	for _, s := range specs {
		key := s.Method + " " + s.Pattern
		if !bodylessRoutes[key] {
			continue
		}
		seenBodyless++
		if s.Request != nil {
			t.Fatalf("bodyless route %s must not fabricate RouteSpec.Request, got %T", key, s.Request)
		}
		op := doc.Paths[s.Pattern][strings.ToLower(s.Method)].(map[string]any)
		if strings.HasSuffix(s.Pattern, "/actions/start") || strings.HasSuffix(s.Pattern, "/actions/retry") {
			params, _ := op["parameters"].([]map[string]any)
			responses, _ := op["responses"].(map[string]any)
			if !slices.ContainsFunc(params, func(p map[string]any) bool {
				return p["name"] == "If-Match" && p["in"] == "header" && p["required"] == true
			}) || responses["428"] == nil || responses["412"] == nil {
				t.Errorf("%s must pin the requested package", key)
			}
		}
		summary, _ := op["summary"].(string)
		if !upgradeHasHan(summary) || summary == key {
			t.Fatalf("bodyless route %s missing Chinese summary, got %q", key, summary)
		}
	}
	if seenBodyless != len(bodylessRoutes) {
		t.Fatalf("matched %d bodyless upgrade routes, want %d", seenBodyless, len(bodylessRoutes))
	}

	// 2. All remaining GET/DELETE upgrade routes must have Chinese summaries.
	for _, route := range []string{
		"GET /system/upgrades",
		"GET /system/upgrades/{id}",
		"DELETE /system/upgrades/{id}",
	} {
		method, pattern, _ := strings.Cut(route, " ")
		op := doc.Paths[pattern][strings.ToLower(method)].(map[string]any)
		summary, _ := op["summary"].(string)
		if !upgradeHasHan(summary) || summary == route {
			t.Fatalf("route %s missing Chinese summary, got %q", route, summary)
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

	// 4. Exhaustively verify EVERY route registered by upgrade.Service and upgrade.LeftoverAPI.
	localRoutes := httpx.NewRouteRegistry(nil)
	localMux := http.NewServeMux()
	(&upgrade.Service{}).RegisterV1Routes(localMux, localRoutes)
	localKeys := map[string]bool{}
	for _, ls := range localRoutes.Specs() {
		key := ls.Method + " " + ls.Pattern
		localKeys[key] = true
		op, ok := doc.Paths[ls.Pattern][strings.ToLower(ls.Method)].(map[string]any)
		if !ok {
			t.Fatalf("upgrade route %s missing from OpenAPI doc", key)
		}
		summary, _ := op["summary"].(string)
		if !upgradeHasHan(summary) || summary == key {
			t.Fatalf("upgrade route %s missing Chinese summary, got %q", key, summary)
		}
	}
	matchAllUpgradeJSON := func(s httpx.RouteSpec) bool {
		key := s.Method + " " + s.Pattern
		return localKeys[key] && !bodylessRoutes[key]
	}
	if problems := openapi.ValidateDomainWriteContracts(specs, doc, matchAllUpgradeJSON); len(problems) > 0 {
		t.Fatalf("exhaustive upgrade write contract problems:\n%s", strings.Join(problems, "\n"))
	}
}
