package site_test

import (
	"net/http"
	"testing"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/testkit/sampleproduct"
)

// D-02: the planning form is prefilled from the parameter page's environment
// and service tabs for planned parameters without a saved value. Sensitive
// definitions and protected values are never offered, and nothing is saved
// until the plan itself is saved.
func TestSitePlanSuggestsEnvironmentParamsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.1.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	var pv version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath": "1.1.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &pv)
	// The declared secret type must be honored even without the separate flag.
	if _, err := h.DB.Exec(`UPDATE delivery_version_params SET param_type=' Secret ',sensitive=false
 WHERE version_id=$1 AND param_key='DB_PASSWORD'`, pv.ID); err != nil {
		t.Fatal(err)
	}
	app := h.EnvID
	for _, row := range []struct {
		id, key, value, kind, appid, mapping string
		sensitive                            bool
	}{
		{"g-user", "DB_USERNAME", "env-user", "global", "ALL", "", false},
		{"g-user-foreign", "DB_USERNAME", "other-user", "global", sampleproduct.ProductCode, "", false},
		{"g-port-all", "SERVICE_PORT_BASE", "1", "global", "ALL", "", false},
		{"g-port-app", "SERVICE_PORT_BASE", "19090", "global", app, "", false},
		{"g-pass", "DB_PASSWORD", "not-offered", "global", app, "", false},
		{"g-jdbc-all", "DB_JDBC_URL", "shadowed", "global", "ALL", "", false},
		{"g-jdbc", "DB_JDBC_URL", "c2VjcmV0", "global", app, "", true},
		{"s-rate", "ORDER_RATE_LIMIT", "350", "service", app, "order-api", false},
	} {
		if _, err := h.EnvDB().Exec(`INSERT INTO delivery_parameters(id,key_name,key_value,parameter_type,appid,mapping,sensitive)
 VALUES($1,$2,$3,$4,$5,$6,$7)`, row.id, row.key, row.value, row.kind, row.appid, row.mapping, row.sensitive); err != nil {
			t.Fatal(err)
		}
	}
	path := "/api/v1/environments/" + h.EnvID + "/site/plan?product=" + sampleproduct.ProductCode + "&versionId=" + pv.ID
	suggested := func() map[string]site.ParamSuggestion {
		t.Helper()
		var view site.SitePlanView
		h.API(http.MethodGet, path, nil, http.StatusOK, &view)
		out := map[string]site.ParamSuggestion{}
		for _, s := range view.Suggestions {
			out[s.Scope+"|"+s.Service+"|"+s.Key] = s
		}
		return out
	}
	got := suggested()
	if s := got["environment||DB_USERNAME"]; s.Value != "env-user" || s.Source != "environment" {
		t.Fatalf("DB_USERNAME suggestion = %+v", s)
	}
	if s := got["environment||SERVICE_PORT_BASE"]; s.Value != "19090" {
		t.Fatalf("the environment's own value should win over ALL: %+v", s)
	}
	if s := got["service|order-api|ORDER_RATE_LIMIT"]; s.Value != "350" || s.Source != "service" {
		t.Fatalf("service suggestion = %+v", s)
	}
	for _, k := range []string{"environment||DB_PASSWORD", "environment||DB_JDBC_URL"} {
		if _, ok := got[k]; ok {
			t.Fatalf("%s must not be suggested: %+v", k, got)
		}
	}
	var saved int
	if err := h.DB.QueryRow(`SELECT count(*) FROM delivery_site_param_values WHERE environment_id=$1`, h.EnvID).Scan(&saved); err != nil || saved != 0 {
		t.Fatalf("reading the plan saved %d values: %v", saved, err)
	}
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": sampleproduct.ProductCode, "versionId": pv.ID,
		"parameters": []map[string]any{
			{"key": "DB_USERNAME", "scope": "environment", "value": "site-user"},
			{"key": "DB_JDBC_URL", "scope": "environment", "value": "jdbc:postgresql://127.0.0.1:5432/app"},
			{"key": "DB_PASSWORD", "scope": "environment", "value": "site-pass", "sensitive": true},
		},
	}, http.StatusOK, nil)
	if _, ok := suggested()["environment||DB_USERNAME"]; ok {
		t.Fatal("a saved value should no longer get a suggestion")
	}
}
