package site_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"hiops/internal/delivery/site"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

type siteErrorEnvelope struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Details struct {
			Fields []httpx.FieldError `json:"fields"`
		} `json:"details"`
	} `json:"error"`
}

func doSitePlanPUT(t *testing.T, h *sampleproduct.ClusterHarness, envID string, payload any, wantStatus int) []byte {
	t.Helper()
	resp := h.DoRaw(http.MethodPut, "/api/v1/environments/"+envID+"/site/plan", payload, nil)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read site/plan response: %v", err)
	}
	if resp.StatusCode != wantStatus {
		t.Fatalf("PUT /environments/%s/site/plan status=%d, want %d; body=%s", envID, resp.StatusCode, wantStatus, string(raw))
	}
	return raw
}

func assertSitePlanFieldErrors(t *testing.T, raw []byte, noEcho string, wantFields ...string) []httpx.FieldError {
	t.Helper()
	if noEcho != "" && strings.Contains(string(raw), noEcho) {
		t.Fatalf("422 body echoed forbidden raw value %q: %s", noEcho, string(raw))
	}
	var env siteErrorEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal 422 envelope: %v; body=%s", err, string(raw))
	}
	if env.Error.Code != httpx.ErrCodeValidationFailed {
		t.Fatalf("error.code=%q, want %q; body=%s", env.Error.Code, httpx.ErrCodeValidationFailed, string(raw))
	}
	if strings.TrimSpace(env.Error.Message) == "" {
		t.Fatalf("empty error.message; body=%s", string(raw))
	}
	if len(env.Error.Details.Fields) != len(wantFields) {
		t.Fatalf("details.fields count=%d (%+v), want %d (%v); body=%s",
			len(env.Error.Details.Fields), env.Error.Details.Fields, len(wantFields), wantFields, string(raw))
	}
	got := make([]string, 0, len(env.Error.Details.Fields))
	for _, f := range env.Error.Details.Fields {
		if strings.TrimSpace(f.Message) == "" {
			t.Fatalf("empty message on field %q; body=%s", f.Field, string(raw))
		}
		got = append(got, f.Field)
	}
	for _, want := range wantFields {
		if !slices.Contains(got, want) {
			t.Fatalf("missing field %q in %v; body=%s", want, got, string(raw))
		}
	}
	return env.Error.Details.Fields
}

func queryBindingSpecRow(t *testing.T, db *sql.DB, envID, product, serviceName string) (map[string]string, bool) {
	t.Helper()
	var specRaw []byte
	err := db.QueryRowContext(context.Background(), `SELECT spec FROM delivery_site_service_bindings
 WHERE env_id=$1 AND product=$2 AND service_name=$3`, envID, product, serviceName).Scan(&specRaw)
	if err == sql.ErrNoRows {
		return nil, false
	}
	if err != nil {
		t.Fatalf("query binding %s/%s/%s: %v", envID, product, serviceName, err)
	}
	out := map[string]string{}
	if err := json.Unmarshal(specRaw, &out); err != nil {
		t.Fatalf("unmarshal spec json %q: %v", string(specRaw), err)
	}
	return out, true
}

func countSitePlanAuditEvents(t *testing.T, db *sql.DB, envID string) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(context.Background(), `SELECT count(*) FROM audit_env_events
 WHERE project_id=$1 AND action='site.plan.save'`, envID).Scan(&n); err != nil {
		t.Fatalf("count audit_env_events: %v", err)
	}
	return n
}

