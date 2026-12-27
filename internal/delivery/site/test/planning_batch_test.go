package site_test

import (
	"context"
	"net/http"
	"testing"

	"hiops/internal/delivery/site"
	"hiops/internal/testkit/sampleproduct"
)

func TestSitePlanBatchInputPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx := t.Context()
	url := "/api/v1/environments/" + h.EnvID + "/site/plan"
	req := site.SavePlanRequest{
		Product: "local",
		Bindings: []site.ServiceBinding{
			{ServiceName: "api"},
			{ServiceName: " api "},
			{ServiceName: "worker", Product: "other"},
			{ServiceName: "web", EnvID: "not-this-environment"},
		},
		Parameters: []site.ParamValueInput{
			{Key: "BASE", Value: "initial"},
			{Key: " BASE ", Scope: "environment", Value: "ambiguous"},
			{Key: "BASE", Scope: "service", Service: "api", Value: "A"},
			{Key: " BASE ", Scope: "service", Service: " api ", Value: "B"},
			{Key: "SCOPE", Scope: "sevice"},
			{Key: "MISSING", Scope: "service", Service: " "},
			{Key: "IGNORED", Scope: "environment", Service: "api"},
			{Key: "CLASH", Scope: "service", Service: "left|right"},
			{Key: "left|right", Scope: "service", Service: "api"},
			{Key: "BAD_TEXT", Value: "a\x00z"},
		},
	}
	fields := decodeG05Fields(t, h.DoRaw(http.MethodPut, url, req, nil), http.StatusUnprocessableEntity)
	want := []string{"bindings[1].serviceName", "bindings[2].product", "bindings[3].envId",
		"parameters[1].key", "parameters[3].key", "parameters[4].scope", "parameters[5].service",
		"parameters[6].service", "parameters[7].service", "parameters[8].key", "parameters[9].value"}
	if len(fields) != len(want) {
		t.Errorf("expected %d errors, got %d", len(want), len(fields))
	}
	for _, name := range want {
		if fields[name] == "" {
			t.Errorf("missing field %s", name)
		}
	}
	var n int
	if err := h.DB.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM delivery_site_service_bindings WHERE env_id=$1 AND product='local')+
 (SELECT count(*) FROM delivery_site_param_values WHERE env_id=$1 AND product='local')+
 (SELECT count(*) FROM delivery_param_history WHERE env_id=$1 AND (description='local' OR scope='local'))+
 (SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND resource_id='local' AND action='site.plan.save')`, h.EnvID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("invalid batch left %d rows: %v", n, err)
	}
}

func TestSitePlanBatchScopePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx := t.Context()
	svc := *h.Server.SiteService()
	var callbacks int
	svc.OnSitePlanSaved = func(_ context.Context, env, product, _ string, bindings []site.ServiceBinding, _ string) {
		callbacks++
		if env != h.EnvID || product != "local" || len(bindings) != 1 || bindings[0].ServiceName != "api" || bindings[0].Replicas != 2 || bindings[0].TargetEnvironment != "staging" {
			t.Error("callback must use the saved service identity, target and replica count")
		}
	}
	req := site.SavePlanRequest{
		Product:  " local ",
		Bindings: []site.ServiceBinding{{ServiceName: " api ", Hosts: []string{"a", "b"}}},
		Parameters: []site.ParamValueInput{
			{Key: " PORT ", Value: "global"},
			{Key: "PORT", Scope: " service ", Service: " api ", Value: "local-1"},
			{Key: "PORT", Scope: "service", Service: "worker", Value: "local-2"},
		},
	}
	view, err := svc.SaveSitePlan(ctx, h.EnvID, req, "op", "operator", "user")
	if err != nil {
		t.Fatal(err)
	}
	if req.Bindings[0].ServiceName != " api " || req.Bindings[0].Replicas != 0 || req.Parameters[0].Key != " PORT " || req.Parameters[1].Scope != " service " {
		t.Fatal("save mutated input")
	}
	if callbacks != 1 || len(view.Bindings) != 1 || view.Bindings[0].ServiceName != "api" || view.Bindings[0].Replicas != 2 {
		t.Fatalf("callbacks=%d bindings=%d", callbacks, len(view.Bindings))
	}
	values, err := svc.LoadPlainParamValues(ctx, h.EnvID, "local")
	if err != nil || values["environment||PORT"] != "global" || values["service|api|PORT"] != "local-1" || values["service|worker|PORT"] != "local-2" {
		t.Errorf("same name in different scopes must remain independent: %v", err)
	}
}
