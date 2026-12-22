package apicall_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"hiops/internal/app"
	delivwire "hiops/internal/delivery/wire"
	"hiops/internal/deploy/apicall"
	"hiops/internal/httpx"
	"hiops/internal/outbound"
	"hiops/internal/testkit"
)

func hasFieldError(fe *httpx.FieldErrors, wantField string) bool {
	for _, f := range fe.List() {
		if f.Field == wantField {
			return true
		}
	}
	return false
}

func assertNoSecretEcho(t *testing.T, fe *httpx.FieldErrors, sentinel string) {
	t.Helper()
	for _, f := range fe.List() {
		if strings.Contains(f.Field, sentinel) || strings.Contains(f.Message, sentinel) {
			t.Fatalf("G05 error echoed sensitive sentinel %q: %+v", sentinel, f)
		}
	}
}

func syntheticRules() []apicall.APICallRule {
	return []apicall.APICallRule{
		{
			ID:             "rule-v1-root",
			AppID:          "app-alpha",
			Name:           "a-root",
			HTTPSPrefix:    "https://api.example.invalid/v1",
			AuthType:       apicall.AuthTypeNone,
			HasCredentials: false,
		},
		{
			ID:             "rule-v1-deploy",
			AppID:          "app-alpha",
			Name:           "b-deploy",
			HTTPSPrefix:    "https://api.example.invalid/v1/deploy",
			AuthType:       apicall.AuthTypeBearer,
			HasCredentials: true,
		},
		{
			ID:             "rule-v1-missing-cred",
			AppID:          "app-alpha",
			Name:           "c-nocred",
			HTTPSPrefix:    "https://api.example.invalid/v1/nocred",
			AuthType:       apicall.AuthTypeHMACSHA256,
			HasCredentials: false,
		},
		{
			ID:             "rule-beta-only",
			AppID:          "app-beta",
			Name:           "beta-rule",
			HTTPSPrefix:    "https://beta.example.invalid/v1",
			AuthType:       apicall.AuthTypeBasic,
			HasCredentials: true,
		},
	}
}

