package site_test

import (
	"net/http"
	"testing"

	"hiops/internal/configcenter"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

// D-02: the planning form is prefilled from the configuration center's environment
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
		"sourcePath": "1.1.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &pv)
	// The declared secret type must be honored even without the separate flag.
	if _, err := h.DB.Exec(`UPDATE delivery_version_params SET param_type=' Secret ',sensitive=false
 WHERE version_id=$1 AND param_key='DB_PASSWORD'`, pv.ID); err != nil {
		t.Fatal(err)
	}
	testkit.ExecEnv(t, h.DB, h.EnvID,
		`INSERT INTO config_items(environment_id,id,key,value,service_name) VALUES
 ($1,'env-user','DB_USERNAME','env-user',''),
 ($1,'other','DB_USERNAME','other-user','other'),
 ($1,'port','SERVICE_PORT_BASE','19090',''),
 ($1,'pass','DB_PASSWORD','not-offered',''),
 ($1,'s-rate','ORDER_RATE_LIMIT','350','order-api'),
 ($1,'other-rate','ORDER_RATE_LIMIT','400','other-api'),
 ($1,'e-rate','ORDER_RATE_LIMIT','1','')`,
		`INSERT INTO config_items(environment_id,id,key,secret,sensitive) VALUES($1,'jdbc','DB_JDBC_URL','x',true)`,
		`INSERT INTO config_labels(environment_id,id,name) VALUES($1,'extra','自选')`,
		`INSERT INTO config_items(environment_id,id,key,value,label_id) VALUES($1,'tag','DB_USERNAME','wrong','extra')`)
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
	if s := got["environment||DB_USERNAME"]; s.Value != "env-user" {
		t.Fatalf("DB_USERNAME suggestion = %+v", s)
	}
	if s := got["environment||SERVICE_PORT_BASE"]; s.Value != "19090" {
		t.Fatalf("unexpected environment suggestion: %+v", s)
	}
	if s := got["service|order-api|ORDER_RATE_LIMIT"]; s.Value != "350" || s.ConfigSource != (site.ConfigSource{ID: "s-rate", Service: "order-api", Revision: 1}) {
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

	const rateKey = "service|order-api|ORDER_RATE_LIMIT"
	const portKey = "environment||SERVICE_PORT_BASE"
	change := func(query string) {
		t.Helper()
		if _, err := h.DB.Exec(query, h.EnvID); err != nil {
			t.Fatal(err)
		}
	}
	input := func(p site.ParamSuggestion) site.ParamValueInput {
		return site.ParamValueInput{Scope: p.Scope, Service: p.Service, Key: p.Key, ConfigSource: &p.ConfigSource}
	}
	save := func(status int, inputs ...site.ParamValueInput) site.SitePlanView {
		t.Helper()
		var out site.SitePlanView
		var dest any
		if status == http.StatusOK {
			dest = &out
		}
		h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", site.SavePlanRequest{Product: pv.Product, VersionID: pv.ID, Parameters: inputs}, status, dest)
		return out
	}
	port := input(got[portKey])
	// 已有手填值的工程收到旧页面的确认，整批不落库。
	save(http.StatusConflict, port, input(got["environment||DB_USERNAME"]))
	manual := port
	manual.Value = "3333"
	save(http.StatusUnprocessableEntity, manual)
	save(http.StatusConflict, site.ParamValueInput{Scope: "environment", Key: "DB_PASSWORD", ConfigSource: &site.ConfigSource{ID: "pass", Revision: 1}})
	for _, update := range []string{
		"value='invalid'", "value=''", "sensitive=true,secret='protected'",
	} {
		change("UPDATE config_items SET " + update + ",revision=revision+1 WHERE environment_id=$1 AND id='s-rate'")
		if _, ok := suggested()[rateKey]; ok {
			t.Fatal("a broken or protected service value fell back to the environment")
		}
	}
	change("DELETE FROM config_items WHERE environment_id=$1 AND id='s-rate'")
	fallback := suggested()[rateKey]
	if fallback.Value != "1" || fallback.Service != "order-api" || fallback.ConfigSource.ID != "e-rate" || fallback.ConfigSource.Service != "" {
		t.Fatal("environment value must be suggested for the service only when no service value is present")
	}
	change("INSERT INTO config_items(environment_id,id,key,service_name,value) VALUES($1,'new-rate','ORDER_RATE_LIMIT','order-api','750')")
	save(http.StatusConflict, port, input(fallback))
	rate := input(suggested()[rateKey])
	change("UPDATE config_items SET revision=revision+1 WHERE environment_id=$1 AND id='port'")
	save(http.StatusConflict, rate, port)
	fresh := suggested()
	if len(fresh) != 2 || fresh[portKey].ConfigSource.Revision != 2 {
		t.Fatal("partial save, or stale revision offered")
	}
	port = input(fresh[portKey])
	busy, err := h.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Rollback()
	if err = configcenter.LockChanges(t.Context(), busy, h.EnvID); err != nil {
		t.Fatal(err)
	}
	if _, err = busy.Exec("UPDATE config_items SET revision=revision+1 WHERE environment_id=$1 AND id='port'", h.EnvID); err != nil {
		t.Fatal(err)
	}
	save(http.StatusConflict, port, rate)
	if err = busy.Rollback(); err != nil {
		t.Fatal(err)
	}
	view := save(http.StatusOK, port, rate)
	if len(view.Suggestions) != 0 {
		t.Fatal("offered adopted values again")
	}
	change("UPDATE config_items SET value='30',revision=revision+1 WHERE environment_id=$1 AND id='new-rate'")
	h.API(http.MethodGet, path, nil, http.StatusOK, &view)
	values := map[string]string{}
	for _, p := range view.Parameters {
		values[p.Key] = p.Value
	}
	if values["ORDER_RATE_LIMIT"] != "750" || values["SERVICE_PORT_BASE"] != "19090" || values["DB_USERNAME"] != "site-user" {
		t.Fatal("adoption must save a copy and preserve manual values")
	}
}
