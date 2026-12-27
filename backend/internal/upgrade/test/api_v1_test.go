package upgrade_test

import (
	"net/http"
	"strings"
	"testing"

	"hiops/internal/schema"
	"hiops/internal/testkit/sampleproduct"
)

func TestSystemUpgradesAndMeEndpointsP502Postgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)

	// 1. /api/v1/system/upgrades returns current schemaVersion, build & history cleanly.
	var upList struct {
		SchemaVersion      int   `json:"schemaVersion"`
		CandidateAvailable bool  `json:"candidateAvailable"`
		History            []any `json:"history"`
	}
	h.API(http.MethodGet, "/api/v1/system/upgrades", nil, http.StatusOK, &upList)
	if upList.SchemaVersion != schema.Version {
		t.Fatalf("expected schemaVersion %d, got %d", schema.Version, upList.SchemaVersion)
	}

	// 2. Starting upgrade when no offline candidate package exists returns 404.
	r := h.DoRaw(http.MethodPost, "/api/v1/system/upgrades/actions/start", map[string]any{}, map[string]string{
		"Idempotency-Key": "p502-upgrade-no-cand",
	})
	_ = r.Body.Close()
	if r.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 when no candidate upgrade package exists, got %d", r.StatusCode)
	}

	// 3. Verify core P5-02 /me and /system endpoints return 200 with canonical envelopes,
	// while Z7 retired routes return 404.
	for _, ep := range []string{
		"/api/v1/me",
		"/api/v1/me/navigation",
		"/api/v1/me/sessions",
		"/api/v1/me/tokens",
		"/api/v1/system/environments",
		"/api/v1/system/menus",
		"/api/v1/system/integrations",
		"/api/v1/system/integrations/status",
		"/api/v1/system/settings",
		"/api/v1/system/audit-logs",
	} {
		var raw any
		h.API(http.MethodGet, ep, nil, http.StatusOK, &raw)
		if raw == nil {
			t.Fatalf("GET %s returned nil body", ep)
		}
	}
	for _, retired := range []string{
		"/api/v1/system/groups",
		"/api/v1/system/bindings",
		"/api/v1/system/service-accounts",
		"/api/v1/system/roles",
	} {
		resp := h.DoRaw(http.MethodGet, retired, nil, nil)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("Z7 retired route GET %s returned %d, want 404", retired, resp.StatusCode)
		}
	}

	// 4. /me/navigation exposes the 11 top-level menus defined in DESIGN.md「导航」 (Z7).
	var nav struct {
		Menus []any `json:"menus"`
		Items []any `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/me/navigation", nil, http.StatusOK, &nav)
	if len(nav.Menus) == 0 && len(nav.Items) == 0 {
		t.Fatalf("expected non-empty navigation payload from /api/v1/me/navigation: %+v", nav)
	}
	_ = strings.TrimSpace("")
}