func TestSendAPIStepContractValidModesAndEncoding(t *testing.T) {
	// 1. Verify reflection tags align with internal/deploy/api/step_inputs.go conventions.
	rt := reflect.TypeFor[apicall.StepInput]()
	gotTags := map[string]string{}
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		if !f.IsExported() {
			continue
		}
		key, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		gotTags[key] = f.Tag.Get("required")
	}
	if gotTags["apiUrl"] != "true" || gotTags["apiType"] != "true" {
		t.Fatalf("expected apiUrl and apiType marked required:\"true\", got %+v", gotTags)
	}

	baseCtx := apicall.ValidationContext{
		EnvID:            "main",
		AppID:            "app-alpha",
		Rules:            syntheticRules(),
		AllowTemplateURL: true,
	}

	// 2. Concrete GET + outParam + default 30s timeout + explicit ruleId & authType=none.
	rawGET := json.RawMessage(`{
		"execMachine": "local",
		"apiUrl": "https://api.example.invalid/v1/health?check=1",
		"apiType": "get",
		"ruleId": "rule-v1-root",
		"authType": "none",
		"header": [{"key": "Accept", "value": "application/json"}],
		"successTexts": ["healthy"],
		"outParam": "status::data.status, rawBody, quoted::data.'a.b'.0"
	}`)
	var fe httpx.FieldErrors
	norm, ok := apicall.ParseAndValidateStepInput(rawGET, baseCtx, "steps[0].config", "第 1 步", &fe)
	if !ok || fe.Any() {
		t.Fatalf("expected valid GET contract, got errors: %+v", fe.List())
	}
	if norm.ExecMachine != apicall.ExecMachineLocal || norm.Method != http.MethodGet {
		t.Fatalf("unexpected method/side: %+v", norm)
	}
	if norm.Rule.ID != "rule-v1-root" || norm.Rule.PreMatch || norm.IsTemplateURL {
		t.Fatalf("unexpected matched rule: %+v", norm.Rule)
	}
	if norm.TimeoutSeconds != 30 || norm.SuccessCodeMode != apicall.SuccessCodeModeHTTP2xx {
		t.Fatalf("unexpected defaults: timeout=%d mode=%s", norm.TimeoutSeconds, norm.SuccessCodeMode)
	}
	// P-11: a slow endpoint can be given up to 300 seconds.
	var slowFE httpx.FieldErrors
	slow, ok := apicall.ParseAndValidateStepInput(json.RawMessage(`{"execMachine":"local","apiUrl":"https://api.example.invalid/v1/health","apiType":"GET","ruleId":"rule-v1-root","authType":"none","timeoutSeconds":300}`), baseCtx, "steps[0].config", "第 1 步", &slowFE)
	if !ok || slowFE.Any() || slow.TimeoutSeconds != 300 {
		t.Fatalf("300 second request timeout: %+v %d", slowFE.List(), slow.TimeoutSeconds)
	}
	if len(norm.Outputs) != 3 || norm.Outputs[0].Key != "status" || !norm.Outputs[0].HasPath || norm.Outputs[1].Key != "rawBody" || norm.Outputs[1].HasPath {
		t.Fatalf("unexpected outputs: %+v", norm.Outputs)
	}

	// 3. Templated POST + JSON bodyFields preserving "001", "", 0, false, and dynamic ${ref}.
	rawJSONFields := json.RawMessage(`{
		"apiUrl": "https://api.example.invalid/v1/deploy/${releaseId}?env=${targetEnv}",
		"apiType": "POST",
		"authType": "bearer",
		"receiveParams": [{"key": "releaseId", "value": "${ver}"}],
		"bodyFormat": "json",
		"bodyFields": [
			{"key": "code", "type": "string", "value": "001"},
			{"key": "note", "type": "string", "value": ""},
			{"key": "retries", "type": "number", "value": 0},
			{"key": "dryRun", "type": "boolean", "value": false},
			{"key": "version", "type": "ref", "value": "${releaseVersion}"}
		],
		"header": [{"key": "Content-Type", "value": "application/json; charset=utf-8"}],
		"timeoutSeconds": 12,
		"successCode": "201"
	}`)
	var fe2 httpx.FieldErrors
	norm2, ok2 := apicall.ParseAndValidateStepInput(rawJSONFields, baseCtx, "steps[1].config", "第 2 步", &fe2)
	if !ok2 || fe2.Any() {
		t.Fatalf("expected valid templated JSON POST, got errors: %+v", fe2.List())
	}
	if norm2.Rule.ID != "rule-v1-deploy" || !norm2.Rule.PreMatch || !norm2.IsTemplateURL {
		t.Fatalf("expected longest-path pre-match rule-v1-deploy, got %+v", norm2.Rule)
	}
	if !norm2.HasDynamicBodyRefs || norm2.EncodedBody != "" || norm2.ContentType != "application/json" {
		t.Fatalf("unexpected dynamic JSON body state: %+v", norm2)
	}
	if norm2.SuccessCodeMode != apicall.SuccessCodeModeHTTPStatus || norm2.ExpectedHTTPStatus != 201 {
		t.Fatalf("unexpected successCode normalization: %+v", norm2)
	}

	// 4. Concrete form bodyFields encoding: false -> "false", 0 -> "0", "001" preserved.
	rawForm := json.RawMessage(`{
		"apiUrl": "https://api.example.invalid/v1/deploy/trigger",
		"apiType": "POST",
		"bodyFormat": "form",
		"bodyFields": [
			{"key": "code", "type": "string", "value": "001"},
			{"key": "count", "type": "number", "value": 0},
			{"key": "dryRun", "type": "boolean", "value": false}
		]
	}`)
	var fe3 httpx.FieldErrors
	norm3, ok3 := apicall.ParseAndValidateStepInput(rawForm, baseCtx, "", "", &fe3)
	if !ok3 || fe3.Any() {
		t.Fatalf("expected valid form POST, got errors: %+v", fe3.List())
	}
	if norm3.ContentType != "application/x-www-form-urlencoded" || norm3.EncodedBody != "code=001&count=0&dryRun=false" {
		t.Fatalf("unexpected form encoding: ct=%q body=%q", norm3.ContentType, norm3.EncodedBody)
	}

	// 5. Concrete JSON bodyFields encoding preserves exact types.
	rawConcreteJSON := json.RawMessage(`{
		"apiUrl": "https://api.example.invalid/v1/deploy/trigger",
		"apiType": "PUT",
		"bodyFormat": "json",
		"bodyFields": [
			{"key": "code", "type": "string", "value": "001"},
			{"key": "count", "type": "number", "value": 0},
			{"key": "dryRun", "type": "boolean", "value": false}
		]
	}`)
	var fe4 httpx.FieldErrors
	norm4, ok4 := apicall.ParseAndValidateStepInput(rawConcreteJSON, baseCtx, "", "", &fe4)
	if !ok4 || fe4.Any() {
		t.Fatalf("expected valid concrete JSON PUT, got errors: %+v", fe4.List())
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(norm4.EncodedBody), &decoded); err != nil {
		t.Fatalf("encoded JSON invalid: %v", err)
	}
	if decoded["code"] != "001" || decoded["count"] != float64(0) || decoded["dryRun"] != false {
		t.Fatalf("concrete JSON lost type fidelity: %#v", decoded)
	}

	// 6. Legacy business code rejected by default, accepted only with AllowLegacyBusinessSuccessCode=true.
	rawLegacyCode := json.RawMessage(`{
		"apiUrl": "https://api.example.invalid/v1/health",
		"apiType": "GET",
		"successCode": "0000"
	}`)
	var feStrictCode httpx.FieldErrors
	if _, ok := apicall.ParseAndValidateStepInput(rawLegacyCode, baseCtx, "", "", &feStrictCode); ok || !hasFieldError(&feStrictCode, "successCode") {
		t.Fatalf("expected non-HTTP business code rejected in strict mode, got %+v", feStrictCode.List())
	}
	legacyCtx := baseCtx
	legacyCtx.AllowLegacyBusinessSuccessCode = true
	var feLegacyCode httpx.FieldErrors
	normLegacy, okLegacy := apicall.ParseAndValidateStepInput(rawLegacyCode, legacyCtx, "", "", &feLegacyCode)
	if !okLegacy || normLegacy.SuccessCodeMode != apicall.SuccessCodeModeLegacyCode || normLegacy.SuccessCode != "0000" {
		t.Fatalf("expected legacy business code preserved when allowed, got norm=%+v errs=%+v", normLegacy, feLegacyCode.List())
	}

	// 7. PolicyTimeoutSeconds caps default timeout, rejects explicit timeout > policy.
	polCtx := baseCtx
	polCtx.PolicyTimeoutSeconds = 15
	var feCap httpx.FieldErrors
	normCap, okCap := apicall.ParseAndValidateStepInput(json.RawMessage(`{"apiUrl":"https://api.example.invalid/v1/health","apiType":"GET"}`), polCtx, "", "", &feCap)
	if !okCap || normCap.TimeoutSeconds != 15 {
		t.Fatalf("expected default timeout capped by policy (15), got %d errs=%+v", normCap.TimeoutSeconds, feCap.List())
	}
	var feOverPol httpx.FieldErrors
	if _, ok := apicall.ParseAndValidateStepInput(json.RawMessage(`{"apiUrl":"https://api.example.invalid/v1/health","apiType":"GET","timeoutSeconds":20}`), polCtx, "", "", &feOverPol); ok || !hasFieldError(&feOverPol, "timeoutSeconds") {
		t.Fatalf("expected timeoutSeconds > policy rejected, got %+v", feOverPol.List())
	}
	var feZeroTimeout httpx.FieldErrors
	if _, ok := apicall.ParseAndValidateStepInput(json.RawMessage(`{"apiUrl":"https://api.example.invalid/v1/health","apiType":"GET","timeoutSeconds":0}`), baseCtx, "", "", &feZeroTimeout); ok || !hasFieldError(&feZeroTimeout, "timeoutSeconds") {
		t.Fatalf("expected explicit timeoutSeconds=0 rejected, got %+v", feZeroTimeout.List())
	}
}