func loginSiteUser(t *testing.T, h *sampleproduct.ClusterHarness, username string) (*sampleproduct.ClusterHarness, string) {
	t.Helper()
	var person struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	h.API(http.MethodPost, "/api/v1/accounts", map[string]string{"username": username, "name": username}, http.StatusCreated, &person)
	member := *h
	member.AdminCookie, member.CSRFCookie = nil, nil
	doLogin := func(pass string) {
		member.AdminCookie, member.CSRFCookie = nil, nil
		res := member.DoRaw(http.MethodPost, "/api/v1/login", map[string]string{"username": username, "password": pass}, nil)
		defer res.Body.Close()
		for _, cookie := range res.Cookies() {
			switch cookie.Name {
			case httpx.SessionCookieName:
				member.AdminCookie = cookie
			case httpx.CSRFCookieName:
				member.CSRFCookie = cookie
			}
		}
		if res.StatusCode != http.StatusOK || member.AdminCookie == nil || member.CSRFCookie == nil {
			t.Fatalf("login %s failed with status %d", username, res.StatusCode)
		}
	}
	doLogin(person.TemporaryPassword)
	permanent := "SiteSpec9!" + store.UID()[:16]
	member.API(http.MethodPost, "/api/v1/me/password", map[string]string{"current": person.TemporaryPassword, "new": permanent}, http.StatusOK, nil)
	doLogin(permanent)
	return &member, person.Account.ID
}

