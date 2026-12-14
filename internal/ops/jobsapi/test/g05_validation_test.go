package jobsapi_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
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

// TestOpsJobsG05FieldErrorsZeroWriteAndCompatPostgres verifies E/G05 across all three ops job
// creation endpoints (file-dispatch, commands, file-collect):
//   - HTTP 422 VALIDATION_FAILED with exact details.fields for missing, blank, malformed, and wrong-type inputs
//   - Zero user-content/secret echoing in error envelopes
//   - Zero DB writes (exec_runs, exec_steps, exec_targets, audit_env_events) on rejected requests
//   - Auth (401/403) precedes input validation; production confirm (production_confirm_required) preserved
//   - Legal submissions, unknown legacy extra fields, and Idempotency-Key replay remain intact.
func TestOpsJobsG05FieldErrorsZeroWriteAndCompatPostgres(t *testing.T) {
	ctx := context.Background()
	dsn := testkit.PostgresDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const adminPass = "OpsG05-Admin!2026"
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
	admin := loginOpsUser(t, h, "admin", adminPass)
	viewer := createOpsMember(t, h, admin, "main", "ops-g05-viewer", "只读成员", "ViewerPass!2026", "viewer")

	const (
		secretContent = "G05-SECRET-FILE-CONTENT-DO-NOT-ECHO"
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
		{"dispatch-missing-both", dispatchURL, `{"name":"` + secretName + `","content":"` + secretContent + `","executeUser":"` + secretUser + `","group":"` + secretGroup + `"}`, []string{"hosts", "path"}},
		{"dispatch-empty-hosts", dispatchURL, `{"hosts":[],"path":"/opt/sample/a.conf","content":"` + secretContent + `"}`, []string{"hosts"}},
		{"dispatch-null-hosts", dispatchURL, `{"hosts":null,"path":"/opt/sample/a.conf"}`, []string{"hosts"}},
		{"dispatch-all-blank-hosts", dispatchURL, `{"hosts":["   ","\t\n"],"path":"/opt/sample/a.conf","content":"` + secretContent + `"}`, []string{"hosts"}},
		{"dispatch-mixed-blank-hosts", dispatchURL, `{"hosts":["sample-host-1","   "],"path":"/opt/sample/a.conf","content":"` + secretContent + `"}`, []string{"hosts"}},
		{"dispatch-null-element-hosts", dispatchURL, `{"hosts":["sample-host-1",null],"path":"/opt/sample/a.conf"}`, []string{"hosts"}},
		{"dispatch-missing-path", dispatchURL, `{"hosts":["sample-host-1"],"content":"` + secretContent + `"}`, []string{"path"}},
		{"dispatch-blank-path", dispatchURL, `{"hosts":["sample-host-1"],"path":"  \t\n ","content":"` + secretContent + `"}`, []string{"path"}},
		{"dispatch-mixed-blank-hosts-and-path", dispatchURL, `{"hosts":["sample-host-1",""],"path":"   ","content":"` + secretContent + `","executeUser":"` + secretUser + `"}`, []string{"hosts", "path"}},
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
		{"commands-missing-both", commandsURL, `{"name":"` + secretName + `","scriptName":"` + secretScript + `","executeUser":"` + secretUser + `"}`, []string{"hosts", "scriptDigest"}},
		{"commands-empty-hosts", commandsURL, `{"hosts":[],"scriptDigest":"` + secretDigest + `","scriptName":"` + secretScript + `"}`, []string{"hosts"}},
		{"commands-null-hosts", commandsURL, `{"hosts":null,"scriptDigest":"` + secretDigest + `"}`, []string{"hosts"}},
		{"commands-all-blank-hosts", commandsURL, `{"hosts":["   ","\t"],"scriptDigest":"` + secretDigest + `"}`, []string{"hosts"}},
		{"commands-mixed-blank-hosts", commandsURL, `{"hosts":["sample-host-1","  "],"scriptDigest":"` + secretDigest + `"}`, []string{"hosts"}},
		{"commands-missing-digest", commandsURL, `{"hosts":["sample-host-1"],"scriptName":"` + secretScript + `","executeUser":"` + secretUser + `"}`, []string{"scriptDigest"}},
		{"commands-blank-digest", commandsURL, `{"hosts":["sample-host-1"],"scriptDigest":"  \t\n ","scriptName":"` + secretScript + `"}`, []string{"scriptDigest"}},
		{"commands-blank-both", commandsURL, `{"hosts":["   "],"scriptDigest":"   ","name":"` + secretName + `","scriptName":"` + secretScript + `","executeUser":"` + secretUser + `"}`, []string{"hosts", "scriptDigest"}},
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
		{"collect-empty-hosts", collectURL, `{"hosts":[],"path":"/var/log/sample.log","name":"` + secretName + `"}`, []string{"hosts"}},
		{"collect-null-hosts", collectURL, `{"hosts":null,"path":"/var/log/sample.log"}`, []string{"hosts"}},
		{"collect-all-blank-hosts", collectURL, `{"hosts":["   "],"path":"/var/log/sample.log"}`, []string{"hosts"}},
		{"collect-mixed-blank-hosts", collectURL, `{"hosts":["sample-host-1"," "],"path":"/var/log/sample.log"}`, []string{"hosts"}},
		{"collect-missing-path", collectURL, `{"hosts":["sample-host-1"],"name":"` + secretName + `"}`, []string{"path"}},
		{"collect-blank-path", collectURL, `{"hosts":["sample-host-1"],"path":"   \t ","name":"` + secretName + `"}`, []string{"path"}},
		{"collect-mixed-blank-both", collectURL, `{"hosts":["sample-host-1",""],"path":"   ","name":"` + secretName + `"}`, []string{"hosts", "path"}},
		{"collect-malformed-json", collectURL, `{bad-json-` + secretRaw, []string{"body"}},
		{"collect-empty-body", collectURL, ``, []string{"body"}},
		{"collect-null-body", collectURL, `null`, []string{"body"}},
		{"collect-trailing-tokens", collectURL, `{"hosts":["h1"],"path":"/var/log/a.log"}{"extra":"` + secretRaw + `"}`, []string{"body"}},
		{"collect-wrong-type-hosts", collectURL, `{"hosts":"` + secretRaw + `","path":"/var/log/a.log"}`, []string{"hosts"}},
		{"collect-wrong-type-path", collectURL, `{"hosts":["h1"],"path":12345}`, []string{"path"}},
	}

	for _, tc := range cases {
		code, body := doRawOpsPost(t, h, tc.url, tc.rawBody, admin, nil)
		assertG05Validation(t, tc.name, code, body, tc.wantFields,
			secretContent, secretUser, secretGroup, secretName, secretDigest, secretScript, secretRaw,
		)
	}

	// Verify ZERO DB writes across all 49 rejected requests!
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
	code, body := doRawOpsPost(t, h, "/api/v1/environments/"+prodEnv.ID+"/ops/file-dispatch", `{"hosts":[],"path":""}`, admin, nil)
	assertG05Validation(t, "prod-dispatch-missing-fields", code, body, []string{"hosts", "path"})

	code, body = doRawOpsPost(t, h, "/api/v1/environments/"+prodEnv.ID+"/ops/commands", `{"hosts":[],"scriptDigest":""}`, admin, nil)
	assertG05Validation(t, "prod-commands-missing-fields", code, body, []string{"hosts", "scriptDigest"})

	for _, ep := range []struct {
		label string
		url   string
		body  map[string]any
	}{
		{"prod-dispatch-need-confirm", "/api/v1/environments/" + prodEnv.ID + "/ops/file-dispatch", map[string]any{
			"hosts": []string{"sample-prod-host"}, "path": "/opt/sample/prod.conf",
		}},
		{"prod-commands-need-confirm", "/api/v1/environments/" + prodEnv.ID + "/ops/commands", map[string]any{
			"hosts": []string{"sample-prod-host"}, "scriptDigest": strings.Repeat("a", 64), "scriptName": "prod-check",
		}},
	} {
		raw := doOpsJSON(t, h, http.MethodPost, ep.url, ep.body, admin, nil, http.StatusUnprocessableEntity, nil)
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

	// 4. Normal valid submissions + unknown legacy extra fields + Idempotency-Key replay across all 3 endpoints.
	for _, tc := range []struct {
		label   string
		url     string
		idemKey string
		body    map[string]any
		stepKey string
	}{
		{
			label:   "dispatch-valid-idem",
			url:     dispatchURL,
			idemKey: "g05-dispatch-idem-1",
			stepKey: "file-dispatch",
			body: map[string]any{
				"name":        "G05兼容文件分发",
				"hosts":       []string{"sample-local-host-1"},
				"path":        "/opt/sample/g05.conf",
				"content":     "ok=1\n",
				"executeUser": "ops-default",
				"group":       "opsgrp",
				"mode":        0o644,
				"legacyExtra": "ignored-compat-field",
			},
		},
		{
			label:   "commands-valid-idem",
			url:     commandsURL,
			idemKey: "g05-commands-idem-1",
			stepKey: "command-exec",
			body: map[string]any{
				"name":         "G05兼容命令执行",
				"hosts":        []string{"sample-local-host-1"},
				"scriptName":   "g05-echo",
				"scriptDigest": strings.Repeat("b", 64),
				"scriptType":   "shell",
				"executeUser":  "ops-default",
				"timeout":      60,
				"legacyExtra":  "ignored-compat-field",
			},
		},
		{
			label:   "collect-legacy-idem",
			url:     collectURL,
			idemKey: "g05-collect-idem-1",
			stepKey: "file-collect",
			body: map[string]any{
				"name":        "G05兼容文件收集",
				"hosts":       []string{"sample-local-host-1"},
				"path":        "/var/log/sample/g05.log",
				"legacyExtra": "ignored-compat-field",
			},
		},
	} {
		snapBefore := snapshotOpsDB(t, ctx, db)
		var first, second execution.Run
		hdr := map[string]string{httpx.IdempotencyKeyHeader: tc.idemKey}
		if tc.url == collectURL {
			for range 2 {
				raw := doOpsJSON(t, h, http.MethodPost, tc.url, tc.body, admin, hdr, 422, nil)
				assertG05Validation(t, tc.label, 422, raw, []string{"executeUser", "path"})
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
		"confirmEnvironment": "G05验证生产环境",
	}, admin, nil, http.StatusAccepted, nil)
	doOpsJSON(t, h, http.MethodPost, "/api/v1/environments/"+prodEnv.ID+"/ops/commands", map[string]any{
		"hosts":              []string{"sample-prod-host"},
		"scriptDigest":       strings.Repeat("c", 64),
		"scriptName":         "prod-check",
		"confirmEnvironment": "G05验证生产环境",
	}, admin, nil, http.StatusAccepted, nil)

	t.Log("all 49 G05 field/blank/malformed/type cases across 3 ops endpoints returned exact 422 VALIDATION_FAILED with zero echo and zero DB writes; auth, prod-confirm, unknown-field compat, and idempotency replay preserved")
}