func TestSendAPIStepContractCapabilitiesFailClosedAndUnsupportedModes(t *testing.T) {
	rules := syntheticRules()

	// 1. Default zero capabilities MUST stay closed.
	availClosed := apicall.EvaluateAvailability("main", "app-alpha", rules, apicall.ExecutionCapabilities{})
	if availClosed.Available || availClosed.UnavailableReason == "" {
		t.Fatalf("expected fail-closed availability without safe executor, got %+v", availClosed)
	}
	// 2. Enabled executor without rules in current app MUST stay unavailable with fixPath.
	availNoRules := apicall.EvaluateAvailability("main", "app-empty", rules, apicall.ExecutionCapabilities{PlatformExecutorReady: true})
	if availNoRules.Available || availNoRules.FixPath != "/console/admin/environments/main/apicall" {
		t.Fatalf("expected unavailable with fixPath when app has 0 rules, got %+v", availNoRules)
	}
	// 3. Enabled executor + valid current-app rules -> available.
	availReady := apicall.EvaluateAvailability("main", "app-alpha", rules, apicall.ExecutionCapabilities{PlatformExecutorReady: true})
	if !availReady.Available {
		t.Fatalf("expected available when executor ready and app has rules, got %+v", availReady)
	}

	// 4. RequireExecutionReady fails closed when PlatformExecutorReady=false.
	ctxClosed := apicall.ValidationContext{
		EnvID:                 "main",
		AppID:                 "app-alpha",
		Rules:                 rules,
		RequireExecutionReady: true,
	}
	var feClosed httpx.FieldErrors
	if _, ok := apicall.ParseAndValidateStepInput(json.RawMessage(`{"apiUrl":"https://api.example.invalid/v1/health","apiType":"GET"}`), ctxClosed, "", "", &feClosed); ok || !hasFieldError(&feClosed, "execMachine") {
		t.Fatalf("expected RequireExecutionReady to fail closed on execMachine, got %+v", feClosed.List())
	}

	// 5. Remote execution side, unsupported HTTP methods, unsupported bodyFormat, and legacy authMigrationStatus are rejected.
	ctx := apicall.ValidationContext{EnvID: "main", AppID: "app-alpha", Rules: rules, AllowTemplateURL: true}
	for _, tc := range []struct {
		name      string
		raw       string
		wantField string
	}{
		{"remote-side", `{"execMachine":"remote","apiUrl":"https://api.example.invalid/v1/health","apiType":"GET"}`, "execMachine"},
		{"method-patch", `{"apiUrl":"https://api.example.invalid/v1/health","apiType":"PATCH"}`, "apiType"},
		{"method-head", `{"apiUrl":"https://api.example.invalid/v1/health","apiType":"HEAD"}`, "apiType"},
		{"method-blank", `{"apiUrl":"https://api.example.invalid/v1/health","apiType":""}`, "apiType"},
		{"bodyFormat-multipart", `{"apiUrl":"https://api.example.invalid/v1/deploy/x","apiType":"POST","bodyFormat":"multipart","body":"a"}`, "bodyFormat"},
		{"auth-migration-required", `{"apiUrl":"https://api.example.invalid/v1/health","apiType":"GET","authMigrationStatus":"需重新配置认证"}`, "authMigrationStatus"},
	} {
		var fe httpx.FieldErrors
		if _, ok := apicall.ParseAndValidateStepInput(json.RawMessage(tc.raw), ctx, "", "", &fe); ok || !hasFieldError(&fe, tc.wantField) {
			t.Fatalf("%s: expected rejection on %q, got ok=%v errs=%+v", tc.name, tc.wantField, ok, fe.List())
		}
	}
}

func TestSendAPIStepContractRuleOwnershipAndStaticOutboundPolicy(t *testing.T) {
	rules := syntheticRules()
	ctx := apicall.ValidationContext{
		EnvID:            "main",
		AppID:            "app-alpha",
		Rules:            rules,
		AllowTemplateURL: true,
	}

	// 1. Cross-app rule isolation (beta.example.invalid belongs only to app-beta).
	var feCrossApp httpx.FieldErrors
	if _, ok := apicall.ParseAndValidateStepInput(json.RawMessage(`{"apiUrl":"https://beta.example.invalid/v1/ping","apiType":"GET"}`), ctx, "", "", &feCrossApp); ok || !hasFieldError(&feCrossApp, "apiUrl") {
		t.Fatalf("expected foreign-app rule NOT to match, got %+v", feCrossApp.List())
	}
	var feForeignRuleID httpx.FieldErrors
	if _, ok := apicall.ParseAndValidateStepInput(json.RawMessage(`{"apiUrl":"https://api.example.invalid/v1/health","apiType":"GET","ruleId":"rule-beta-only"}`), ctx, "", "", &feForeignRuleID); ok || !hasFieldError(&feForeignRuleID, "ruleId") {
		t.Fatalf("expected foreign ruleId rejected, got %+v", feForeignRuleID.List())
	}
	// Explicit ruleId disagreeing with longest-path match must be rejected.
	var feWrongLongest httpx.FieldErrors
	if _, ok := apicall.ParseAndValidateStepInput(json.RawMessage(`{"apiUrl":"https://api.example.invalid/v1/deploy/start","apiType":"POST","ruleId":"rule-v1-root"}`), ctx, "", "", &feWrongLongest); ok || !hasFieldError(&feWrongLongest, "ruleId") {
		t.Fatalf("expected ruleId conflicting with longest-path rule rejected, got %+v", feWrongLongest.List())
	}

	// 2. Auth mismatch & missing credentials on matched rule.
	var feAuthMismatch httpx.FieldErrors
	if _, ok := apicall.ParseAndValidateStepInput(json.RawMessage(`{"apiUrl":"https://api.example.invalid/v1/deploy/start","apiType":"POST","authType":"none"}`), ctx, "", "", &feAuthMismatch); ok || !hasFieldError(&feAuthMismatch, "authType") {
		t.Fatalf("expected authType mismatch rejected, got %+v", feAuthMismatch.List())
	}
	var feMissingCreds httpx.FieldErrors
	if _, ok := apicall.ParseAndValidateStepInput(json.RawMessage(`{"apiUrl":"https://api.example.invalid/v1/nocred/run","apiType":"POST"}`), ctx, "", "", &feMissingCreds); ok || !hasFieldError(&feMissingCreds, "authType") {
		t.Fatalf("expected rule missing credentials rejected on authType, got %+v", feMissingCreds.List())
	}

	// 3. URL template & traversal safety (including AFTER ${var}).
	for _, badURL := range []string{
		"http://api.example.invalid/v1/health",
		"https://${host}/v1/health",
		"https://api.example.invalid:${port}/v1/health",
		"https://user:pass@api.example.invalid/v1/health",
		"https://api.example.invalid/v1/../admin",
		"https://api.example.invalid/v1/${id}/../admin",
		"https://api.example.invalid/v1/${id}%2fadmin",
		"https://api.example.invalid/v1/${}/ok",
		"https://api.example.invalid/v1/${unclosed",
		"https://api.example.invalid/v1/${bad name}",
		"https://api.example.invalid/v1/health#frag",
	} {
		var fe httpx.FieldErrors
		in := apicall.StepInput{APIURL: badURL, Method: http.MethodGet}
		if _, ok := apicall.ValidateStepInput(in, ctx, "", "", &fe); ok || !hasFieldError(&fe, "apiUrl") {
			t.Fatalf("expected bad URL %q rejected on apiUrl, got ok=%v errs=%+v", badURL, ok, fe.List())
		}
	}

	// Templated URL must be rejected when AllowTemplateURL=false (resolved execution stage).
	resolvedCtx := ctx
	resolvedCtx.AllowTemplateURL = false
	var feUnresolved httpx.FieldErrors
	if _, ok := apicall.ValidateStepInput(apicall.StepInput{APIURL: "https://api.example.invalid/v1/deploy/${id}", Method: http.MethodPost}, resolvedCtx, "", "", &feUnresolved); ok || !hasFieldError(&feUnresolved, "apiUrl") {
		t.Fatalf("expected unresolved template URL rejected when AllowTemplateURL=false, got %+v", feUnresolved.List())
	}

	// 4. Offline static outbound policy (strict default, zero network/DNS).
	for _, blockedURL := range []string{
		"https://127.0.0.1/v1/health",
		"https://[::1]/v1/health",
		"https://[::ffff:127.0.0.1]/v1/health",
		"https://[64:ff9b::127.0.0.1]/v1/health",
		"https://169.254.169.254/latest/meta-data",
		"https://100.100.100.200/latest/meta-data",
		"https://169.254.0.23/meta-data",
		"https://[fd00:ec2::254]/latest",
		"https://10.0.0.5/v1/health",
		"https://192.168.1.10/v1/health",
		"https://100.64.0.1/v1/health",
		"https://0.0.0.0/v1/health",
		"https://localhost/v1/health",
		"https://sub.localhost./v1/health",
		"https://metadata.google.internal/computeMetadata/v1/",
		"https://2130706433/v1/health",
		"https://0177.0.0.1/v1/health",
		"https://127.1/v1/health",
	} {
		if err := apicall.CheckStaticTargetPolicy(blockedURL, nil); err == nil {
			t.Fatalf("expected static outbound policy to block %q under strict default", blockedURL)
		}
	}
	// Public RFC 5737 TEST-NET-3 IP passes strict default.
	if err := apicall.CheckStaticTargetPolicy("https://203.0.113.10/v1/health", nil); err != nil {
		t.Fatalf("expected RFC 5737 public IP allowed, got %v", err)
	}
	// Explicit allowlist allows listed internal IP while still blocking metadata & unlisted internal IP.
	pol := outbound.Policy{Strict: true, Allowlist: []netip.Prefix{netip.MustParsePrefix("10.20.30.40/32")}}
	if err := apicall.CheckStaticTargetPolicy("https://10.20.30.40/v1/health", &pol); err != nil {
		t.Fatalf("expected allowlisted IP allowed, got %v", err)
	}
	if err := apicall.CheckStaticTargetPolicy("https://10.20.30.41/v1/health", &pol); err == nil {
		t.Fatal("expected non-allowlisted internal IP blocked")
	}
	if err := apicall.CheckStaticTargetPolicy("https://169.254.169.254/latest", &pol); err == nil {
		t.Fatal("expected cloud metadata IP always blocked")
	}
}

