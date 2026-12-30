package site_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/httpx"
	"hiops/internal/testkit/sampleproduct"
)

func decodeG05Fields(t *testing.T, resp *http.Response, wantStatus int) map[string]string {
	t.Helper()
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != wantStatus {
		t.Fatalf("status=%d want %d body=%s", resp.StatusCode, wantStatus, string(raw))
	}
	var env struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Details struct {
				Fields []httpx.FieldError `json:"fields"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("invalid error JSON: %v (%s)", err, string(raw))
	}
	if wantStatus == http.StatusUnprocessableEntity && env.Error.Code != httpx.ErrCodeValidationFailed {
		t.Fatalf("code=%q want %q body=%s", env.Error.Code, httpx.ErrCodeValidationFailed, string(raw))
	}
	out := make(map[string]string, len(env.Error.Details.Fields))
	for _, f := range env.Error.Details.Fields {
		out[f.Field] = f.Message
	}
	return out
}

func TestSitePlanG05FieldErrorsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	var pv version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &pv)
	url := "/api/v1/environments/" + h.EnvID + "/site/plan"

	// 1. Parallel structural business field errors: missing product, empty binding serviceName, empty parameter key.
	f1 := decodeG05Fields(t, h.DoRaw(http.MethodPut, url, map[string]any{
		"bindings":   []map[string]any{{"serviceName": "   ", "replicas": 1}},
		"parameters": []map[string]any{{"key": " ", "scope": "environment", "value": "v"}},
	}, nil), http.StatusUnprocessableEntity)
	for _, want := range []string{"product", "bindings[0].serviceName", "parameters[0].key"} {
		if f1[want] == "" {
			t.Fatalf("missing expected field %q in %+v", want, f1)
		}
	}

	// 2. Non-existent versionId maps directly to versionId field.
	f2 := decodeG05Fields(t, h.DoRaw(http.MethodPut, url, map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": "ver-does-not-exist",
	}, nil), http.StatusUnprocessableEntity)
	if f2["versionId"] == "" {
		t.Fatalf("expected versionId field error, got %+v", f2)
	}

	// 3. Submitted parameter type/required errors map to indexed parameters[i].value (matching ParamsPage fieldMap)
	//    and roll back transaction without persisting invalid values.
	f3 := decodeG05Fields(t, h.DoRaw(http.MethodPut, url, map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": pv.ID,
		"parameters": []map[string]any{
			{"key": "DB_JDBC_URL", "scope": "environment", "value": "http://not-postgres"},
			{"key": "DB_USERNAME", "scope": "environment", "value": "hiops"},
			{"key": "DB_PASSWORD", "scope": "environment", "value": "", "sensitive": true},
			{"key": "SERVICE_PORT_BASE", "scope": "environment", "value": "not-an-int"},
		},
	}, nil), http.StatusUnprocessableEntity)
	for _, want := range []string{"parameters[0].value", "parameters[2].value", "parameters[3].value"} {
		if f3[want] == "" {
			t.Fatalf("missing indexed parameter field %q in %+v", want, f3)
		}
	}

	// Save a single valid field. None of the previous batch may leak into this plan.
	var draft site.SitePlanView
	h.API(http.MethodPut, url, map[string]any{
		"versionId": pv.ID,
		"parameters": []map[string]any{
			{"key": "DB_USERNAME", "scope": "environment", "value": "operator"},
		},
	}, http.StatusOK, &draft)
	if len(draft.Parameters) != 1 || draft.Parameters[0].Value != "operator" || !strings.Contains(strings.Join(draft.ValidationErrors, " "), "DB_PASSWORD") {
		t.Fatalf("expected one saved field and a password reminder: %+v", draft)
	}

	var run site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": pv.ID}, http.StatusCreated, &run)
	for _, item := range run.Items {
		if item.Category == "params_valid" && item.Status == site.PrecheckFailed && !run.GateSatisfied && strings.Contains(item.Message, "DB_PASSWORD") {
			return
		}
	}
	t.Fatalf("incomplete plan must fail parameter precheck: %+v", run)
}

func TestSitePlanTypedValuesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	if _, err := h.DB.ExecContext(t.Context(), `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256) VALUES
 ('typed','app','1','one');
 INSERT INTO delivery_version_params(id,version_id,param_key,scope,service_name,param_type,required,default_value) VALUES
 ('i','typed','COUNT','environment','','int',true,'-1'),
 ('b','typed','ENABLED','environment','','bool',false,''),
 ('h','typed','PEERS','environment','','host_list',true,''),
 ('p','typed','PORT','environment','','port',true,''),
 ('d','typed','DATABASE','environment','','jdbc',true,'')`); err != nil {
		t.Fatal(err)
	}
	url := "/api/v1/environments/" + h.EnvID + "/site/plan"
	req := site.SavePlanRequest{VersionID: "typed", Parameters: []site.ParamValueInput{
		{Key: "PORT", Value: "70001"}, {Key: "COUNT", Value: "+43"}, {Key: "ENABLED", Value: "1"},
		{Key: "PEERS", Value: "db, db-2"}, {Key: "DATABASE", Value: "postgresql://"},
	}}
	fields := decodeG05Fields(t, h.DoRaw(http.MethodPut, url, req, nil), http.StatusUnprocessableEntity)
	if len(fields) != len(req.Parameters) {
		t.Errorf("incomplete validation: %v", fields)
	}
	for i, v := range []string{"65535", "", "false", "db,db-2", "postgresql://db/app"} {
		if field := fields[fmt.Sprintf("parameters[%d].value", i)]; !strings.Contains(field, req.Parameters[i].Key) {
			t.Errorf("wrong field %d: %s", i, field)
		}
		req.Parameters[i].Value = v
	}
	var plan site.SitePlanView
	h.API(http.MethodPut, url, req, http.StatusOK, &plan)
	if len(plan.ValidationErrors) != 0 || len(plan.Parameters) != len(req.Parameters) {
		t.Errorf("valid typed values or defaults rejected: %v", plan.ValidationErrors)
	}
}
