package jobsapi_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"hiops/internal/audit"
	"hiops/internal/delivery/workflow"
	"hiops/internal/openapi"
	"hiops/internal/ops/jobsapi"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"hiops/internal/app"
	delivwire "hiops/internal/delivery/wire"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/testkit"
)

type g05ErrorEnvelope struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Details struct {
			Fields          []httpx.FieldError `json:"fields"`
			EnvironmentName string             `json:"environmentName"`
		} `json:"details"`
	} `json:"error"`
}

type opsDBSnapshot struct {
	Runs    int
	Steps   int
	Targets int
	Audits  int
}

func snapshotOpsDB(t *testing.T, ctx context.Context, db *sql.DB) opsDBSnapshot {
	t.Helper()
	var s opsDBSnapshot
	if err := db.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM exec_runs),
		(SELECT COUNT(*) FROM exec_steps),
		(SELECT COUNT(*) FROM exec_targets),
		(SELECT COUNT(*) FROM audit_env_events WHERE action LIKE 'ops.%')`).Scan(&s.Runs, &s.Steps, &s.Targets, &s.Audits); err != nil {
		t.Fatalf("snapshot ops DB: %v", err)
	}
	return s
}

func doRawOpsPost(t *testing.T, h http.Handler, path, rawBody string, cookie *http.Cookie, headers map[string]string) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(rawBody))
	req.Header.Set("Content-Type", "application/json")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func assertG05Validation(t *testing.T, label string, code int, body []byte, wantFields []string, forbiddenEcho ...string) {
	t.Helper()
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("%s: HTTP %d, want 422 (body=%s)", label, code, string(body))
	}
	var env g05ErrorEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("%s: decode error envelope: %v (body=%s)", label, err, string(body))
	}
	if env.Error.Code != httpx.ErrCodeValidationFailed {
		t.Fatalf("%s: error.code = %q, want %q (body=%s)", label, env.Error.Code, httpx.ErrCodeValidationFailed, string(body))
	}
	if strings.TrimSpace(env.Error.Message) == "" {
		t.Fatalf("%s: empty error.message (body=%s)", label, string(body))
	}
	gotFields := make([]string, 0, len(env.Error.Details.Fields))
	for _, f := range env.Error.Details.Fields {
		if strings.TrimSpace(f.Field) == "" || strings.TrimSpace(f.Message) == "" {
			t.Fatalf("%s: blank field or message in details.fields: %+v", label, env.Error.Details.Fields)
		}
		gotFields = append(gotFields, f.Field)
	}
	if !slices.Equal(gotFields, wantFields) {
		t.Fatalf("%s: details.fields = %v, want %v (body=%s)", label, gotFields, wantFields, string(body))
	}
	rawText := string(body)
	for _, secret := range forbiddenEcho {
		if secret != "" && strings.Contains(rawText, secret) {
			t.Fatalf("%s: error response echoed sensitive input %q (body=%s)", label, secret, rawText)
		}
	}
}

// TestOpsJobsG05FieldErrorsZeroWriteAndReplayPostgres verifies E/G05 across all three ops job
// creation endpoints (file-dispatch, commands, file-collect):
//   - HTTP 422 VALIDATION_FAILED with exact details.fields for missing, blank, malformed, and wrong-type inputs
//   - Zero user-content/secret echoing in error envelopes
//   - Zero DB writes (exec_runs, exec_steps, exec_targets, audit_env_events) on rejected requests
//   - Auth (401/403) precedes input validation; production confirm (production_confirm_required) preserved
//   - Unknown and duplicate fields fail before admission. Valid submissions can be replayed.
func TestOpsJobsG05FieldErrorsZeroWriteAndReplayPostgres(t *testing.T) {
	ctx := context.Background()
	dsn := testkit.PostgresDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const adminPass = "OpsG05-Admin!2026"
	srv, err := app.New(ctx, db, app.Options{
		AdminPassword: adminPass,
		DSN:           dsn,
		Delivery:      delivwire.Options{CredentialKey: strings.Repeat("7c", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}

	h := srv.Handler(nil)
	admin := loginOpsUser(t, h, "admin", adminPass)
	viewer := createOpsMember(t, h, admin, "main", "ops-g05-viewer", "只读成员", "ViewerPass!2026", "read")

	const (
		secretContent = "6aab73c1aab7de3342e21dddf77b0a60"
		secretUser    = "G05-SECRET-USER-DO-NOT-ECHO"
		secretGroup   = "G05-SECRET-GROUP-DO-NOT-ECHO"
		secretName    = "G05-SECRET-NAME-DO-NOT-ECHO"
		secretDigest  = "G05-SECRET-DIGEST-DO-NOT-ECHO"
		secretScript  = "G05-SECRET-SCRIPT-DO-NOT-ECHO"
		secretRaw     = "G05-SECRET-RAW-JSON-DO-NOT-ECHO"
	)

	dispatchURL := "/api/v1/environments/main/ops/file-dispatch"
	commandsURL := "/api/v1/environments/main/ops/commands"
	collectURL := "/api/v1/environments/main/ops/file-collect"

	before := snapshotOpsDB(t, ctx, db)

	// 1. Auth (401/403) must still run before input validation even on empty invalid JSON.
	for _, ep := range []struct {
		name string
		url  string
	}{
		{"file-dispatch", dispatchURL},
		{"commands", commandsURL},
		{"file-collect", collectURL},
	} {
		if code, body := doRawOpsPost(t, h, ep.url, `{}`, nil, nil); code != http.StatusUnauthorized {
			t.Fatalf("%s anonymous empty body: HTTP %d, want 401 (body=%s)", ep.name, code, string(body))
		}
		if code, body := doRawOpsPost(t, h, ep.url, `{}`, viewer, nil); code != http.StatusForbidden {
			t.Fatalf("%s viewer empty body: HTTP %d, want 403 (body=%s)", ep.name, code, string(body))
		}
	}

	// 2. Field-level 422 VALIDATION_FAILED across all three endpoints (missing, blank, malformed, wrong types, no echo).
	type invalidCase struct {
		name       string
		url        string
		rawBody    string
		wantFields []string
	}
	cases := []invalidCase{
		// --- file-dispatch ---
		{"dispatch-missing-both", dispatchURL, `{"name":"` + secretName + `","uploadId":"` + secretContent + `","executeUser":"` + secretUser + `","group":"` + secretGroup + `"}`, []string{"hosts", "path"}},
		{"dispatch-empty-hosts", dispatchURL, `{"hosts":[],"path":"/opt/sample/a.conf","uploadId":"` + secretContent + `"}`, []string{"hosts"}},
		{"dispatch-null-hosts", dispatchURL, `{"hosts":null,"path":"/opt/sample/a.conf"}`, []string{"hosts"}},
		{"dispatch-all-blank-hosts", dispatchURL, `{"hosts":["   ","\t\n"],"path":"/opt/sample/a.conf","uploadId":"` + secretContent + `"}`, []string{"hosts"}},
		{"dispatch-mixed-blank-hosts", dispatchURL, `{"hosts":["sample-host-1","   "],"path":"/opt/sample/a.conf","uploadId":"` + secretContent + `"}`, []string{"hosts"}},
		{"dispatch-null-element-hosts", dispatchURL, `{"hosts":["sample-host-1",null],"uploadId":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","path":"/opt/sample/a.conf"}`, []string{"hosts"}},
		{"dispatch-missing-path", dispatchURL, `{"hosts":["sample-host-1"],"uploadId":"` + secretContent + `"}`, []string{"path"}},
		{"dispatch-blank-path", dispatchURL, `{"hosts":["sample-host-1"],"path":"  \t\n ","uploadId":"` + secretContent + `"}`, []string{"path"}},
		{"dispatch-mixed-blank-hosts-and-path", dispatchURL, `{"hosts":["sample-host-1",""],"path":"   ","uploadId":"` + secretContent + `","executeUser":"` + secretUser + `"}`, []string{"hosts", "path"}},
		{"dispatch-malformed-json", dispatchURL, `{bad-json-` + secretRaw, []string{"body"}},
		{"dispatch-empty-body", dispatchURL, ``, []string{"body"}},
		{"dispatch-null-body", dispatchURL, `null`, []string{"body"}},
		{"dispatch-array-body", dispatchURL, `["` + secretRaw + `"]`, []string{"body"}},
		{"dispatch-trailing-tokens", dispatchURL, `{"hosts":["h1"],"path":"/tmp/a"}{"extra":"` + secretRaw + `"}`, []string{"body"}},
		{"dispatch-wrong-type-hosts", dispatchURL, `{"hosts":"` + secretRaw + `","path":"/tmp/a"}`, []string{"hosts"}},
		{"dispatch-wrong-type-hosts-elem", dispatchURL, `{"hosts":["h1",123],"path":"/tmp/a"}`, []string{"hosts"}},
		{"dispatch-wrong-type-path", dispatchURL, `{"hosts":["h1"],"path":12345}`, []string{"path"}},
		{"dispatch-wrong-type-mode", dispatchURL, `{"hosts":["h1"],"path":"/tmp/a","mode":"` + secretRaw + `"}`, []string{"mode"}},
		{"dispatch-wrong-type-policy", dispatchURL, `{"hosts":["h1"],"path":"/tmp/a","policy":{"retryCount":"` + secretRaw + `"}}`, []string{"policy.retryCount"}},

		// --- commands ---
		{"commands-missing-both", commandsURL, `{"name":"` + secretName + `","scriptName":"` + secretScript + `","executeUser":"` + secretUser + `"}`, []string{"hosts", "scriptId", "scriptDigest", "scriptType"}},
		{"commands-empty-hosts", commandsURL, `{"hosts":[],"scriptDigest":"` + secretDigest + `","scriptName":"` + secretScript + `"}`, []string{"hosts", "scriptId", "scriptType"}},
		{"commands-null-hosts", commandsURL, `{"hosts":null,"scriptDigest":"` + secretDigest + `"}`, []string{"hosts"}},
		{"commands-all-blank-hosts", commandsURL, `{"hosts":["   ","\t"],"scriptDigest":"` + secretDigest + `"}`, []string{"hosts", "scriptId", "scriptName", "scriptType"}},
		{"commands-mixed-blank-hosts", commandsURL, `{"hosts":["sample-host-1","  "],"scriptDigest":"` + secretDigest + `"}`, []string{"hosts", "scriptId", "scriptName", "scriptType"}},
		{"commands-missing-digest", commandsURL, `{"hosts":["sample-host-1"],"scriptName":"` + secretScript + `","executeUser":"` + secretUser + `"}`, []string{"scriptId", "scriptDigest", "scriptType"}},
		{"commands-blank-digest", commandsURL, `{"hosts":["sample-host-1"],"scriptDigest":"  \t\n ","scriptName":"` + secretScript + `"}`, []string{"scriptId", "scriptDigest", "scriptType"}},
		{"commands-blank-both", commandsURL, `{"hosts":["   "],"scriptDigest":"   ","name":"` + secretName + `","scriptName":"` + secretScript + `","executeUser":"` + secretUser + `"}`, []string{"hosts", "scriptId", "scriptDigest", "scriptType"}},
		{"commands-malformed-json", commandsURL, `{bad-json-` + secretRaw, []string{"body"}},
		{"commands-empty-body", commandsURL, ``, []string{"body"}},
		{"commands-null-body", commandsURL, `null`, []string{"body"}},
		{"commands-trailing-tokens", commandsURL, `{"hosts":["h1"],"scriptDigest":"abc"}{"extra":"` + secretRaw + `"}`, []string{"body"}},
		{"commands-wrong-type-hosts", commandsURL, `{"hosts":"` + secretRaw + `","scriptDigest":"abc"}`, []string{"hosts"}},
		{"commands-wrong-type-digest", commandsURL, `{"hosts":["h1"],"scriptDigest":12345}`, []string{"scriptDigest"}},
		{"commands-wrong-type-timeout", commandsURL, `{"hosts":["h1"],"scriptDigest":"abc","timeout":"` + secretRaw + `"}`, []string{"timeout"}},
		{"commands-wrong-type-policy", commandsURL, `{"hosts":["h1"],"scriptDigest":"abc","policy":{"retryCount":"` + secretRaw + `"}}`, []string{"policy.retryCount"}},

		// --- file-collect ---
		{"collect-missing-both", collectURL, `{"name":"` + secretName + `"}`, []string{"hosts", "path"}},
		{"collect-empty-hosts", collectURL, `{"hosts":[],"path":"/opt/hiops/files/sample.log","name":"` + secretName + `"}`, []string{"hosts"}},
		{"collect-null-hosts", collectURL, `{"hosts":null,"path":"/opt/hiops/files/sample.log"}`, []string{"hosts"}},
		{"collect-all-blank-hosts", collectURL, `{"hosts":["   "],"path":"/opt/hiops/files/sample.log"}`, []string{"hosts"}},
		{"collect-mixed-blank-hosts", collectURL, `{"hosts":["sample-host-1"," "],"path":"/opt/hiops/files/sample.log"}`, []string{"hosts"}},
		{"collect-malformed-host", collectURL, `{"hosts":["sample-host-1\n","  "],"path":"/opt/hiops/files/sample.log"}`, []string{"hosts"}},
		{"collect-missing-path", collectURL, `{"hosts":["sample-host-1"],"name":"` + secretName + `"}`, []string{"path"}},
		{"collect-blank-path", collectURL, `{"hosts":["sample-host-1"],"path":"   \t ","name":"` + secretName + `"}`, []string{"path"}},
		{"collect-mixed-blank-both", collectURL, `{"hosts":["sample-host-1",""],"path":"   ","name":"` + secretName + `"}`, []string{"hosts", "path"}},
		{"collect-invalid-both", collectURL, `{"hosts":["a","a"],"path":"/var/log/sample.log"}`, []string{"hosts", "path"}},
		{"collect-malformed-json", collectURL, `{bad-json-` + secretRaw, []string{"body"}},
		{"collect-empty-body", collectURL, ``, []string{"body"}},
		{"collect-null-body", collectURL, `null`, []string{"body"}},
		{"collect-trailing-tokens", collectURL, `{"hosts":["h1"],"path":"/var/log/a.log"}{"extra":"` + secretRaw + `"}`, []string{"body"}},
		{"collect-wrong-type-hosts", collectURL, `{"hosts":"` + secretRaw + `","path":"/var/log/a.log"}`, []string{"hosts"}},
		{"collect-wrong-type-path", collectURL, `{"hosts":["h1"],"path":12345}`, []string{"path"}},
		{"dispatch-unknown", dispatchURL, `{"hosts":["h1"],"path":"/tmp/a","legacyExtra":"` + secretRaw + `"}`, []string{"body"}},
		{"dispatch-false-null", dispatchURL, `{"hosts":["h1"],"path":"/tmp/a","backup":null}`, []string{"backup"}},
		{"commands-duplicated", commandsURL, `{"hosts":["h1"],"h\u006fsts":["h2"],"scriptDigest":"abc"}`, []string{"hosts"}},
		{"commands-unknown-policy", commandsURL, `{"hosts":["h1"],"scriptDigest":"abc","policy":{"timeout":1}}`, []string{"policy"}},
		{"commands-repeated-policy", commandsURL, `{"policy":{"retryCount":1,"retryCount":2}}`, []string{"policy"}},
		{"commands-case", commandsURL, `{"HOSTS":["h1"],"scriptDigest":"abc"}`, []string{"body"}},
		{"commands-utf16", commandsURL, `{"hosts":["h1"],"scriptDigest":"abc","name":"\ud800"}`, []string{"body"}},
		{"collect-old-account", collectURL, `{"hosts":["h1"],"path":"/opt/hiops/files/x","executeUser":"` + secretUser + `"}`, []string{"body"}},
		{"collect-duplicate", collectURL, `{"hosts":["h1"],"path":"/opt/hiops/files/x","tailBytes":4,"tailBytes":12}`, []string{"tailBytes"}},
	}

	for _, tc := range cases {
		code, body := doRawOpsPost(t, h, tc.url, tc.rawBody, admin, map[string]string{httpx.IdempotencyKeyHeader: tc.name})
		assertG05Validation(t, tc.name, code, body, tc.wantFields,
			secretContent, secretUser, secretGroup, secretName, secretDigest, secretScript, secretRaw,
		)
	}

	// Verify ZERO DB writes across all rejected requests.
	if afterInvalid := snapshotOpsDB(t, ctx, db); afterInvalid != before {
		t.Fatalf("rejected G05 requests mutated DB: before=%+v after=%+v", before, afterInvalid)
	}

	// 3. Production environment confirmation behavior preserved (G05 field errors run before confirm;
	//    valid fields without confirmEnvironment still return production_confirm_required; valid confirm succeeds).
	var prodEnv struct {
		ID string `json:"id"`
	}
	doOpsJSON(t, h, http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name":  "G05验证生产环境",
		"class": "production",
	}, admin, nil, http.StatusCreated, &prodEnv)

	prodBefore := snapshotOpsDB(t, ctx, db)
	code, body := doRawOpsPost(t, h, "/api/v1/environments/"+prodEnv.ID+"/ops/file-dispatch", `{"hosts":[],"path":""}`, admin, map[string]string{httpx.IdempotencyKeyHeader: "check-invalid"})
	assertG05Validation(t, "prod-dispatch-missing-fields", code, body, []string{"hosts", "path", "uploadId"})

	code, body = doRawOpsPost(t, h, "/api/v1/environments/"+prodEnv.ID+"/ops/commands", `{"hosts":[],"scriptDigest":""}`, admin, map[string]string{httpx.IdempotencyKeyHeader: "prod-invalid"})
	assertG05Validation(t, "prod-commands-missing-fields", code, body, []string{"hosts", "scriptId", "scriptDigest", "scriptName", "scriptType"})
	prod := plainCommand(t, srv, prodEnv.ID)
	prod.Hosts = []string{"sample-prod-host"}

	for _, ep := range []struct {
		label string
		url   string
		body  any
	}{
		{"prod-dispatch-need-confirm", "/api/v1/environments/" + prodEnv.ID + "/ops/file-dispatch", map[string]any{
			"hosts": []string{"sample-prod-host"}, "path": "/opt/sample/prod.conf", "uploadId": secretContent,
		}},
		{"prod-commands-need-confirm", "/api/v1/environments/" + prodEnv.ID + "/ops/commands", prod},
	} {
		raw := doOpsJSON(t, h, http.MethodPost, ep.url, ep.body, admin, map[string]string{httpx.IdempotencyKeyHeader: ep.label}, http.StatusUnprocessableEntity, nil)
		var env g05ErrorEnvelope
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("%s decode: %v", ep.label, err)
		}
		if env.Error.Code != httpx.ErrCodeProductionConfirmRequired || env.Error.Details.EnvironmentName != "G05验证生产环境" {
			t.Fatalf("%s unexpected production confirm response: %s", ep.label, string(raw))
		}
	}
	if afterProdReject := snapshotOpsDB(t, ctx, db); afterProdReject != prodBefore {
		t.Fatalf("rejected production requests mutated DB: before=%+v after=%+v", prodBefore, afterProdReject)
	}

	// 4. Valid submissions and Idempotency-Key replay across all 3 endpoints.
	command := plainCommand(t, srv, "main")
	command.Hosts = []string{"sample-local-host-1"}
	for _, tc := range []struct {
		label   string
		url     string
		idemKey string
		body    any
	}{
		{
			label:   "dispatch-valid-idem",
			url:     dispatchURL,
			idemKey: "g05-dispatch-idem-1",
			body: map[string]any{
				"name":     "G05文件分发",
				"hosts":    []string{"sample-local-host-1"},
				"path":     "/opt/sample/g05.conf",
				"uploadId": testkit.StageDispatch(t, db, "main", "initial-admin", "ok=1\n"),
				"group":    "opsgrp",
				"mode":     0o644,
			},
		},
		{
			label:   "commands-valid-idem",
			url:     commandsURL,
			idemKey: "g05-commands-idem-1",
			body:    command,
		},
		{
			label:   "collect-idem",
			url:     collectURL,
			idemKey: "g05-collect-idem-1",
			body: map[string]any{
				"name":  "G05文件收集",
				"hosts": []string{"sample-local-host-1"},
				"path":  "/var/log/sample/g05.log",
			},
		},
	} {
		snapBefore := snapshotOpsDB(t, ctx, db)
		var first, second execution.Run
		hdr := map[string]string{httpx.IdempotencyKeyHeader: tc.idemKey}
		if tc.url == collectURL {
			for range 2 {
				raw := doOpsJSON(t, h, http.MethodPost, tc.url, tc.body, admin, hdr, 422, nil)
				assertG05Validation(t, tc.label, 422, raw, []string{"path"})
			}
			if snapshotOpsDB(t, ctx, db) != snapBefore {
				t.Fatal("denied replay left collection state")
			}
			continue
		}
		doOpsJSON(t, h, http.MethodPost, tc.url, tc.body, admin, hdr, http.StatusAccepted, &first)
		if first.ID == "" || first.Kind != execution.KindOpsJob {
			t.Fatalf("%s unexpected run: %+v", tc.label, first)
		}
		doOpsJSON(t, h, http.MethodPost, tc.url, tc.body, admin, hdr, http.StatusAccepted, &second)
		if second.ID != first.ID {
			t.Fatalf("%s idempotency replay mismatch: first=%q second=%q", tc.label, first.ID, second.ID)
		}
		snapAfter := snapshotOpsDB(t, ctx, db)
		if snapAfter.Runs != snapBefore.Runs+1 || snapAfter.Steps != snapBefore.Steps+1 || snapAfter.Audits != snapBefore.Audits+1 {
			t.Fatalf("%s expected exactly +1 run/step/audit (idempotent replay), got before=%+v after=%+v", tc.label, snapBefore, snapAfter)
		}
	}

	// Production valid submissions with matching confirmEnvironment succeed (202).
	doOpsJSON(t, h, http.MethodPost, "/api/v1/environments/"+prodEnv.ID+"/ops/file-dispatch", map[string]any{
		"hosts":              []string{"sample-prod-host"},
		"path":               "/opt/sample/prod.conf",
		"uploadId":           testkit.StageDispatch(t, db, prodEnv.ID, "initial-admin", "ok"),
		"confirmEnvironment": "G05验证生产环境",
	}, admin, map[string]string{httpx.IdempotencyKeyHeader: "prod-submit"}, http.StatusAccepted, nil)
	prod.ConfirmEnvironment = "G05验证生产环境"
	doOpsJSON(t, h, http.MethodPost, "/api/v1/environments/"+prodEnv.ID+"/ops/commands", prod, admin, map[string]string{httpx.IdempotencyKeyHeader: "prod-confirmed"}, http.StatusAccepted, nil)

	t.Logf("%d invalid job submissions identified the field without recording an execution or reflecting private input. Production confirmation and replay verified.", len(cases))
}