func TestSendAPIStepContractHeadersBodyParamsOutputsAndZeroSecretEcho(t *testing.T) {
	ctx := apicall.ValidationContext{EnvID: "main", AppID: "app-alpha", Rules: syntheticRules(), AllowTemplateURL: true}
	const sentinel = "SECRET_SENTINEL_159_DO_NOT_ECHO"

	// 1. Structural JSON errors: duplicate keys, trailing token, credential keys, host-only keys, outer keys.
	for _, tc := range []struct {
		name      string
		raw       string
		wantField string
	}{
		{"dup-key", `{"apiUrl":"https://api.example.invalid/v1/a","apiUrl":"https://api.example.invalid/v1/b","apiType":"GET"}`, "apiUrl"},
		{"cred-key", `{"apiUrl":"https://api.example.invalid/v1/a","apiType":"GET","apiKey":"` + sentinel + `"}`, "config"},
		{"credentials-key", `{"apiUrl":"https://api.example.invalid/v1/a","apiType":"GET","credentials":{"token":"` + sentinel + `"}}`, "config"},
		{"host-headerList", `{"apiUrl":"https://api.example.invalid/v1/a","apiType":"GET","headerList":[]}`, "headerList"},
		{"legacy-timeOut", `{"apiUrl":"https://api.example.invalid/v1/a","apiType":"GET","timeOut":10}`, "timeOut"},
		{"unknown-field", `{"apiUrl":"https://api.example.invalid/v1/a","apiType":"GET","extraFlag":true}`, "config"},
		{"nested-header-extra", `{"apiUrl":"https://api.example.invalid/v1/a","apiType":"GET","header":[{"key":"X-A","value":"1","token":"` + sentinel + `"}]}`, "header[0]"},
	} {
		var fe httpx.FieldErrors
		if _, ok := apicall.ParseAndValidateStepInput(json.RawMessage(tc.raw), ctx, "", "", &fe); ok || !hasFieldError(&fe, tc.wantField) {
			t.Fatalf("%s: expected field error on %q, got ok=%v errs=%+v", tc.name, tc.wantField, ok, fe.List())
		}
		assertNoSecretEcho(t, &fe, sentinel)
	}

	// 2. Semantic validation: headers, body, bodyFields, receiveParams, successTexts, outParam — ALL zero echo.
	for _, tc := range []struct {
		name      string
		raw       string
		wantField string
	}{
		{"url-parse-control-char", `{"apiUrl":"https://user:` + sentinel + `@api.example.invalid/v1\u007f","apiType":"GET"}`, "apiUrl"},
		{"header-dup-case", `{"apiUrl":"https://api.example.invalid/v1/a","apiType":"GET","header":[{"key":"X-Trace","value":"1"},{"key":"x-trace","value":"2"}]}`, "header[1].key"},
		{"header-auth-forbidden", `{"apiUrl":"https://api.example.invalid/v1/a","apiType":"GET","header":[{"key":"Authorization","value":"Bearer ` + sentinel + `"}]}`, "header[0].key"},
		{"header-sig-forbidden", `{"apiUrl":"https://api.example.invalid/v1/a","apiType":"GET","header":[{"key":"X-Hiops-Signature","value":"` + sentinel + `"}]}`, "header[0].key"},
		{"header-crlf", `{"apiUrl":"https://api.example.invalid/v1/a","apiType":"GET","header":[{"key":"X-Note","value":"ok\r\nX-Injected: ` + sentinel + `"}]}`, "header[0].value"},
		{"header-secret-value", `{"apiUrl":"https://api.example.invalid/v1/a","apiType":"GET","header":[{"key":"X-Custom","value":"Bearer ` + sentinel + `"}]}`, "header[0].value"},
		{"header-ct-conflict-json", `{"apiUrl":"https://api.example.invalid/v1/deploy/x","apiType":"POST","bodyFormat":"json","body":"{\"a\":1}","header":[{"key":"Content-Type","value":"text/plain"}]}`, "header[0].value"},
		{"header-ct-conflict-form", `{"apiUrl":"https://api.example.invalid/v1/deploy/x","apiType":"POST","bodyFormat":"form","body":"a=1","header":[{"key":"Content-Type","value":"application/json"}]}`, "header[0].value"},
		{"body-both-sources", `{"apiUrl":"https://api.example.invalid/v1/deploy/x","apiType":"POST","bodyFormat":"json","body":"{\"a\":1}","bodyFields":[{"key":"a","type":"number","value":1}]}`, "body"},
		{"body-get-disallowed", `{"apiUrl":"https://api.example.invalid/v1/a","apiType":"GET","bodyFormat":"raw","body":"hello"}`, "body"},
		{"body-invalid-json", `{"apiUrl":"https://api.example.invalid/v1/deploy/x","apiType":"POST","bodyFormat":"json","body":"{bad ` + sentinel + `"}`, "body"},
		{"body-json-secret-key", `{"apiUrl":"https://api.example.invalid/v1/deploy/x","apiType":"POST","bodyFormat":"json","body":"{\"password\":\"` + sentinel + `\"}"}`, "body"},
		{"body-form-bad-escape", `{"apiUrl":"https://api.example.invalid/v1/deploy/x","apiType":"POST","bodyFormat":"form","body":"a=%ZZ` + sentinel + `"}`, "body"},
		{"bodyField-dup-key", `{"apiUrl":"https://api.example.invalid/v1/deploy/x","apiType":"POST","bodyFormat":"json","bodyFields":[{"key":"k","type":"string","value":"a"},{"key":"k","type":"string","value":"b"}]}`, "bodyFields[1].key"},
		{"bodyField-cred-key", `{"apiUrl":"https://api.example.invalid/v1/deploy/x","apiType":"POST","bodyFormat":"json","bodyFields":[{"key":"password","type":"string","value":"` + sentinel + `"}]}`, "bodyFields[0].key"},
		{"bodyField-bool-string", `{"apiUrl":"https://api.example.invalid/v1/deploy/x","apiType":"POST","bodyFormat":"json","bodyFields":[{"key":"flag","type":"boolean","value":"false"}]}`, "bodyFields[0].value"},
		{"bodyField-num-string", `{"apiUrl":"https://api.example.invalid/v1/deploy/x","apiType":"POST","bodyFormat":"json","bodyFields":[{"key":"cnt","type":"number","value":"12"}]}`, "bodyFields[0].value"},
		{"bodyField-ref-bad", `{"apiUrl":"https://api.example.invalid/v1/deploy/x","apiType":"POST","bodyFormat":"json","bodyFields":[{"key":"v","type":"ref","value":"` + sentinel + `"}]}`, "bodyFields[0].value"},
		{"receiveParam-dup", `{"apiUrl":"https://api.example.invalid/v1/a","apiType":"GET","receiveParams":[{"key":"env","value":"a"},{"key":"env","value":"b"}]}`, "receiveParams[1].key"},
		{"receiveParam-secret-val", `{"apiUrl":"https://api.example.invalid/v1/a","apiType":"GET","receiveParams":[{"key":"note","value":"Bearer ` + sentinel + `"}]}`, "receiveParams[0].value"},
		{"successTexts-blank", `{"apiUrl":"https://api.example.invalid/v1/a","apiType":"GET","successTexts":["   "]}`, "successTexts[0]"},
		{"successTexts-dup", `{"apiUrl":"https://api.example.invalid/v1/a","apiType":"GET","successTexts":["ok","ok"]}`, "successTexts[1]"},
		{"outParam-empty-path", `{"apiUrl":"https://api.example.invalid/v1/a","apiType":"GET","outParam":"res::"}`, "outParam"},
		{"outParam-dup-key", `{"apiUrl":"https://api.example.invalid/v1/a","apiType":"GET","outParam":"res::data.a, res::data.b"}`, "outParam"},
		{"outParam-unclosed-quote", `{"apiUrl":"https://api.example.invalid/v1/a","apiType":"GET","outParam":"res::data.'` + sentinel + `"}`, "outParam"},
		{"timeout-over-300", `{"apiUrl":"https://api.example.invalid/v1/a","apiType":"GET","timeoutSeconds":301}`, "timeoutSeconds"},
	} {
		var fe httpx.FieldErrors
		if _, ok := apicall.ParseAndValidateStepInput(json.RawMessage(tc.raw), ctx, "", "", &fe); ok || !hasFieldError(&fe, tc.wantField) {
			t.Fatalf("%s: expected field error on %q, got ok=%v errs=%+v", tc.name, tc.wantField, ok, fe.List())
		}
		assertNoSecretEcho(t, &fe, sentinel)
	}

	// Oversized body (> 64 KiB) rejected cleanly without echo.
	bigBody := strings.Repeat("a", apicall.MaxStepBodyBytes+1)
	var feBig httpx.FieldErrors
	if _, ok := apicall.ValidateStepInput(apicall.StepInput{
		APIURL: "https://api.example.invalid/v1/deploy/x", Method: http.MethodPost, BodyFormat: apicall.BodyFormatRaw, Body: bigBody,
	}, ctx, "", "", &feBig); ok || !hasFieldError(&feBig, "body") {
		t.Fatalf("expected >64KiB body rejected, got %+v", feBig.List())
	}
}

