package site_test

import (
	"encoding/json"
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

	// 4. A required parameter left out does not block saving the others; the plan lists it as missing.
	var saved site.SitePlanView
	h.API(http.MethodPut, url, map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": pv.ID,
		"parameters": []map[string]any{
			{"key": "DB_JDBC_URL", "scope": "environment", "value": "jdbc:postgresql://127.0.0.1:5432/demo"},
			{"key": "DB_USERNAME", "scope": "environment", "value": "hiops"},
		},
	}, http.StatusOK, &saved)
	if len(saved.ValidationErrors) != 1 || !strings.Contains(saved.ValidationErrors[0], "DB_PASSWORD") {
		t.Fatalf("expected DB_PASSWORD to be listed as missing, got %v", saved.ValidationErrors)
	}

	// 5. Hosts are chosen directly: a dynamic group never became hosts, so it is no longer accepted (D79).
	decodeG05Fields(t, h.DoRaw(http.MethodPut, url, map[string]any{
		"product":  sampleproduct.ProductCode,
		"bindings": []map[string]any{{"serviceName": "order-api", "hosts": []string{}, "dynamicGroupId": "dg-1", "replicas": 1}},
	}, nil), http.StatusBadRequest)
}