func TestSubmissionContracts(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()
	wanted := map[string]bool{
		"ops/accounts": true, "ops/commands": true, "ops/file-dispatch": true, "executions": true,
		"delivery/projects": true, "delivery/projects/{id}/plan": true,
		"delivery/projects/{id}/actions/{action}": true, "delivery/projects/{id}/acceptance-report/signoff": true,
	}
	count := 0
	problems := openapi.ValidateDomainWriteContracts(specs, doc, func(s httpx.RouteSpec) bool {
		if s.Method != "POST" || !wanted[strings.TrimPrefix(s.Pattern, "/environments/{environment}/")] {
			return false
		}
		count++
		if s.Request == nil {
			t.Fatal("missing request", s.Pattern)
		}
		return true
	})
	if len(problems) != 0 || count != len(wanted) {
		t.Fatal(count, problems)
	}
	props := func(k string) map[string]any {
		return doc.Components.Schemas[k].(map[string]any)["properties"].(map[string]any)
	}
	for _, n := range []string{"ExecutionCreateRequest", "ExecutionCreateStep"} {
		for k := range props(n) {
			switch k {
			case "envId", "actor", "actorType", "preparedAPI", "preparedConfig", "preparedHostAction":
				t.Fatal("internal input", k)
			}
		}
	}
	if props("ExecutionCreateRequest")["confirmEnvironment"] == nil || len(props("ExecutionCreateRequest")) != 10 {
		t.Fatal("production confirmation missing from execution contract")
	}
	signoff := props("SignoffRequest")
	if len(signoff) != 2 || signoff["signedBy"] == nil || signoff["signoffNote"] == nil {
		t.Fatal("report signature fields do not match the stored receipt")
	}
	action := props("ActionRequest")
	wantAction := map[string]string{
		"planItemId": "string", "stepKey": "string", "reason": "string",
		"confirmEnvironment": "string", "useLatestParams": "boolean",
		"batchSize": "integer", "maxConcurrency": "integer", "overallTimeoutSeconds": "integer", "failureTolerancePercent": "integer",
		"expectedProjectUpdatedAt": "string", "expectedExecutionRevision": "string",
		"expectedPrerequisiteTargetId": "string", "expectedPrerequisiteAttemptCount": "integer",
		"expectedAttemptCount": "integer", "expectedExecutionRunId": "string", "expectedVerifyRunId": "string",
	}
	for key, kind := range wantAction {
		field, ok := action[key].(map[string]any)
		if !ok || field["type"] != kind {
			t.Errorf("ActionRequest.%s: got %v, want %s", key, action[key], kind)
		}
	}
	for key := range action {
		if _, ok := wantAction[key]; !ok {
			t.Errorf("unexpected ActionRequest field %q", key)
		}
	}
	for _, schema := range []string{"CreateProjectRequest", "UpdateProjectConfigRequest"} {
		reinstall, _ := props(schema)["forceReinstallServices"].(map[string]any)
		item, _ := reinstall["items"].(map[string]any)
		if reinstall["type"] != "array" || item["type"] != "string" {
			t.Errorf("%s.forceReinstallServices must contain service names", schema)
		}
	}
	if len(props("ExecutionCreateStep")) != 6 ||
		len(props("StepPolicy")) != 9 || len(props("OpsCommandRequest")) != 11 ||
		props("OpsCommandRequest")["policy"].(map[string]any)["$ref"] != "#/components/schemas/StepPolicy" {
		t.Fatal("request contract")
	}
}