// TestSendAPIStepContractStructuredProtectionAndFixedErrorPaths verifies r2
// hardening for #159 e1444:
//   - JSON bodies containing ${...} placeholders are still parsed structurally
//     and rejected when sensitive keys/values or invalid syntax appear;
//   - form-encoded bodies, raw bodies, and URL query strings reject sensitive
//     keys (including percent-encoded/dynamic keys) and inline secret values;
//   - unknown, credential-like, and duplicate unknown JSON keys are reported on
//     fixed container paths without echoing raw key names;
//   - failed ParseStepInput / ValidateStepInput / ParseAndValidateStepInput
//     return zero-value outputs that never retain rejected raw input.
func TestSendAPIStepContractStructuredProtectionAndFixedErrorPaths(t *testing.T) {
	const marker = "SYNTHETIC_CHECK_R2_MARKER"
	const prefix = "steps[0].config"
	ctx := apicall.ValidationContext{
		EnvID:            "main",
		AppID:            "app-alpha",
		Rules:            syntheticRules(),
		AllowTemplateURL: true,
	}

	// 1. Positive control: ordinary JSON + template JSON + ordinary form + ordinary query.
	for _, tc := range []struct {
		name   string
		format string
		body   string
		query  string
	}{
		{"ordinary-json-query", "json", `{"text":"ok"}`, "?index=2"},
		{"templated-json-safe", "json", `{"title":"${title}","count":${retries}}`, "?env=${targetEnv}"},
		{"ordinary-form-safe", "form", "title=${title}&index=2", ""},
		{"ordinary-raw-safe", "raw", "status=ok&index=2", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := apicall.StepInput{
				Method:     http.MethodPost,
				APIURL:     "https://api.example.invalid/v1/deploy/run" + tc.query,
				BodyFormat: tc.format,
				Body:       tc.body,
			}
			raw, _ := json.Marshal(in)
			var fe httpx.FieldErrors
			norm, ok := apicall.ParseAndValidateStepInput(raw, ctx, prefix, "", &fe)
			if !ok || fe.Any() || norm.Method != http.MethodPost {
				t.Fatalf("%s: expected pass, got ok=%v errs=%+v norm=%+v", tc.name, ok, fe.List(), norm)
			}
		})
	}

	// 2. Negative cases: MUST reject on exact fixed field, retain ZERO marker in norm, echo ZERO marker in errors.
	for _, tc := range []struct {
		name      string
		format    string
		body      string
		query     string
		wantField string
	}{
		{"json-fixed-sensitive", "json", `{"password":"` + marker + `"}`, "", "body"},
		{"json-template-and-literal-sensitive", "json", `{"title":"${title}","password":"` + marker + `"}`, "", "body"},
		{"json-template-unquoted-sensitive", "json", `{"count":${n},"apiKey":"` + marker + `"}`, "", "body"},
		{"json-template-malformed", "json", `{"title":"${title}", "broken": "` + marker + `"`, "", "body"},
		{"json-dup-key-secret-smuggle", "json", `{"note":"Bearer ` + marker + `","note":"ok"}`, "", "body"},
		{"json-trailing-secret-smuggle", "json", `{"ok":1}{"password":"` + marker + `"}`, "", "body"},
		{"form-sensitive-literal", "form", "password=" + marker, "", "body"},
		{"form-template-and-sensitive", "form", "title=${title}&password=" + marker, "", "body"},
		{"form-percent-encoded-key", "form", "%70assword=" + marker, "", "body"},
		{"form-dynamic-key-unverifiable", "form", "${dynKey}=" + marker, "", "body"},
		{"form-semicolon-invalid", "form", "a=1;password=" + marker, "", "body"},
		{"form-bad-escape-with-template", "form", "title=${title}&bad=%ZZ" + marker, "", "body"},
		{"raw-form-sensitive", "raw", "password=" + marker, "", "body"},
		{"raw-json-template-sensitive", "raw", `{"title":"${title}","password":"` + marker + `"}`, "", "body"},
		{"url-query-sensitive", "none", "", "?password=" + marker, "apiUrl"},
		{"url-query-percent-encoded-key", "none", "", "?%70assword=" + marker, "apiUrl"},
		{"url-query-dynamic-key", "none", "", "?${k}=" + marker, "apiUrl"},
		{"url-query-bad-escape", "none", "", "?a=%ZZ" + marker, "apiUrl"},
		{"url-query-bearer-val", "none", "", "?note=Bearer%20" + marker, "apiUrl"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := apicall.StepInput{
				Method:     http.MethodPost,
				APIURL:     "https://api.example.invalid/v1/deploy/run" + tc.query,
				BodyFormat: tc.format,
				Body:       tc.body,
			}
			raw, _ := json.Marshal(in)
			var fe httpx.FieldErrors
			norm, ok := apicall.ParseAndValidateStepInput(raw, ctx, prefix, "", &fe)
			outBytes, _ := json.Marshal(norm)
			errBytes, _ := json.Marshal(fe.List())
			if ok {
				t.Fatalf("%s: expected rejection, got accepted norm=%s", tc.name, string(outBytes))
			}
			if !hasFieldError(&fe, prefix+"."+tc.wantField) {
				t.Fatalf("%s: expected field error on %q, got %s", tc.name, prefix+"."+tc.wantField, string(errBytes))
			}
			if strings.Contains(string(outBytes), marker) {
				t.Fatalf("%s: failed norm retained raw marker: %s", tc.name, string(outBytes))
			}
			if strings.Contains(string(errBytes), marker) {
				t.Fatalf("%s: G05 error echoed raw marker: %s", tc.name, string(errBytes))
			}
		})
	}

	// 3. Unknown, credential-like, repeated unknown, and nested unknown keys MUST use fixed container path with zero echo and zero parsed output.
	for _, tc := range []struct {
		name      string
		raw       string
		wantField string
	}{
		{"top-unknown-key", `{"` + marker + `":1}`, prefix},
		{"top-repeated-unknown-key", `{"` + marker + `":1,"` + marker + `":2}`, prefix},
		{"top-credential-unknown-key", `{"password_` + marker + `":"1"}`, prefix},
		{"nested-header-unknown-key", `{"apiUrl":"https://api.example.invalid/v1/a","apiType":"GET","header":[{"key":"X-A","value":"1","` + marker + `":"x"}]}`, prefix + ".header[0]"},
		{"nested-header-dup-unknown-key", `{"apiUrl":"https://api.example.invalid/v1/a","apiType":"GET","header":[{"key":"X-A","value":"1","` + marker + `":"1","` + marker + `":"2"}]}`, prefix + ".header[0]"},
		{"nested-param-unknown-key", `{"apiUrl":"https://api.example.invalid/v1/a","apiType":"GET","receiveParams":[{"key":"a","value":"1","` + marker + `":"x"}]}`, prefix + ".receiveParams[0]"},
		{"nested-bodyField-unknown-key", `{"apiUrl":"https://api.example.invalid/v1/a","apiType":"POST","bodyFields":[{"key":"a","type":"string","value":"1","` + marker + `":"x"}]}`, prefix + ".bodyFields[0]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var fe httpx.FieldErrors
			parsed, ok := apicall.ParseStepInput(json.RawMessage(tc.raw), prefix, "", &fe)
			parsedBytes, _ := json.Marshal(parsed)
			errBytes, _ := json.Marshal(fe.List())
			if ok || !fe.Any() {
				t.Fatalf("%s: expected rejection, got ok=%v errs=%s", tc.name, ok, string(errBytes))
			}
			if !hasFieldError(&fe, tc.wantField) {
				t.Fatalf("%s: expected fixed field path %q, got %s", tc.name, tc.wantField, string(errBytes))
			}
			if strings.Contains(string(errBytes), marker) {
				t.Fatalf("%s: error echoed unknown key marker: %s", tc.name, string(errBytes))
			}
			if strings.Contains(string(parsedBytes), "example.invalid") || strings.Contains(string(parsedBytes), marker) {
				t.Fatalf("%s: failed ParseStepInput retained partial output: %s", tc.name, string(parsedBytes))
			}
		})
	}
}

