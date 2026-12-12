package approval_test

import (
	"net/http"
	"testing"

	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/testkit/sampleproduct"
)

// TestApprovalCenterPlanSummaryDigestAndImmutabilityP513Postgres verifies Z7:
// all approval-center, approval-policy, approval-channel, binding, and change-write
// routes are retired (404), while read-only GET /changes stays available and delivery
// plans generate and execute directly without any approval envelope.
func TestApprovalCenterPlanSummaryDigestAndImmutabilityP513Postgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	h.AllowLocalOutbound()
	envID := h.EnvID

	// Build & import sample-erp 1.0.0 and generate a real Track-2 delivery plan.
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	var v100 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &v100)

	jdbcURL, pgUser, pgPass, _ := h.PGTargetSchema()
	h.API(http.MethodPut, "/api/v1/environments/"+envID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": v100.ID,
		"bindings": []map[string]any{
			{"serviceName": "cfg-core", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name}, "replicas": 1},
		},
		"parameters": []map[string]any{
			{"key": "DB_JDBC_URL", "scope": "environment", "value": jdbcURL},
			{"key": "DB_USERNAME", "scope": "environment", "value": pgUser},
			{"key": "DB_PASSWORD", "scope": "environment", "value": pgPass, "sensitive": true},
		},
	}, http.StatusOK, nil)

	var proj workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+envID+"/delivery/projects", map[string]any{
		"name":             "免审批交付计划验证",
		"product":          sampleproduct.ProductCode,
		"scenario":         workflow.ScenarioDeploy,
		"targetVersionId":  v100.ID,
		"selectedServices": []string{"cfg-core"},
	}, http.StatusCreated, &proj)

	var plan workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+envID+"/delivery/projects/"+proj.ID+"/plan", map[string]any{}, http.StatusOK, &plan)
	if plan.PlanDigest == "" {
		t.Fatal("expected non-empty plan digest")
	}

	// Z7: retired approval, binding, and change-write endpoints return 404.
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/api/v1/environments/" + envID + "/approvals", nil},
		{http.MethodGet, "/api/v1/environments/" + envID + "/approvals/summary", nil},
		{http.MethodGet, "/api/v1/environments/" + envID + "/approval-policies", nil},
		{http.MethodGet, "/api/v1/environments/" + envID + "/approval-channels", nil},
		{http.MethodPost, "/api/v1/system/bindings", map[string]any{"subjectType": "user"}},
		{http.MethodPost, "/api/v1/environments/" + envID + "/changes", map[string]any{"name": "retired"}},
		{http.MethodPatch, "/api/v1/environments/" + envID + "/changes/chg-1", map[string]any{}},
		{http.MethodPost, "/api/v1/environments/" + envID + "/changes/chg-1/actions", map[string]any{}},
	} {
		resp := h.DoRaw(tc.method, tc.path, tc.body, nil)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("Z7 retired route %s %s returned %d, want 404", tc.method, tc.path, resp.StatusCode)
		}
	}

	// Read-only GET /changes remains available.
	var changes []any
	h.API(http.MethodGet, "/api/v1/environments/"+envID+"/changes", nil, http.StatusOK, &changes)
}
