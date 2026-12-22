package site_test

import (
	"net/http"
	"strings"
	"testing"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/testkit/sampleproduct"
)

// The parameters page saves one value at a time. A save is checked on what it
// submits; what is still missing is listed and keeps the precheck from passing.
// Blank values run on the version's default, and a blank secret stays as it was.
func TestParametersSavedOneAtATimePostgres(t *testing.T) {
	ctx := t.Context()
	h := sampleproduct.NewClusterHarness(t, 0)
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.1.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	var pv version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath": "1.1.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &pv)
	url := "/api/v1/environments/" + h.EnvID + "/site/plan"
	param := func(key, value string) map[string]any {
		return map[string]any{"product": sampleproduct.ProductCode, "versionId": pv.ID,
			"parameters": []map[string]any{{"key": key, "scope": "environment", "value": value}}}
	}
	save := func(body map[string]any, missing ...string) {
		t.Helper()
		var view site.SitePlanView
		h.API(http.MethodPut, url, body, http.StatusOK, &view)
		if len(view.ValidationErrors) != len(missing) {
			t.Fatalf("still missing %q, want %q", view.ValidationErrors, missing)
		}
		for i, want := range missing {
			if view.ValidationErrors[i] != "缺少必填参数 "+want+"（环境参数）" {
				t.Fatalf("still missing %q, want %q", view.ValidationErrors, missing)
			}
		}
	}
	refuse := func(body map[string]any) {
		t.Helper()
		if f := decodeG05Fields(t, h.DoRaw(http.MethodPut, url, body, nil), http.StatusUnprocessableEntity); f["parameters[0].value"] == "" {
			t.Fatalf("expected an error on the submitted value, got %v", f)
		}
	}
	effective := func() map[string]string {
		t.Helper()
		vals, _, err := h.Server.SiteService().LoadPlainParamValues(ctx, h.EnvID, sampleproduct.ProductCode, site.OneVersion(pv.ID))
		if err != nil {
			t.Fatal(err)
		}
		return vals
	}

	save(map[string]any{"product": sampleproduct.ProductCode, "versionId": pv.ID,
		"bindings": []map[string]any{{"serviceName": "order-api", "hosts": []string{"node-a"}}}}, "DB_JDBC_URL", "DB_PASSWORD")
	refuse(param("DB_JDBC_URL", "http://not-postgres"))
	refuse(param("DB_JDBC_URL", ""))
	refuse(param("DB_PASSWORD", ""))
	save(param("DB_JDBC_URL", "jdbc:postgresql://127.0.0.1:5432/app"), "DB_PASSWORD")
	var pre site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": pv.ID}, http.StatusCreated, &pre)
	if pre.GateSatisfied {
		t.Fatal("the precheck passed without the required DB_PASSWORD")
	}
	save(param("DB_PASSWORD", "first-secret"))
	save(param("DB_PASSWORD", ""))
	save(param("SERVICE_PORT_BASE", "19090"))
	got := effective()
	for key, want := range map[string]string{
		"environment||DB_PASSWORD":           "first-secret",
		"environment||SERVICE_PORT_BASE":     "19090",
		"environment||DB_USERNAME":           "hiops",
		"service|order-api|ORDER_RATE_LIMIT": "200",
	} {
		if got[key] != want {
			t.Fatalf("%s runs with %q, want %q", key, got[key], want)
		}
	}
	save(param("SERVICE_PORT_BASE", ""))
	if v := effective()["environment||SERVICE_PORT_BASE"]; v != "18080" {
		t.Fatalf("a cleared value runs with %q, want the default 18080", v)
	}
	refuse(param("DB_JDBC_URL", " "))
	if v := effective()["environment||DB_JDBC_URL"]; !strings.HasSuffix(v, "/app") {
		t.Fatalf("a refused save changed the stored value to %q", v)
	}
	var secretHistory int
	if err := h.DB.QueryRow(`SELECT count(*) FROM delivery_param_history WHERE env_id=$1 AND param_key='DB_PASSWORD'`, h.EnvID).Scan(&secretHistory); err != nil || secretHistory != 1 {
		t.Fatalf("a blank secret must not be recorded as a change: %d entries, err=%v", secretHistory, err)
	}
}

// The precheck connects with the values execution will use, defaults included.
func TestPrecheckConnectsWithParameterDefaultsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	h.AllowLocalOutbound()
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	var pv version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &pv)
	// Stand in for a version that ships these defaults; nothing is saved for the site.
	jdbcURL, user, password, _ := h.PGTargetSchema()
	for key, value := range map[string]string{"DB_JDBC_URL": jdbcURL, "DB_USERNAME": user, "DB_PASSWORD": password} {
		if _, err := h.DB.Exec(`UPDATE delivery_version_params SET default_value=$3 WHERE version_id=$1 AND param_key=$2`, pv.ID, key, value); err != nil {
			t.Fatal(err)
		}
	}
	var pre site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": pv.ID}, http.StatusCreated, &pre)
	for _, it := range pre.Items {
		if it.Category == "connectivity_db" && it.Status == site.PrecheckPassed {
			return
		}
	}
	t.Fatalf("the precheck did not connect with the defaults: %+v", pre.Items)
}