func doAPICallJSON(t *testing.T, h http.Handler, method, path string, body any, cookie *http.Cookie, wantStatus int, dst any) []byte {
	t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != wantStatus {
		t.Fatalf("%s %s: HTTP %d want %d; body=%s", method, path, rec.Code, wantStatus, rec.Body.String())
	}
	if dst != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), dst); err != nil {
			t.Fatalf("decode %s: %v", rec.Body.String(), err)
		}
	}
	return rec.Body.Bytes()
}

// TestSendAPIStepContractMatchesRealPostgresAPICallRules verifies the pure
// contract validator against REAL environment-scoped rules persisted in
// PostgreSQL 16 (via POST/GET /api/v1/environments/{project}/api-call-rules and
// ListAPICallRulesTx / MatchAPICallRuleTx / ValidateSendAPIStepRuleAtSaveTx)
// with purely synthetic RFC 2606 .invalid addresses and zero external access.
func TestSendAPIStepContractMatchesRealPostgresAPICallRules(t *testing.T) {
	ctx := context.Background()
	dsn := testkit.PostgresDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const adminPass = "APICall159-Admin!2026"
	srv, err := app.New(ctx, db, app.Options{
		AdminPassword:  adminPass,
		EnvironmentDSN: dsn,
		Delivery:       delivwire.Options{CredentialKey: strings.Repeat("7c", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	h := srv.Handler(nil)
	rawLogin, _ := json.Marshal(map[string]string{"username": "admin", "password": adminPass})
	loginReq := httptest.NewRequest(http.MethodPost, "/api/v1/login", bytes.NewReader(rawLogin))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	h.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("admin login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	var adminCookie *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == httpx.SessionCookieName {
			adminCookie = c
		}
	}
	if adminCookie == nil {
		t.Fatal("missing admin session cookie")
	}

	// Create second isolated environment env-beta.
	var envBeta struct {
		ID string `json:"id"`
	}
	doAPICallJSON(t, h, http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name":      "apicall-beta-159",
		"class":     "staging",
		"stageRoot": filepath.Join(t.TempDir(), "stage-beta"),
	}, adminCookie, http.StatusCreated, &envBeta)

	// Create real rules in main (all 4 auth types + nested path prefixes) and one rule in env-beta.
	const bearerSecret = "synthetic-bearer-token-159"
	const basicPass = "synthetic-basic-pass-159"
	const hmacSecret = "synthetic-hmac-secret-159"

	var mainRoot, mainDeploy, mainBasic, mainHMAC, betaRule apicall.APICallRule
	doAPICallJSON(t, h, http.MethodPost, "/api/v1/environments/main/api-call-rules", map[string]any{
		"name":        "a-main-root",
		"httpsPrefix": "https://api.example.invalid/v1",
		"authType":    "none",
	}, adminCookie, http.StatusCreated, &mainRoot)
	doAPICallJSON(t, h, http.MethodPost, "/api/v1/environments/main/api-call-rules", map[string]any{
		"name":        "b-main-deploy",
		"httpsPrefix": "https://api.example.invalid/v1/deploy",
		"authType":    "bearer",
		"credentials": map[string]any{"token": bearerSecret},
	}, adminCookie, http.StatusCreated, &mainDeploy)
	doAPICallJSON(t, h, http.MethodPost, "/api/v1/environments/main/api-call-rules", map[string]any{
		"name":        "c-main-basic",
		"httpsPrefix": "https://basic.example.invalid/ops",
		"authType":    "basic",
		"credentials": map[string]any{"username": "svc-bot", "password": basicPass},
	}, adminCookie, http.StatusCreated, &mainBasic)
	doAPICallJSON(t, h, http.MethodPost, "/api/v1/environments/main/api-call-rules", map[string]any{
		"name":        "d-main-hmac",
		"httpsPrefix": "https://hmac.example.invalid/hooks",
		"authType":    "hmac_sha256",
		"credentials": map[string]any{"secret": hmacSecret},
	}, adminCookie, http.StatusCreated, &mainHMAC)
	doAPICallJSON(t, h, http.MethodPost, "/api/v1/environments/"+envBeta.ID+"/api-call-rules", map[string]any{
		"name":        "beta-only",
		"httpsPrefix": "https://beta.example.invalid/v1",
		"authType":    "none",
	}, adminCookie, http.StatusCreated, &betaRule)

	// Read back via real HTTP GET endpoint — verify secrets never leak.
	var listMain struct {
		Items []apicall.APICallRule `json:"items"`
	}
	rawList := doAPICallJSON(t, h, http.MethodGet, "/api/v1/environments/main/api-call-rules", nil, adminCookie, http.StatusOK, &listMain)
	for _, secret := range []string{bearerSecret, basicPass, hmacSecret} {
		if strings.Contains(string(rawList), secret) {
			t.Fatalf("GET api-call-rules leaked secret %q", secret)
		}
	}
	if len(listMain.Items) != 4 {
		t.Fatalf("expected 4 rules in main, got %d", len(listMain.Items))
	}

	mainEnv, err := srv.OpenEnvironment(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	mainAppID := mainEnv.LegacyAppID()

	// Also seed a damaged rule row in main with auth_type='bearer' and empty credentials_encrypted to verify fail-closed guard.
	if _, err := mainEnv.DB.ExecContext(ctx, `INSERT INTO env_api_call_rules(id, app_id, name, https_prefix, auth_type, credentials_encrypted, created_by, updated_by)
		VALUES ('rule-empty-cred-159', $1, 'e-missing-cred', 'https://nocred.example.invalid/v1', 'bearer', '', 'admin', 'admin')`, mainAppID); err != nil {
		t.Fatalf("seed empty-cred rule: %v", err)
	}

	tx, err := mainEnv.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()

	dbRules, err := apicall.ListAPICallRulesTx(ctx, tx, mainAppID)
	if err != nil {
		t.Fatalf("ListAPICallRulesTx: %v", err)
	}
	if len(dbRules) != 5 {
		t.Fatalf("expected 5 rules from ListAPICallRulesTx, got %d", len(dbRules))
	}

	// 1-to-1 parity check: pure MatchRuleForTarget vs real MatchAPICallRuleTx (concrete URLs)
	// and ValidateSendAPIStepRuleAtSaveTx (templated URLs).
	for _, tc := range []struct {
		url         string
		wantMatched bool
		wantRuleID  string
	}{
		{"https://api.example.invalid/v1/status", true, mainRoot.ID},
		{"https://api.example.invalid/v1/deploy/run", true, mainDeploy.ID},
		{"https://api.example.invalid/v1/deploy-evil/run", true, mainRoot.ID}, // segment boundary: falls back to /v1, NOT /v1/deploy
		{"https://basic.example.invalid/ops/check", true, mainBasic.ID},
		{"https://hmac.example.invalid/hooks/notify", true, mainHMAC.ID},
		{"https://beta.example.invalid/v1/status", false, ""},     // env-beta rule isolated from main
		{"https://api.example.invalid:8443/v1/status", false, ""}, // port mismatch
		{"https://unknown.example.invalid/v1/status", false, ""},  // unregistered host
	} {
		dbRule, dbMatched, err := apicall.MatchAPICallRuleTx(ctx, tx, mainAppID, tc.url)
		if err != nil {
			t.Fatalf("MatchAPICallRuleTx(%s): %v", tc.url, err)
		}
		pureRule, pureMatched, _ := apicall.MatchRuleForTarget(dbRules, mainAppID, tc.url, false)
		if dbMatched != tc.wantMatched || pureMatched != dbMatched {
			t.Fatalf("url %s match mismatch: want=%v db=%v pure=%v", tc.url, tc.wantMatched, dbMatched, pureMatched)
		}
		if dbMatched && (dbRule.ID != tc.wantRuleID || pureRule.ID != dbRule.ID) {
			t.Fatalf("url %s rule mismatch: want=%s db=%s pure=%s", tc.url, tc.wantRuleID, dbRule.ID, pureRule.ID)
		}
	}

	// Templated URL parity against real ValidateSendAPIStepRuleAtSaveTx.
	for _, tplCase := range []struct {
		url       string
		wantValid bool
		wantID    string
	}{
		{"https://api.example.invalid/v1/deploy/${jobId}", true, mainDeploy.ID},
		{"https://api.example.invalid/v1/deploy?job=${jobId}", true, mainDeploy.ID},
		{"https://api.example.invalid/v1/deploy-other/${jobId}", true, mainRoot.ID},
		{"https://beta.example.invalid/v1/${jobId}", false, ""},
		{"https://${host}/v1/deploy", false, ""},
	} {
		saveErr := apicall.ValidateSendAPIStepRuleAtSaveTx(ctx, tx, mainAppID, tplCase.url)
		pureRule, pureMatched, _ := apicall.MatchRuleForTarget(dbRules, mainAppID, tplCase.url, true)
		if (saveErr == nil) != tplCase.wantValid || pureMatched != tplCase.wantValid {
			t.Fatalf("template %s mismatch: want=%v saveErr=%v pureMatched=%v", tplCase.url, tplCase.wantValid, saveErr, pureMatched)
		}
		if tplCase.wantValid && (pureRule.ID != tplCase.wantID || !pureRule.PreMatch) {
			t.Fatalf("template %s rule mismatch: got %+v want id=%s", tplCase.url, pureRule, tplCase.wantID)
		}
	}

	// End-to-end ParseAndValidateStepInput with real DB rules + beta rule mixed in to verify app isolation & missing-cred guard.
	mixedRules := append(append([]apicall.APICallRule(nil), dbRules...), betaRule)
	valCtx := apicall.ValidationContext{
		EnvID:            "main",
		AppID:            mainAppID,
		Rules:            mixedRules,
		AllowTemplateURL: true,
	}
	var feOK httpx.FieldErrors
	norm, ok := apicall.ParseAndValidateStepInput(json.RawMessage(`{
		"apiUrl": "https://hmac.example.invalid/hooks/${eventId}",
		"apiType": "POST",
		"authType": "hmac_sha256",
		"bodyFormat": "json",
		"bodyFields": [{"key": "event", "type": "string", "value": "deploy_done"}],
		"timeoutSeconds": 15,
		"successCode": "200",
		"outParam": "receiptId::data.id"
	}`), valCtx, "steps[0].config", "第 1 步", &feOK)
	if !ok || feOK.Any() || norm.Rule.ID != mainHMAC.ID || !norm.Rule.HasCredentials {
		t.Fatalf("expected valid HMAC step against real PG rule, got ok=%v norm=%+v errs=%+v", ok, norm, feOK.List())
	}

	// Real DB rule with empty credentials_encrypted MUST be blocked on authType.
	var feNoCred httpx.FieldErrors
	if _, ok := apicall.ParseAndValidateStepInput(json.RawMessage(`{
		"apiUrl": "https://nocred.example.invalid/v1/trigger",
		"apiType": "POST"
	}`), valCtx, "steps[0].config", "第 1 步", &feNoCred); ok || !hasFieldError(&feNoCred, "steps[0].config.authType") {
		t.Fatalf("expected empty-credential DB rule rejected on steps[0].config.authType, got %+v", feNoCred.List())
	}

	// Beta rule mixed into main ValidationContext MUST NOT match main.
	var feBetaLeak httpx.FieldErrors
	if _, ok := apicall.ParseAndValidateStepInput(json.RawMessage(`{
		"apiUrl": "https://beta.example.invalid/v1/ping",
		"apiType": "GET"
	}`), valCtx, "steps[0].config", "第 1 步", &feBetaLeak); ok || !hasFieldError(&feBetaLeak, "steps[0].config.apiUrl") {
		t.Fatalf("expected env-beta rule rejected in main context, got %+v", feBetaLeak.List())
	}
}