// TestSpecQuantityParseAndValidate verifies unit parsing, exact rational dimension
// conversions (cores/millicores and Mi/Gi with 1Gi=1024Mi), apply<=limit comparisons,
// legacy field precedence, non-resource preservation, UTF-8/NUL guards, and anti-echo.
func TestSpecQuantityParseAndValidate(t *testing.T) {
	// CPU unified dimension checks (cores vs millicores).
	cpuPairs := []struct {
		a, b string
		cmp  int
	}{
		{"2500m", "1", 1},
		{"1000m", "1", 0},
		{"1", "1000m", 0},
		{"500m", "0.5", 0},
		{"0.5000000000", "500m", 0},
		{"0.5000000001", "500m", 1},
		{"501m", "0.5", 1},
		{"499m", "0.5", -1},
		{"0.001", "1m", 0},
		{"0.002", "1m", 1},
		{"0.25", "500m", -1},
		{"1500m", "2", -1},
		{"2", "1500m", 1},
	}
	for _, tc := range cpuPairs {
		qa, err := site.ParseSpecCPU(tc.a)
		if err != nil {
			t.Fatalf("ParseSpecCPU(%q) unexpected error: %v", tc.a, err)
		}
		qb, err := site.ParseSpecCPU(tc.b)
		if err != nil {
			t.Fatalf("ParseSpecCPU(%q) unexpected error: %v", tc.b, err)
		}
		if got := qa.Cmp(qb); got != tc.cmp {
			t.Fatalf("CPU cmp(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.cmp)
		}
	}

	// Memory unified dimension checks (Mi vs Gi, binary 1Gi = 1024Mi).
	memPairs := []struct {
		a, b string
		cmp  int
	}{
		{"4Gi", "2Gi", 1},
		{"1024Mi", "1Gi", 0},
		{"1Gi", "1024Mi", 0},
		{"1025Mi", "1Gi", 1},
		{"1000Mi", "1Gi", -1},
		{"1Gi", "1000Mi", 1},
		{"512Mi", "0.5Gi", 0},
		{"0.5Gi", "512Mi", 0},
		{"0.5Gi", "511Mi", 1},
		{"1.5Gi", "1536Mi", 0},
		{"1.5Gi", "1535Mi", 1},
		{"1.5Gi", "2048Mi", -1},
		{"256.5Mi", "256.5Mi", 0},
		{"256.6Mi", "256.5Mi", 1},
	}
	for _, tc := range memPairs {
		qa, err := site.ParseSpecMemory(tc.a)
		if err != nil {
			t.Fatalf("ParseSpecMemory(%q) unexpected error: %v", tc.a, err)
		}
		qb, err := site.ParseSpecMemory(tc.b)
		if err != nil {
			t.Fatalf("ParseSpecMemory(%q) unexpected error: %v", tc.b, err)
		}
		if got := qa.Cmp(qb); got != tc.cmp {
			t.Fatalf("Memory cmp(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.cmp)
		}
	}

	// Invalid CPU inputs.
	for _, bad := range []string{
		"", "   ", "0", "0.0", "0m", "-1", "-500m", "+1", "01", "01m", "00.5",
		"0.5m", "500.5m", "1c", "1core", "2Core", "500M", "100x", "1e3",
		"2.", ".5", "500 m", "1\n", "1\r", "1\t", "1\x00", string([]byte{0xff, 0xfe}),
		strings.Repeat("9", 65),
	} {
		if _, err := site.ParseSpecCPU(bad); err == nil {
			t.Fatalf("ParseSpecCPU(%q) expected error, got nil", bad)
		}
	}

	// Invalid Memory inputs.
	for _, bad := range []string{
		"", "   ", "0Mi", "0Gi", "0.0Gi", "-1Gi", "-512Mi", "+1Gi", "01Gi", "00.5Gi",
		"1G", "1M", "4GB", "512MB", "1024", "4gi", "512mi", "1Ki", "1Ti", "1MiB", "1GiB",
		"1e3Mi", "1.Gi", ".5Gi", "4 Gi", "4Gi\n", "4Gi\x00", string([]byte{0xff, 0xfe}),
		strings.Repeat("9", 63) + "Gi",
	} {
		if _, err := site.ParseSpecMemory(bad); err == nil {
			t.Fatalf("ParseSpecMemory(%q) expected error, got nil", bad)
		}
	}

	// ValidateBindingsSpec multi-binding, precedence, and anti-echo verification.
	err := site.ValidateBindingsSpec([]site.ServiceBinding{
		{
			ServiceName: "a-view",
			Spec: map[string]string{
				"cpuApply":    "2500m",
				"cpuLimit":    "1",
				"memoryApply": "4Gi",
				"memoryLimit": "2Gi",
			},
		},
		{
			ServiceName: "b-legacy",
			Spec: map[string]string{
				"cpu":          "2",
				"memory":       "4Gi",
				"cpuApply":     "500m",
				"cpuLimit":     "1",
				"memoryApply":  "1Gi",
				"memoryLimit":  "2Gi",
				"customLegacy": "keep-verbatim",
			},
		},
		{
			ServiceName: "c-bad-secret",
			Spec: map[string]string{
				"cpuLimit":    "SECRET_BAD_CPU_TOKEN",
				"memoryApply": "SECRET_BAD_MEM_TOKEN",
				"extraBad":    "val\x00nul",
			},
		},
	})
	fe, ok := httpx.AsFieldErrors(err)
	if !ok {
		t.Fatalf("expected *httpx.FieldErrors, got %v", err)
	}
	gotFields := make([]string, 0, len(fe.List()))
	for _, item := range fe.List() {
		if strings.Contains(item.Message, "SECRET_BAD_CPU_TOKEN") || strings.Contains(item.Message, "SECRET_BAD_MEM_TOKEN") {
			t.Fatalf("field error message echoed raw invalid token: %+v", item)
		}
		gotFields = append(gotFields, item.Field)
	}
	wantFields := []string{
		"bindings[0].spec.cpuApply",
		"bindings[0].spec.memoryApply",
		"bindings[2].spec.cpuLimit",
		"bindings[2].spec.memoryApply",
		"bindings[2].spec.extraBad",
	}
	if !slices.Equal(gotFields, wantFields) {
		t.Fatalf("ordered fields = %v, want %v", gotFields, wantFields)
	}
}

// TestSitePlanSpecDoubleExceedAndZeroWritePostgres reproduces #164 e1423 on PG16:
//   - authorized operate member sends cpuApply=2500m vs cpuLimit=1 and memoryApply=4Gi vs memoryLimit=2Gi;
//   - PUT /site/plan returns 422 VALIDATION_FAILED with both bindings[0].spec.cpuApply & bindings[0].spec.memoryApply;
//   - both fresh service and existing valid binding remain untouched in PG (zero writes, zero param writes, zero extra audit).
func TestSitePlanSpecDoubleExceedAndZeroWritePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	op, opID := loginSiteUser(t, h, "spec166-op")
	h.API(http.MethodPut, "/api/v1/system/environments/"+h.EnvID+"/members/"+opID, map[string]string{"level": "operate"}, http.StatusOK, nil)

	const product = "spec166-prod"

	// 1. Brand-new service with exact #164 e1423 double error -> 422, zero row inserted!
	auditBefore := countSitePlanAuditEvents(t, h.DB, h.EnvID)
	rawFresh := doSitePlanPUT(t, op, h.EnvID, map[string]any{
		"product": product,
		"bindings": []map[string]any{
			{
				"serviceName":       "a-view",
				"targetEnvironment": "production",
				"hosts":             []string{"lab-3"},
				"replicas":          1,
				"port":              9147,
				"spec": map[string]string{
					"cpuApply":    "2500m",
					"cpuLimit":    "1",
					"memoryApply": "4Gi",
					"memoryLimit": "2Gi",
				},
			},
		},
	}, http.StatusUnprocessableEntity)
	assertSitePlanFieldErrors(t, rawFresh, "", "bindings[0].spec.cpuApply", "bindings[0].spec.memoryApply")
	if _, exists := queryBindingSpecRow(t, h.DB, h.EnvID, product, "a-view"); exists {
		t.Fatal("expected zero binding row inserted on 422 double-exceed rejection")
	}
	if gotAudit := countSitePlanAuditEvents(t, h.DB, h.EnvID); gotAudit != auditBefore {
		t.Fatalf("expected zero site.plan.save audit events on 422, before=%d after=%d", auditBefore, gotAudit)
	}

	// 2. Save valid baseline (matching spec160.json saved values) -> 200 OK.
	validSpec := map[string]string{
		"cpuApply":    "500m",
		"cpuLimit":    "2",
		"memoryApply": "1Gi",
		"memoryLimit": "3Gi",
	}
	doSitePlanPUT(t, op, h.EnvID, map[string]any{
		"product": product,
		"bindings": []map[string]any{
			{
				"serviceName":       "a-view",
				"targetEnvironment": "production",
				"hosts":             []string{"lab-3"},
				"replicas":          1,
				"port":              9147,
				"spec":              validSpec,
			},
		},
	}, http.StatusOK)
	gotSaved, exists := queryBindingSpecRow(t, h.DB, h.EnvID, product, "a-view")
	if !exists || !maps.Equal(gotSaved, validSpec) {
		t.Fatalf("baseline saved spec = %v (exists=%v), want %v", gotSaved, exists, validSpec)
	}

	// 3. Re-submit #164 e1423 double error together with a valid sibling binding & parameter ->
	//    422 VALIDATION_FAILED, zero overwrite of a-view, zero insert of b-sibling, zero param write!
	auditAfterValid := countSitePlanAuditEvents(t, h.DB, h.EnvID)
	rawUpdate := doSitePlanPUT(t, op, h.EnvID, map[string]any{
		"product": product,
		"bindings": []map[string]any{
			{
				"serviceName":       "a-view",
				"targetEnvironment": "production",
				"hosts":             []string{"lab-3"},
				"replicas":          1,
				"port":              9147,
				"spec": map[string]string{
					"cpuApply":    "2500m",
					"cpuLimit":    "1",
					"memoryApply": "4Gi",
					"memoryLimit": "2Gi",
				},
			},
			{
				"serviceName":       "b-sibling",
				"targetEnvironment": "production",
				"hosts":             []string{"lab-4"},
				"replicas":          1,
				"spec": map[string]string{
					"cpuApply":    "500m",
					"cpuLimit":    "1",
					"memoryApply": "512Mi",
					"memoryLimit": "1Gi",
				},
			},
		},
		"parameters": []map[string]any{
			{"key": "SHOULD_NOT_WRITE", "scope": "environment", "value": "atomic-check"},
		},
	}, http.StatusUnprocessableEntity)
	assertSitePlanFieldErrors(t, rawUpdate, "", "bindings[0].spec.cpuApply", "bindings[0].spec.memoryApply")

	// Direct PG verification: a-view unchanged, b-sibling absent, parameter absent, audit unchanged.
	gotAfterReject, exists := queryBindingSpecRow(t, h.DB, h.EnvID, product, "a-view")
	if !exists || !maps.Equal(gotAfterReject, validSpec) {
		t.Fatalf("a-view was mutated after 422: got %v, want %v", gotAfterReject, validSpec)
	}
	if _, sibExists := queryBindingSpecRow(t, h.DB, h.EnvID, product, "b-sibling"); sibExists {
		t.Fatal("b-sibling should NOT be written when another binding in the same request fails validation")
	}
	var paramCnt int
	if err := h.DB.QueryRowContext(context.Background(), `SELECT count(*) FROM delivery_site_param_values
 WHERE env_id=$1 AND product=$2 AND param_key='SHOULD_NOT_WRITE'`, h.EnvID, product).Scan(&paramCnt); err != nil || paramCnt != 0 {
		t.Fatalf("expected 0 param rows written on 422, got %d err=%v", paramCnt, err)
	}
	if gotAudit := countSitePlanAuditEvents(t, h.DB, h.EnvID); gotAudit != auditAfterValid {
		t.Fatalf("expected no audit increase on 422, before=%d after=%d", auditAfterValid, gotAudit)
	}

	// GET /site/plan also reflects untouched valid baseline.
	var plan site.SitePlanView
	op.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/site/plan?product="+product, nil, http.StatusOK, &plan)
	if len(plan.Bindings) != 1 || plan.Bindings[0].ServiceName != "a-view" || !maps.Equal(plan.Bindings[0].Spec, validSpec) {
		t.Fatalf("GET /site/plan after 422 = %+v, want untouched validSpec", plan.Bindings)
	}
}

// TestSitePlanSpecUnitsEqualValidEmptyAndLegacyPostgres verifies on PG16:
//   - equal & valid mixed units (m/core, Mi/Gi) succeed and persist verbatim;
//   - mixed-unit exceed cases (including 1Gi > 1000Mi) reject with 422 and zero write;
//   - empty/omitted/single-sided specs succeed;
//   - legacy cpu/memory and cpuRequest/memoryRequest fields work, validate when exceeding, and remain unrewritten;
//   - pre-existing out-of-range rows in PG remain readable and untouched when saving other services or params;
//   - invalid unit formats / NUL / control chars reject with 422 without echoing raw input.
func TestSitePlanSpecUnitsEqualValidEmptyAndLegacyPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	const product = "spec166-matrix"

	// 1. Equal, valid mixed-unit, single-sided, empty, and legacy specs -> ALL 200 OK & stored verbatim.
	acceptCases := []struct {
		name string
		spec map[string]string
	}{
		{"equal-cpu-m-core", map[string]string{"cpuApply": "1000m", "cpuLimit": "1", "memoryApply": "1024Mi", "memoryLimit": "1Gi"}},
		{"equal-cpu-core-m", map[string]string{"cpuApply": "1", "cpuLimit": "1000m", "memoryApply": "1Gi", "memoryLimit": "1024Mi"}},
		{"equal-frac", map[string]string{"cpuApply": "500m", "cpuLimit": "0.5", "memoryApply": "512Mi", "memoryLimit": "0.5Gi"}},
		{"equal-frac-rev", map[string]string{"cpuApply": "0.5", "cpuLimit": "500m", "memoryApply": "1.5Gi", "memoryLimit": "1536Mi"}},
		{"valid-mixed", map[string]string{"cpuApply": "1500m", "cpuLimit": "2", "memoryApply": "1000Mi", "memoryLimit": "1Gi"}},
		{"valid-small-core", map[string]string{"cpuApply": "0.25", "cpuLimit": "500m", "memoryApply": "0.5Gi", "memoryLimit": "1024Mi"}},
		{"only-cpu-apply", map[string]string{"cpuApply": "500m"}},
		{"only-cpu-limit", map[string]string{"cpuLimit": "2"}},
		{"only-mem-apply", map[string]string{"memoryApply": "512Mi"}},
		{"only-mem-limit", map[string]string{"memoryLimit": "2Gi"}},
		{"empty-strings", map[string]string{"cpuApply": "", "cpuLimit": "", "memoryApply": "", "memoryLimit": ""}},
		{"empty-map", map[string]string{}},
		{"omitted-spec", nil},
		{"legacy-cpu-mem-only", map[string]string{"cpu": "2", "memory": "4Gi"}},
		{"legacy-cpu-mem-limits", map[string]string{"cpu": "500m", "cpuLimit": "1000m", "memory": "512Mi", "memoryLimit": "1Gi"}},
		{"legacy-request-valid", map[string]string{"cpuRequest": "500m", "cpuLimit": "1", "memoryRequest": "512Mi", "memoryLimit": "1Gi"}},
		// ParamsPage.tsx spreads cur.spec when saving cpuApply/cpuLimit on top of a legacy cpu/memory binding.
		{"ui-edit-over-legacy", map[string]string{
			"cpu":         "2",
			"memory":      "4Gi",
			"cpuApply":    "500m",
			"cpuLimit":    "1",
			"memoryApply": "1Gi",
			"memoryLimit": "2Gi",
			"customNote":  "keep-verbatim",
		}},
	}
	for _, tc := range acceptCases {
		binding := map[string]any{
			"serviceName":       tc.name,
			"targetEnvironment": "staging",
			"hosts":             []string{"node-1"},
			"replicas":          1,
		}
		if tc.spec != nil {
			binding["spec"] = tc.spec
		}
		doSitePlanPUT(t, h, h.EnvID, map[string]any{
			"product":  product,
			"bindings": []map[string]any{binding},
		}, http.StatusOK)
		got, exists := queryBindingSpecRow(t, h.DB, h.EnvID, product, tc.name)
		if !exists {
			t.Fatalf("case %s: expected row in PG", tc.name)
		}
		want := tc.spec
		if want == nil {
			want = map[string]string{}
		}
		if !maps.Equal(got, want) {
			t.Fatalf("case %s: stored spec = %v, want verbatim %v", tc.name, got, want)
		}
	}

	// 2. Mixed-unit exceed, legacy exceed, invalid formats, control chars, anti-echo -> ALL 422 & zero DB write!
	rejectCases := []struct {
		name       string
		spec       map[string]string
		noEcho     string
		wantFields []string
	}{
		{"cpu-1001m-gt-1", map[string]string{"cpuApply": "1001m", "cpuLimit": "1"}, "", []string{"bindings[0].spec.cpuApply"}},
		{"cpu-1p001-gt-1000m", map[string]string{"cpuApply": "1.001", "cpuLimit": "1000m"}, "", []string{"bindings[0].spec.cpuApply"}},
		{"cpu-2-gt-1500m", map[string]string{"cpuApply": "2", "cpuLimit": "1500m"}, "", []string{"bindings[0].spec.cpuApply"}},
		{"mem-1025Mi-gt-1Gi", map[string]string{"memoryApply": "1025Mi", "memoryLimit": "1Gi"}, "", []string{"bindings[0].spec.memoryApply"}},
		{"mem-1Gi-gt-1000Mi", map[string]string{"memoryApply": "1Gi", "memoryLimit": "1000Mi"}, "", []string{"bindings[0].spec.memoryApply"}},
		{"mem-0p5Gi-gt-511Mi", map[string]string{"memoryApply": "0.5Gi", "memoryLimit": "511Mi"}, "", []string{"bindings[0].spec.memoryApply"}},
		{"mem-1p5Gi-gt-1500Mi", map[string]string{"memoryApply": "1.5Gi", "memoryLimit": "1500Mi"}, "", []string{"bindings[0].spec.memoryApply"}},
		{"legacy-cpu-mem-exceed", map[string]string{"cpu": "2500m", "cpuLimit": "1", "memory": "4Gi", "memoryLimit": "2Gi"}, "", []string{"bindings[0].spec.cpu", "bindings[0].spec.memory"}},
		{"legacy-req-exceed", map[string]string{"cpuRequest": "2500m", "cpuLimit": "1", "memoryRequest": "4Gi", "memoryLimit": "2Gi"}, "", []string{"bindings[0].spec.cpuRequest", "bindings[0].spec.memoryRequest"}},
		{"cleared-apply-falls-back-legacy", map[string]string{"cpuApply": "", "cpuRequest": "2500m", "cpuLimit": "1"}, "", []string{"bindings[0].spec.cpuRequest"}},
		{"invalid-units-no-echo", map[string]string{"cpuApply": "2500x-RAW-SECRET", "cpuLimit": "0", "memoryApply": "4G", "memoryLimit": "0Mi"}, "2500x-RAW-SECRET", []string{
			"bindings[0].spec.cpuApply", "bindings[0].spec.cpuLimit", "bindings[0].spec.memoryApply", "bindings[0].spec.memoryLimit",
		}},
		{"invalid-frac-m-and-kb", map[string]string{"cpuApply": "0.5m", "memoryLimit": "1Ki"}, "", []string{"bindings[0].spec.cpuApply", "bindings[0].spec.memoryLimit"}},
		{"invalid-control-chars", map[string]string{"cpuApply": "500m\x00", "memoryLimit": "2Gi\n"}, "", []string{"bindings[0].spec.cpuApply", "bindings[0].spec.memoryLimit"}},
	}
	for _, tc := range rejectCases {
		raw := doSitePlanPUT(t, h, h.EnvID, map[string]any{
			"product": product,
			"bindings": []map[string]any{
				{
					"serviceName":       "rej-" + tc.name,
					"targetEnvironment": "staging",
					"hosts":             []string{"node-1"},
					"replicas":          1,
					"spec":              tc.spec,
				},
			},
		}, http.StatusUnprocessableEntity)
		assertSitePlanFieldErrors(t, raw, tc.noEcho, tc.wantFields...)
		if _, exists := queryBindingSpecRow(t, h.DB, h.EnvID, product, "rej-"+tc.name); exists {
			t.Fatalf("reject case %s wrote a row to PG", tc.name)
		}
	}

	// 3. Pre-existing historical out-of-range row in PG stays readable & untouched when saving another service or param.
	if _, err := h.DB.ExecContext(context.Background(), `INSERT INTO delivery_site_service_bindings(
 id, env_id, product, service_name, target_environment, hosts, dynamic_group_id, replicas, spec, port, work_path, updated_by, updated_at
) VALUES($1,$2,$3,'historical-bad','staging','["old-host"]'::jsonb,'',1,'{"cpuApply":"2500m","cpuLimit":"1","legacyFlag":"old"}'::jsonb,8080,'','seed',now())`,
		store.UID(), h.EnvID, product); err != nil {
		t.Fatalf("seed historical row: %v", err)
	}
	doSitePlanPUT(t, h, h.EnvID, map[string]any{
		"product": product,
		"bindings": []map[string]any{
			{"serviceName": "new-neighbor", "targetEnvironment": "staging", "hosts": []string{"node-2"}, "replicas": 1, "spec": map[string]string{"cpuApply": "500m", "cpuLimit": "1"}},
		},
		"parameters": []map[string]any{
			{"key": "UNRELATED_PARAM", "scope": "environment", "value": "ok"},
		},
	}, http.StatusOK)

	histSpec, histExists := queryBindingSpecRow(t, h.DB, h.EnvID, product, "historical-bad")
	wantHist := map[string]string{"cpuApply": "2500m", "cpuLimit": "1", "legacyFlag": "old"}
	if !histExists || !maps.Equal(histSpec, wantHist) {
		t.Fatalf("historical row altered: got %v (exists=%v), want %v", histSpec, histExists, wantHist)
	}
	var view site.SitePlanView
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/site/plan?product="+product, nil, http.StatusOK, &view)
	foundHist := false
	for _, b := range view.Bindings {
		if b.ServiceName == "historical-bad" {
			foundHist = true
			if !maps.Equal(b.Spec, wantHist) {
				t.Fatalf("GET /site/plan mutated historical row: got %v, want %v", b.Spec, wantHist)
			}
		}
	}
	if !foundHist {
		t.Fatal("GET /site/plan dropped pre-existing historical binding")
	}
}

