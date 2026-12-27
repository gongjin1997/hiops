package upgrade_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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

	// 1. POST /system/upgrade-leftovers/{id}/resolve must pass ValidateDomainWriteContracts with optional body.
	const resolveRoute = "POST /system/upgrade-leftovers/{id}/resolve"
	matchResolve := func(s httpx.RouteSpec) bool {
		return s.Method+" "+s.Pattern == resolveRoute
	}
	if problems := openapi.ValidateDomainWriteContracts(specs, doc, matchResolve); len(problems) > 0 {
		t.Fatalf("upgrade write contract problems:\n%s", strings.Join(problems, "\n"))
	}

	resolveOp := doc.Paths["/system/upgrade-leftovers/{id}/resolve"]["post"].(map[string]any)
	resolveSummary, _ := resolveOp["summary"].(string)
	if !upgradeHasHan(resolveSummary) || resolveSummary == resolveRoute {
		t.Fatalf("%s missing Chinese summary, got %q", resolveRoute, resolveSummary)
	}
	rb := resolveOp["requestBody"].(map[string]any)
	if rb["required"] != false {
		t.Fatalf("%s requestBody.required = %v, want false (optional body)", resolveRoute, rb["required"])
	}
	ref := rb["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["$ref"]
	if ref != "#/components/schemas/UpgradeLeftoverResolveRequest" {
		t.Fatalf("%s schema ref = %v, want #/components/schemas/UpgradeLeftoverResolveRequest", resolveRoute, ref)
	}
	schema := doc.Components.Schemas["UpgradeLeftoverResolveRequest"].(map[string]any)
	props := schema["properties"].(map[string]any)
	noteProp := props["note"].(map[string]any)
	if title, _ := noteProp["title"].(string); !upgradeHasHan(title) {
		t.Fatalf("UpgradeLeftoverResolveRequest.note needs Chinese title, got %q", title)
	}
	if noteProp["maxLength"] != 1000 {
		t.Fatalf("UpgradeLeftoverResolveRequest.note maxLength = %v, want 1000", noteProp["maxLength"])
	}

	// 2. Bodyless platform upgrade action routes must keep Chinese summaries and must NOT fabricate Request structs.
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

	// 3. All remaining GET/DELETE upgrade routes must have Chinese summaries.
	for _, route := range []string{
		"GET /system/upgrade-leftovers",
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
	(upgrade.LeftoverAPI{
		Routes: localRoutes,
	}).RegisterRoutes(localMux)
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

func TestUpgradeLeftoverHandlerValidationG05(t *testing.T) {
	routes := httpx.NewRouteRegistry(nil)
	api := upgrade.LeftoverAPI{
		Routes: routes,
		Actor: func(http.ResponseWriter, *http.Request) (httpx.Actor, bool) {
			return httpx.Actor{ID: "u-synth-admin", Username: "synthadmin", Name: "合成管理员", IsAdmin: true}, true
		},
	}
	mux := http.NewServeMux()
	api.RegisterRoutes(mux)

	assertFieldErr := func(rec *httptest.ResponseRecorder, wantField string) {
		t.Helper()
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("HTTP status = %d, want 422; body=%s", rec.Code, rec.Body.String())
		}
		var env struct {
			Error struct {
				Code    string `json:"code"`
				Details struct {
					Fields []httpx.FieldError `json:"fields"`
				} `json:"details"`
			} `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
			t.Fatalf("unmarshal error: %v", err)
		}
		if env.Error.Code != httpx.ErrCodeValidationFailed {
			t.Fatalf("error.code = %q, want %q", env.Error.Code, httpx.ErrCodeValidationFailed)
		}
		fields := make([]string, 0, len(env.Error.Details.Fields))
		for _, f := range env.Error.Details.Fields {
			fields = append(fields, f.Field)
		}
		if !slices.Contains(fields, wantField) {
			t.Fatalf("details.fields = %v, want %q", fields, wantField)
		}
	}

	// 1. GET /system/upgrade-leftovers rejects invalid before and limit query params with G05 field errors.
	recBefore := httptest.NewRecorder()
	mux.ServeHTTP(recBefore, httptest.NewRequest(http.MethodGet, "/api/v1/system/upgrade-leftovers?before=-1", nil))
	assertFieldErr(recBefore, "before")

	recLimit := httptest.NewRecorder()
	mux.ServeHTTP(recLimit, httptest.NewRequest(http.MethodGet, "/api/v1/system/upgrade-leftovers?limit=999", nil))
	assertFieldErr(recLimit, "limit")

	// 2. POST /system/upgrade-leftovers/{id}/resolve rejects invalid JSON and >1000-character note with G05 field error.
	recBadJSON := httptest.NewRecorder()
	mux.ServeHTTP(recBadJSON, httptest.NewRequest(http.MethodPost, "/api/v1/system/upgrade-leftovers/12/resolve", bytes.NewBufferString(`{"note":`)))
	if recBadJSON.Code != http.StatusUnprocessableEntity {
		t.Fatalf("malformed JSON status = %d, want 422", recBadJSON.Code)
	}

	longNote := strings.Repeat("核", 1001)
	recLongNote := httptest.NewRecorder()
	mux.ServeHTTP(recLongNote, httptest.NewRequest(http.MethodPost, "/api/v1/system/upgrade-leftovers/12/resolve", bytes.NewBufferString(`{"note":"`+longNote+`"}`)))
	assertFieldErr(recLongNote, "note")
}
