package version_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"hiops/internal/app"
	"hiops/internal/delivery/version"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/testkit/sampleproduct"
)

func findOpenAPIParam(t *testing.T, op map[string]any, name, in string) map[string]any {
	t.Helper()
	raw, ok := op["parameters"]
	if !ok {
		t.Fatalf("operation missing parameters list (looking for %s in=%s)", name, in)
	}
	var params []map[string]any
	switch typed := raw.(type) {
	case []map[string]any:
		params = typed
	case []any:
		for _, item := range typed {
			if m, ok := item.(map[string]any); ok {
				params = append(params, m)
			}
		}
	default:
		t.Fatalf("unexpected parameters type %T", raw)
	}
	for _, p := range params {
		if p["name"] == name && p["in"] == in {
			return p
		}
	}
	t.Fatalf("parameter name=%q in=%q not found in %+v", name, in, params)
	return nil
}

func asJSONNumber(t *testing.T, v any) int {
	t.Helper()
	switch n := v.(type) {
	case int:
		return n
	case float64:
		return int(n)
	default:
		t.Fatalf("expected numeric value, got %T (%v)", v, v)
		return 0
	}
}

func assertN07ProductVersionOpenAPI(t *testing.T, doc openapi.Document) {
	t.Helper()

	assertImport201 := func(path string) {
		t.Helper()
		op, ok := doc.Paths[path]["post"].(map[string]any)
		if !ok {
			t.Fatalf("missing POST %s in OpenAPI", path)
		}
		resps, _ := op["responses"].(map[string]any)
		if _, has200 := resps["200"]; has200 {
			t.Errorf("POST %s: must declare 201 rather than 200, got responses keys containing 200", path)
		}
		resp201, ok := resps["201"].(map[string]any)
		if !ok {
			t.Errorf("POST %s: missing 201 response declaration", path)
			return
		}
		content, _ := resp201["content"].(map[string]any)
		appJSON, _ := content["application/json"].(map[string]any)
		schema, _ := appJSON["schema"].(map[string]any)
		ref, _ := schema["$ref"].(string)
		if ref != "#/components/schemas/VersionProductVersion" {
			t.Errorf("POST %s: expected full version response on 201, got %+v", path, schema)
		}
		findOpenAPIParam(t, op, httpx.IdempotencyKeyHeader, "header")
	}

	assertImport201("/system/product-versions/import")
	assertImport201("/environments/{project}/product-versions/import-v1")

	var detail any = doc.Paths["/system/product-versions/{id}"]["get"]
	for _, key := range []string{"responses", "200", "content", "application/json", "schema", "$ref"} {
		m, _ := detail.(map[string]any)
		detail = m[key]
	}
	if detail != "#/components/schemas/VersionProductVersion" {
		t.Fatalf("unexpected version detail response schema: %v", detail)
	}
	var param struct {
		Properties map[string]struct {
			Type string `json:"type"`
		} `json:"properties"`
	}
	raw, err := json.Marshal(doc.Components.Schemas["ParamDefinition"])
	if err != nil || json.Unmarshal(raw, &param) != nil || param.Properties["hasDefault"].Type != "boolean" {
		t.Fatal("missing hasDefault flag for protected parameters")
	}

	assertListQueryParams := func(path string) {
		t.Helper()
		op, ok := doc.Paths[path]["get"].(map[string]any)
		if !ok {
			t.Fatalf("missing GET %s in OpenAPI", path)
		}
		prod := findOpenAPIParam(t, op, "product", "query")
		if req, _ := prod["required"].(bool); req {
			t.Errorf("GET %s: query param product must be optional", path)
		}
		if sch, _ := prod["schema"].(map[string]any); sch["type"] != "string" {
			t.Errorf("GET %s: query param product schema.type = %v, want string", path, sch["type"])
		}
		lim := findOpenAPIParam(t, op, "limit", "query")
		if req, _ := lim["required"].(bool); req {
			t.Errorf("GET %s: query param limit must be optional", path)
		}
		limSchema, _ := lim["schema"].(map[string]any)
		if limSchema["type"] != "integer" {
			t.Errorf("GET %s: query param limit schema.type = %v, want integer", path, limSchema["type"])
		}
		if got := asJSONNumber(t, limSchema["minimum"]); got != 1 {
			t.Errorf("GET %s: query param limit minimum = %d, want 1", path, got)
		}
		if got := asJSONNumber(t, limSchema["maximum"]); got != 200 {
			t.Errorf("GET %s: query param limit maximum = %d, want 200", path, got)
		}
		if got := asJSONNumber(t, limSchema["default"]); got != 50 {
			t.Errorf("GET %s: query param limit default = %d, want 50", path, got)
		}
	}

	assertListQueryParams("/system/product-versions")
	assertListQueryParams("/environments/{project}/product-versions")

	diffOp, ok := doc.Paths["/system/product-versions/diff"]["get"].(map[string]any)
	if !ok {
		t.Fatalf("missing GET /system/product-versions/diff in OpenAPI")
	}
	for _, name := range []string{"from", "to"} {
		p := findOpenAPIParam(t, diffOp, name, "query")
		if req, _ := p["required"].(bool); !req {
			t.Errorf("GET /system/product-versions/diff: query param %s must be required", name)
		}
		if sch, _ := p["schema"].(map[string]any); sch["type"] != "string" {
			t.Errorf("GET /system/product-versions/diff: query param %s schema.type = %v, want string", name, sch["type"])
		}
	}
	diffResps, _ := diffOp["responses"].(map[string]any)
	diff200, _ := diffResps["200"].(map[string]any)
	diffContent, _ := diff200["content"].(map[string]any)
	diffJSON, _ := diffContent["application/json"].(map[string]any)
	diffSchema, _ := diffJSON["schema"].(map[string]any)
	if diffSchema["$ref"] != "#/components/schemas/VersionDiff" {
		t.Errorf("GET /system/product-versions/diff: 200 schema = %+v, want $ref VersionDiff", diffSchema)
	}
}