func TestSubmissionFieldsPostgres(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL")
	}
	ctx := t.Context()
	db := testkit.FreshDB(t, dsn)
	const pass = "Public-Form-Lab!27"
	key := strings.Repeat("7c", 32)
	srv, err := app.New(ctx, db, app.Options{AdminPassword: pass, DSN: dsn, Delivery: delivwire.Options{CredentialKey: key}})
	if err != nil {
		t.Fatal(err)
	}
	admin := loginOpsUser(t, srv.Handler(nil), "admin", pass)
	viewer := createOpsMember(t, srv.Handler(nil), admin, "main", "ops-form-read", "只读成员", "ReadOnly-Form!27", "read")
	iam := srv.IAM
	routes := httpx.NewRouteRegistry(iam.AuthorizeMiddleware)
	routes.SetIdempotency(db, httpx.DefaultIdempotencyTTL, func(r *http.Request) string { a, _ := iam.SessionActor(r); return a.ID })
	mux := http.NewServeMux()
	registry := execution.NewRegistry()
	var dispatch atomic.Int32
	execution.RegisterBuiltins(registry, execution.TemplateStepAdapter{Dispatch: func(_ context.Context, kind string, d execution.DispatchRequest) (execution.DispatchResult, error) {
		dispatch.Add(1)
		if kind != "script" || d.EnvID != "main" || d.Actor != "initial-admin" || d.TargetKey != "lab-host" {
			t.Error("dispatch identity")
		}
		return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded, Message: "intercepted"}, nil
	}})
	ex := execution.NewService(execution.Options{DB: db, Registry: registry, Routes: routes, ProjectAuth: iam.Project})
	ex.RegisterRoutes(mux)
	jobsapi.NewService(jobsapi.Options{DB: db, Routes: routes, ExecutionService: ex, ProjectAuth: iam.Project, CredentialKey: key}).RegisterRoutes(mux)
	workflow.NewService(workflow.Options{DB: db, Routes: routes, ProjectAuth: iam.Project}).RegisterRoutes(mux)
	h := audit.RequestContextMiddleware(mux)
	const base = "/api/v1/environments/main/"
	const marker = "PRIVATE_FORM_SENTINEL"
	call := func(label, path, body, idem string, cookie *http.Cookie, want int, fields ...string) []byte {
		t.Helper()
		r := httptest.NewRequest("POST", base+path, strings.NewReader(body))
		if cookie != nil {
			r.AddCookie(cookie)
		}
		if idem != "" {
			r.Header.Set(httpx.IdempotencyKeyHeader, idem)
		}
		r.Header.Set(httpx.RequestIDHeader, "test-form-"+label)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		raw := w.Body.Bytes()
		if w.Code != want || bytes.Contains(raw, []byte(marker)) || w.Header().Get(httpx.RequestIDHeader) == "" {
			t.Fatalf("%s code %d expected %d or unsafe reply", label, w.Code, want)
		}
		if want == 422 {
			assertG05Validation(t, label, w.Code, raw, fields, marker)
		}
		return raw
	}
	before := snapshotOpsDB(t, ctx, db)
	const run = "executions"
	const account = "ops/accounts"
	const command = "ops/commands"
	for _, p := range []string{run, account, command} {
		call("anon", p, "{}", "", nil, 401)
		call("viewer", p, "{}", "", viewer, 403)
	}
	call("account", account, "{}", "", admin, 422, "name", "username")
	call("name", account, `{"name":" ","username":"runner"}`, "", admin, 422, "name")
	call("username", account, `{"name":"lab"}`, "", admin, 422, "username")
	call("unknown", account, `{"name":"lab","username":"runner","secret":"PRIVATE_FORM_SENTINEL"}`, "", admin, 422, "body")
	call("wrongType", account, `{"name":123,"username":"runner"}`, "", admin, 422, "name")
	for _, name := range []string{"actor", "envId", "actorType"} {
		call("server-"+name, run, `{"`+name+`":"PRIVATE_FORM_SENTINEL","kind":"template","steps":[{"stepKey":"x","executorType":"startStep"}]}`, "", admin, 400)
	}
	call("runPolicy", run, `{"kind":"template","policy":{"overallTimeoutSeconds":-1,"maxErrorCount":-1},"steps":[{"stepKey":"x","executorType":"startStep","policy":{"retryCount":2147483647}}]}`, "", admin, 422, "policy.overallTimeoutSeconds", "policy.maxErrorCount", "steps[0].policy.retryCount")
	call("stepPolicy", run, `{"kind":"template","steps":[{"stepKey":"x","executorType":"startStep","policy":{"retryCount":-1,"timeoutSeconds":-2,"onFailure":"skip"}}]}`, "", admin, 422, "steps[0].policy.retryCount", "steps[0].policy.timeoutSeconds", "steps[0].policy.onFailure")
	call("jobPolicy", command, `{"scriptId":"script","scriptName":"fixture","scriptType":"shell","scriptDigest":"digest","hosts":["node"],"policy":{"batchSize":-1,"failureTolerancePercent":101}}`, "invalid-job", admin, 422, "policy.batchSize", "policy.failureTolerancePercent")
	call("dispatchPolicy", "ops/file-dispatch", `{"uploadId":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","path":"/tmp/demo","hosts":["node"],"policy":{"maxConcurrency":-1,"retryIntervalSeconds":-1,"startAfterSeconds":-1}}`, "dispatch-policy", admin, 422, "policy.retryIntervalSeconds", "policy.startAfterSeconds", "policy.maxConcurrency")
	call("command", command, "{}", "empty-command", admin, 422, "hosts", "scriptId", "scriptDigest", "scriptName", "scriptType")
	call("dispatch", "ops/file-dispatch", "{}", "empty-dispatch", admin, 422, "hosts", "path", "uploadId")
	call("project", "delivery/projects", "{}", "", admin, 422, "name", "scenario")
	call("signoff", "delivery/projects/p/acceptance-report/signoff", "{}", "", admin, 422, "signedBy")
	call("execution", run, "{}", "", admin, 422, "kind", "steps")
	call("missingKindAndDependency", run, `{"steps":[{"stepKey":"a","executorType":"startStep","dependsOn":["missing"]}]}`, "", admin, 422, "kind", "steps[0].dependsOn[0]")
	call("steps", run, `{"kind":"template","steps":[]}`, "", admin, 422, "steps")
	call("keys", run, `{"kind":"template","steps":[{},{"stepKey":"x"},{"stepKey":"x"}]}`, "", admin, 422, "steps[0].stepKey", "steps[2].stepKey")
	call("depends", run, `{"kind":"template","steps":[{"stepKey":"x","dependsOn":["x","PRIVATE_FORM_SENTINEL"]}]}`, "", admin, 422, "steps[0].dependsOn[0]", "steps[0].dependsOn[1]")
	call("cycle", run, `{"kind":"template","steps":[{"stepKey":"x","dependsOn":["y"]},{"stepKey":"y","dependsOn":["x"]}]}`, "", admin, 422, "steps[0].dependsOn", "steps[1].dependsOn")
	call("nested", run, `{"kind":"template","steps":[{"stepKey":"x","executorType":"PRIVATE_FORM_SENTINEL"},{"stepKey":"y","executorType":"sleepStep","input":{"seconds":-1},"policy":{"failureTolerancePercent":101}}]}`, "", admin, 422, "steps[0].executorType", "steps[1].input", "steps[1].policy.failureTolerancePercent")
	call("typed", run, `{"kind":"template","steps":[{},{"policy":{"retryCount":"PRIVATE_FORM_SENTINEL"}}]}`, "", admin, 422, "steps[1].policy.retryCount")
	call("depType", run, `{"kind":"template","steps":[{"dependsOn":["a",42]}]}`, "", admin, 422, "steps[0].dependsOn[1]")
	call("prepared", run, `{"kind":"template","steps":[{"stepKey":"x","preparedAPI":true,"executorType":"sendAPI"}]}`, "", admin, 400)
	call("preflight", run, `{"kind":"template","steps":[{"stepKey":"x","executorType":"updateConfig","input":{"value":"PRIVATE_FORM_SENTINEL"}}]}`, "", admin, 400)
	call("direct", run, `{"kind":"template","steps":[{"stepKey":"x","executorType":"sendAPI"}]}`, "", admin, 400)
	var count int
	if err = db.QueryRow("SELECT count(*) FROM ops_execution_accounts").Scan(&count); err != nil || count != 0 || before != snapshotOpsDB(t, ctx, db) || dispatch.Load() != 0 {
		t.Fatal("rejection wrote data")
	}
	req := plainCommand(t, srv, "main")
	req.Hosts = []string{"lab-host"}
	req.Policy.RetryCount = 1
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		label, path, body string
		want              int
	}{
		{"accountOK", account, `{"name":"lab","username":"runner"}`, 201},
		{"executionOK", run, `{"kind":"template","steps":[{"stepKey":"x","executorType":"startStep"}]}`, 202},
		{"commandOK", command, string(body), 202},
	} {
		first := call(tc.label, tc.path, tc.body, "idem-"+tc.label, admin, tc.want)
		again := call(tc.label+"Again", tc.path, tc.body, "idem-"+tc.label, admin, tc.want)
		if !bytes.Equal(first, again) {
			t.Fatal("replay", tc.label)
		}
		if tc.path != account {
			var v execution.Run
			if json.Unmarshal(first, &v) != nil || v.ID == "" || v.EnvID != "main" || v.Actor != "initial-admin" || v.ActorType != "user" {
				t.Fatal("actor")
			}
			if tc.path == command {
				if dispatch.Load() != 0 || v.Status != execution.StatusPending {
					t.Fatal("command dispatched before worker advance")
				}
				if _, err := ex.AdvanceRun(t.Context(), v.ID); err != nil {
					t.Fatal(err)
				}
			}
		} else {
			var a jobsapi.ExecutionAccountView
			if json.Unmarshal(first, &a) != nil || a.ID == "" || a.Username != "runner" {
				t.Fatal("account")
			}
		}
	}
	after := snapshotOpsDB(t, ctx, db)
	if after.Runs != before.Runs+2 || after.Steps != before.Steps+2 || after.Targets != before.Targets+2 || dispatch.Load() != 1 {
		t.Fatal("duplicate submission", after, dispatch.Load())
	}
	t.Log("evidence six field paths, rejected writes zero, two synthetic runs, one intercepted dispatch, three exact replays")
}