// TestSitePlanSpecPermissionsAndCrossEnvPostgres verifies on PG16:
//   - anonymous -> 401; non-member -> 404; viewer (read) -> 403;
//   - cross-environment operator -> 404 with zero write in target env;
//   - authorized operator -> 200 on valid spec (isolated to its own env), 422 on exceed spec (zero write);
//   - revoked operator -> 404.
func TestSitePlanSpecPermissionsAndCrossEnvPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	var envB struct{ ID string }
	h.API(http.MethodPost, "/api/v1/system/environments", map[string]string{
		"name": "spec166-env-b-" + store.UID()[:8], "class": "staging", "stageRoot": t.TempDir(),
	}, http.StatusCreated, &envB)

	viewer, viewerID := loginSiteUser(t, h, "spec166-viewer")
	opA, opAID := loginSiteUser(t, h, "spec166-op-a")
	opB, opBID := loginSiteUser(t, h, "spec166-op-b")
	outsider, _ := loginSiteUser(t, h, "spec166-outsider")

	h.API(http.MethodPut, "/api/v1/system/environments/"+h.EnvID+"/members/"+viewerID, map[string]string{"level": "read"}, http.StatusOK, nil)
	h.API(http.MethodPut, "/api/v1/system/environments/"+h.EnvID+"/members/"+opAID, map[string]string{"level": "operate"}, http.StatusOK, nil)
	h.API(http.MethodPut, "/api/v1/system/environments/"+envB.ID+"/members/"+opBID, map[string]string{"level": "operate"}, http.StatusOK, nil)

	const product = "spec166-rbac"
	validPayload := map[string]any{
		"product": product,
		"bindings": []map[string]any{
			{"serviceName": "svc-rbac", "targetEnvironment": "staging", "hosts": []string{"h1"}, "replicas": 1,
				"spec": map[string]string{"cpuApply": "500m", "cpuLimit": "1", "memoryApply": "512Mi", "memoryLimit": "1Gi"}},
		},
	}
	badPayload := map[string]any{
		"product": product,
		"bindings": []map[string]any{
			{"serviceName": "svc-rbac-bad", "targetEnvironment": "staging", "hosts": []string{"h1"}, "replicas": 1,
				"spec": map[string]string{"cpuApply": "2500m", "cpuLimit": "1", "memoryApply": "4Gi", "memoryLimit": "2Gi"}},
		},
	}

	// Anonymous -> 401.
	anon := *h
	anon.AdminCookie, anon.CSRFCookie = nil, nil
	doSitePlanPUT(t, &anon, h.EnvID, validPayload, http.StatusUnauthorized)
	doSitePlanPUT(t, &anon, h.EnvID, badPayload, http.StatusUnauthorized)

	// Non-member -> 404.
	doSitePlanPUT(t, outsider, h.EnvID, validPayload, http.StatusNotFound)

	// Viewer (read) -> 403 on both valid and invalid payloads (auth runs before validation).
	doSitePlanPUT(t, viewer, h.EnvID, validPayload, http.StatusForbidden)
	doSitePlanPUT(t, viewer, h.EnvID, badPayload, http.StatusForbidden)

	// Cross-env operators -> 404 on foreign environment.
	doSitePlanPUT(t, opB, h.EnvID, validPayload, http.StatusNotFound)
	doSitePlanPUT(t, opA, envB.ID, validPayload, http.StatusNotFound)
	if _, exists := queryBindingSpecRow(t, h.DB, h.EnvID, product, "svc-rbac"); exists {
		t.Fatal("unauthorized calls must not write into envA")
	}
	if _, exists := queryBindingSpecRow(t, h.DB, envB.ID, product, "svc-rbac"); exists {
		t.Fatal("unauthorized calls must not write into envB")
	}

	// Authorized operator on envA: bad spec -> 422 (zero write); valid spec -> 200 (isolated to envA).
	rawBad := doSitePlanPUT(t, opA, h.EnvID, badPayload, http.StatusUnprocessableEntity)
	assertSitePlanFieldErrors(t, rawBad, "", "bindings[0].spec.cpuApply", "bindings[0].spec.memoryApply")
	if _, exists := queryBindingSpecRow(t, h.DB, h.EnvID, product, "svc-rbac-bad"); exists {
		t.Fatal("422 must not write svc-rbac-bad in envA")
	}

	doSitePlanPUT(t, opA, h.EnvID, validPayload, http.StatusOK)
	if _, exists := queryBindingSpecRow(t, h.DB, h.EnvID, product, "svc-rbac"); !exists {
		t.Fatal("expected valid spec persisted in envA")
	}
	if _, exists := queryBindingSpecRow(t, h.DB, envB.ID, product, "svc-rbac"); exists {
		t.Fatal("envA write must not leak into envB")
	}

	// Revoke opA -> immediate 404.
	h.API(http.MethodDelete, "/api/v1/system/environments/"+h.EnvID+"/members/"+opAID, nil, http.StatusOK, nil)
	doSitePlanPUT(t, opA, h.EnvID, validPayload, http.StatusNotFound)
}