// TestN07ProductVersionOpenAPIOfflineContract verifies offline OpenAPI declarations for
// platform V2 / environment V1 product version imports (201), list filters (product/limit),
// version diff query parameters (from/to), and TypeScript schema sync.
func TestN07ProductVersionOpenAPIOfflineContract(t *testing.T) {
	doc := app.CollectOpenAPIDocument()
	assertN07ProductVersionOpenAPI(t, doc)

	if typos := openapi.CheckISS24Typos(doc); len(typos) > 0 {
		t.Fatalf("ISS-24 typos found: %v", typos)
	}
	wantTS := openapi.GenerateTypeScript(doc)
	tsPath := filepath.Join("..", "..", "..", "..", "web", "src", "api", "schema.d.ts")
	gotBytes, err := os.ReadFile(tsPath)
	if err != nil {
		t.Fatalf("read %s: %v", tsPath, err)
	}
	if string(gotBytes) != wantTS {
		t.Fatalf("%s is out of date with offline OpenAPI; run: go run ./tools/genapitypes", tsPath)
	}
}

// TestN07ProductVersionImport201ReplayQueryAndRuntimeOpenAPIPostgres verifies N07 end-to-end
// against PostgreSQL 16:
//   - runtime /api/v1/openapi.json matches offline CollectOpenAPIDocument() byte-for-byte and
//     contains the calibrated 201 import responses and list/diff query parameters;
//   - platform V2 import and environment V1 import both keep actual 201 Created responses,
//     replay 201 with Idempotency-Replayed: true on duplicate key+body, and return 409 on
//     same key with different body without duplicating rows;
//   - list endpoints honor product and limit filters, and diff validates required from/to params.
func TestN07ProductVersionImport201ReplayQueryAndRuntimeOpenAPIPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)

	// 1. Runtime OpenAPI vs offline OpenAPI consistency + N07 contract assertions.
	var runtimeDoc openapi.Document
	h.API(http.MethodGet, "/api/v1/openapi.json", nil, http.StatusOK, &runtimeDoc)
	assertN07ProductVersionOpenAPI(t, runtimeDoc)

	offlineBytes, err := json.Marshal(app.CollectOpenAPIDocument())
	if err != nil {
		t.Fatal(err)
	}
	var offlineNormalized openapi.Document
	if err := json.Unmarshal(offlineBytes, &offlineNormalized); err != nil {
		t.Fatal(err)
	}
	runtimeBytes, err := json.Marshal(runtimeDoc)
	if err != nil {
		t.Fatal(err)
	}
	wantBytes, err := json.Marshal(offlineNormalized)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(runtimeBytes, wantBytes) {
		t.Fatal("runtime /api/v1/openapi.json differs from offline CollectOpenAPIDocument()")
	}

	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.1.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}

	doImport := func(path string, body map[string]any, idemKey string) (int, string, []byte) {
		t.Helper()
		headers := map[string]string{}
		if idemKey != "" {
			headers[httpx.IdempotencyKeyHeader] = idemKey
		}
		resp := h.DoRaw(http.MethodPost, path, body, headers)
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, resp.Header.Get(httpx.IdempotencyReplayedHeader), raw
	}

	// 2. Platform V2 import: 201 -> 201 replay -> 409 conflict -> 201 replay.
	v2Path := "/api/v1/system/product-versions/import"
	v2Req100 := map[string]any{"manifestRelPath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json"}
	v2Req110 := map[string]any{"manifestRelPath": "1.1.0/" + sampleproduct.ProductCode + "/manifest-v2.json"}

	code, replayed, body1 := doImport(v2Path, v2Req100, "n07-v2-import-100")
	if code != http.StatusCreated || replayed != "" {
		t.Fatalf("V2 first import: status=%d replayed=%q body=%s", code, replayed, body1)
	}
	var v100 version.ProductVersion
	if err := json.Unmarshal(body1, &v100); err != nil || v100.ID == "" || v100.Scope != version.ScopePlatform || v100.FormatVersion != 2 {
		t.Fatalf("unexpected V2 imported version: err=%v pv=%+v", err, v100)
	}

	code, replayed, body2 := doImport(v2Path, v2Req100, "n07-v2-import-100")
	if code != http.StatusCreated || replayed != "true" || !bytes.Equal(body1, body2) {
		t.Fatalf("V2 replay import: status=%d replayed=%q bodyMatch=%t body=%s", code, replayed, bytes.Equal(body1, body2), body2)
	}

	code, replayed, conflictBody := doImport(v2Path, v2Req110, "n07-v2-import-100")
	if code != http.StatusConflict || replayed != "" {
		t.Fatalf("V2 conflict import: status=%d replayed=%q body=%s", code, replayed, conflictBody)
	}

	code, replayed, body3 := doImport(v2Path, v2Req100, "n07-v2-import-100")
	if code != http.StatusCreated || replayed != "true" || !bytes.Equal(body1, body3) {
		t.Fatalf("V2 replay after conflict: status=%d replayed=%q bodyMatch=%t", code, replayed, bytes.Equal(body1, body3))
	}

	var v110 version.ProductVersion
	h.API(http.MethodPost, v2Path, v2Req110, http.StatusCreated, &v110)
	if v110.ID == "" || v110.Version != "1.1.0" {
		t.Fatalf("unexpected V2 1.1.0 version: %+v", v110)
	}

	var platformCount int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_product_versions WHERE scope=$1`, version.ScopePlatform).Scan(&platformCount); err != nil || platformCount != 2 {
		t.Fatalf("expected 2 platform product versions in DB, got %d err=%v", platformCount, err)
	}

	// 3. Environment V1 import: 201 -> 201 replay -> 409 conflict -> 201 replay.
	envDB := h.EnvDB()
	if _, err := envDB.ExecContext(ctx, `INSERT INTO delivery_services(id,service_name,service_level,app_id,template_match,deploy_timeout)
 VALUES('n07-v1-svc-1','legacy-order','2',$1,'tpl-legacy',900)`, h.EnvServer().LegacyAppID()); err != nil {
		t.Fatal(err)
	}
	v1Path := "/api/v1/environments/" + h.EnvID + "/product-versions/import-v1"
	v1ReqA := map[string]any{
		"manifestRelPath": "1.0.0/" + sampleproduct.ProductCode + "/package.json",
		"product":         "legacy-erp",
	}
	v1ReqB := map[string]any{
		"manifestRelPath": "1.0.0/" + sampleproduct.ProductCode + "/package.json",
		"product":         "other-erp",
	}

	code, replayed, v1Body1 := doImport(v1Path, v1ReqA, "n07-v1-import-legacy")
	if code != http.StatusCreated || replayed != "" {
		t.Fatalf("V1 first import: status=%d replayed=%q body=%s", code, replayed, v1Body1)
	}
	var envLocal version.ProductVersion
	if err := json.Unmarshal(v1Body1, &envLocal); err != nil || envLocal.ID == "" || envLocal.Scope != version.ScopeEnvLocal || envLocal.FormatVersion != 1 || envLocal.EnvID != h.EnvID {
		t.Fatalf("unexpected V1 imported version: err=%v pv=%+v", err, envLocal)
	}

	code, replayed, v1Body2 := doImport(v1Path, v1ReqA, "n07-v1-import-legacy")
	if code != http.StatusCreated || replayed != "true" || !bytes.Equal(v1Body1, v1Body2) {
		t.Fatalf("V1 replay import: status=%d replayed=%q bodyMatch=%t body=%s", code, replayed, bytes.Equal(v1Body1, v1Body2), v1Body2)
	}

	code, replayed, v1Conflict := doImport(v1Path, v1ReqB, "n07-v1-import-legacy")
	if code != http.StatusConflict || replayed != "" {
		t.Fatalf("V1 conflict import: status=%d replayed=%q body=%s", code, replayed, v1Conflict)
	}

	code, replayed, v1Body3 := doImport(v1Path, v1ReqA, "n07-v1-import-legacy")
	if code != http.StatusCreated || replayed != "true" || !bytes.Equal(v1Body1, v1Body3) {
		t.Fatalf("V1 replay after conflict: status=%d replayed=%q bodyMatch=%t", code, replayed, bytes.Equal(v1Body1, v1Body3))
	}

	var envLocalCount int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_product_versions WHERE scope=$1 AND env_id=$2`, version.ScopeEnvLocal, h.EnvID).Scan(&envLocalCount); err != nil || envLocalCount != 1 {
		t.Fatalf("expected 1 env_local version in DB, got %d err=%v", envLocalCount, err)
	}

	// 4. List query params (product & limit) on platform and environment endpoints.
	type versionList struct {
		Items []version.ProductVersion `json:"items"`
		Total int                      `json:"total"`
	}
	var sysFiltered versionList
	h.API(http.MethodGet, "/api/v1/system/product-versions?product="+sampleproduct.ProductCode, nil, http.StatusOK, &sysFiltered)
	if sysFiltered.Total != 2 || len(sysFiltered.Items) != 2 {
		t.Fatalf("platform list product filter: got total=%d len=%d", sysFiltered.Total, len(sysFiltered.Items))
	}

	var sysLimited versionList
	h.API(http.MethodGet, "/api/v1/system/product-versions?product="+sampleproduct.ProductCode+"&limit=1", nil, http.StatusOK, &sysLimited)
	if sysLimited.Total != 1 || len(sysLimited.Items) != 1 {
		t.Fatalf("platform list limit=1: got total=%d len=%d", sysLimited.Total, len(sysLimited.Items))
	}

	var sysEmpty versionList
	h.API(http.MethodGet, "/api/v1/system/product-versions?product=no-such-product", nil, http.StatusOK, &sysEmpty)
	if sysEmpty.Total != 0 || len(sysEmpty.Items) != 0 {
		t.Fatalf("platform list unknown product: got total=%d len=%d", sysEmpty.Total, len(sysEmpty.Items))
	}

	var envAll versionList
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/product-versions", nil, http.StatusOK, &envAll)
	if envAll.Total != 3 || len(envAll.Items) != 3 {
		t.Fatalf("env list all: got total=%d len=%d", envAll.Total, len(envAll.Items))
	}

	var envLegacy versionList
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/product-versions?product=legacy-erp", nil, http.StatusOK, &envLegacy)
	if envLegacy.Total != 1 || len(envLegacy.Items) != 1 || envLegacy.Items[0].ID != envLocal.ID {
		t.Fatalf("env list product=legacy-erp: got %+v", envLegacy)
	}

	var envLimited versionList
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/product-versions?product="+sampleproduct.ProductCode+"&limit=1", nil, http.StatusOK, &envLimited)
	if envLimited.Total != 1 || len(envLimited.Items) != 1 {
		t.Fatalf("env list limit=1: got total=%d len=%d", envLimited.Total, len(envLimited.Items))
	}

	// 5. Diff query params (from & to): missing either returns 400; both present returns 200.
	for _, badDiff := range []string{
		"/api/v1/system/product-versions/diff",
		"/api/v1/system/product-versions/diff?from=" + v100.ID,
		"/api/v1/system/product-versions/diff?to=" + v110.ID,
	} {
		resp := h.DoRaw(http.MethodGet, badDiff, nil, nil)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("GET %s: expected 400, got %d", badDiff, resp.StatusCode)
		}
	}

	var diff version.VersionDiff
	h.API(http.MethodGet, "/api/v1/system/product-versions/diff?from="+v100.ID+"&to="+v110.ID, nil, http.StatusOK, &diff)
	if diff.FromVersionID != v100.ID || diff.ToVersionID != v110.ID || diff.FromVersion != "1.0.0" || diff.ToVersion != "1.1.0" {
		t.Fatalf("unexpected diff response: %+v", diff)
	}
}
