package jobsapi_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"hiops/internal/app"
	delivwire "hiops/internal/delivery/wire"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/ops/jobsapi"
	"hiops/internal/testkit"
)

func matchThreeOpsPostContracts(spec httpx.RouteSpec) bool {
	if strings.ToUpper(strings.TrimSpace(spec.Method)) != http.MethodPost {
		return false
	}
	switch spec.Pattern {
	case "/environments/{project}/ops/accounts",
		"/environments/{project}/ops/file-dispatch",
		"/environments/{project}/ops/file-collect":
		return true
	default:
		return false
	}
}

func assertOpsPostDocContracts(t *testing.T, doc openapi.Document) {
	t.Helper()

	wantRefs := map[string]struct {
		schemaName string
		perm       string
		opID       string
	}{
		"/environments/{project}/ops/accounts": {
			schemaName: "CreateOpsAccountRequest",
			perm:       perm.PermOpsAccountWrite,
			opID:       "createOpsAccount",
		},
		"/environments/{project}/ops/file-dispatch": {
			schemaName: "FileDispatchRequest",
			perm:       perm.PermOpsDispatchExecute,
			opID:       "dispatchOpsFile",
		},
		"/environments/{project}/ops/file-collect": {
			schemaName: "FileCollectRequest",
			perm:       perm.PermOpsCollectExecute,
			opID:       "collectOpsFile",
		},
	}

	for routePath, want := range wantRefs {
		methods, ok := doc.Paths[routePath]
		if !ok {
			t.Fatalf("OpenAPI missing path %s", routePath)
		}
		op, ok := methods["post"].(map[string]any)
		if !ok {
			t.Fatalf("OpenAPI missing POST operation on %s", routePath)
		}
		if got, _ := op["operationId"].(string); got != want.opID {
			t.Fatalf("POST %s operationId = %q, want %q", routePath, got, want.opID)
		}
		if scope, _ := op["x-hiops-scope"].(string); scope != string(httpx.ScopeEnvironment) {
			t.Fatalf("POST %s x-hiops-scope = %q, want %q", routePath, scope, httpx.ScopeEnvironment)
		}
		var perms []string
		switch raw := op["x-hiops-permissions"].(type) {
		case []string:
			perms = raw
		case []any:
			for _, v := range raw {
				if s, ok := v.(string); ok {
					perms = append(perms, s)
				}
			}
		}
		if !slices.Contains(perms, want.perm) {
			t.Fatalf("POST %s x-hiops-permissions = %v, want %s", routePath, perms, want.perm)
		}

		rb, _ := op["requestBody"].(map[string]any)
		if req, _ := rb["required"].(bool); !req {
			t.Fatalf("POST %s requestBody.required = %v, want true", routePath, rb["required"])
		}
		content, _ := rb["content"].(map[string]any)
		appJSON, _ := content["application/json"].(map[string]any)
		schema, _ := appJSON["schema"].(map[string]any)
		wantRef := "#/components/schemas/" + want.schemaName
		if gotRef, _ := schema["$ref"].(string); gotRef != wantRef {
			t.Fatalf("POST %s requestBody schema $ref = %q, want %q (raw=%#v)", routePath, gotRef, wantRef, schema)
		}
	}

	asStrings := func(raw any) []string {
		switch v := raw.(type) {
		case []string:
			return v
		case []any:
			out := make([]string, 0, len(v))
			for _, item := range v {
				if s, ok := item.(string); ok {
					out = append(out, s)
				}
			}
			return out
		default:
			return nil
		}
	}

	// 1. CreateOpsAccountRequest
	acctSchema, _ := doc.Components.Schemas["CreateOpsAccountRequest"].(map[string]any)
	acctProps, _ := acctSchema["properties"].(map[string]any)
	if len(acctProps) != 5 {
		t.Fatalf("CreateOpsAccountRequest expected 5 properties, got %d: %#v", len(acctProps), acctProps)
	}
	if req := asStrings(acctSchema["required"]); !slices.Equal(req, []string{"name", "username"}) {
		t.Fatalf("CreateOpsAccountRequest required = %v, want [name username]", req)
	}
	authKindProp, _ := acctProps["authKind"].(map[string]any)
	if enumVals := asStrings(authKindProp["enum"]); !slices.Equal(enumVals, []string{"os_user", "password", "ssh_key"}) {
		t.Fatalf("CreateOpsAccountRequest.authKind enum = %v, want [os_user password ssh_key]", enumVals)
	}
	secretProp, _ := acctProps["secret"].(map[string]any)
	if wo, _ := secretProp["writeOnly"].(bool); !wo {
		t.Fatalf("CreateOpsAccountRequest.secret must declare writeOnly=true, got %#v", secretProp)
	}

	// 2. FileDispatchRequest + OpsStepPolicy
	dispatchSchema, _ := doc.Components.Schemas["FileDispatchRequest"].(map[string]any)
	dispatchProps, _ := dispatchSchema["properties"].(map[string]any)
	if len(dispatchProps) != 9 {
		t.Fatalf("FileDispatchRequest expected 9 properties, got %d: %#v", len(dispatchProps), dispatchProps)
	}
	if req := asStrings(dispatchSchema["required"]); !slices.Equal(req, []string{"hosts", "path"}) {
		t.Fatalf("FileDispatchRequest required = %v, want [hosts path]", req)
	}
	asInt := func(raw any) (int, bool) {
		switch v := raw.(type) {
		case int:
			return v, true
		case float64:
			return int(v), float64(int(v)) == v
		default:
			return 0, false
		}
	}
	execUserProp, _ := dispatchProps["executeUser"].(map[string]any)
	if title, _ := execUserProp["title"].(string); title != "目标文件属主" {
		t.Fatalf("FileDispatchRequest.executeUser title = %q, want 目标文件属主", title)
	}
	if desc, _ := execUserProp["description"].(string); !strings.Contains(desc, "目标文件属主的系统用户名") ||
		!strings.Contains(desc, "省略时不指定属主") ||
		!strings.Contains(desc, "不切换执行身份") {
		t.Fatalf("FileDispatchRequest.executeUser description = %q, want owner semantics without switching execution identity", desc)
	}
	modeProp, _ := dispatchProps["mode"].(map[string]any)
	if minV, ok := asInt(modeProp["minimum"]); !ok || minV != 0 {
		t.Fatalf("FileDispatchRequest.mode minimum = %#v, want 0", modeProp["minimum"])
	}
	if maxV, ok := asInt(modeProp["maximum"]); !ok || maxV != 511 {
		t.Fatalf("FileDispatchRequest.mode maximum = %#v, want 511 (octal 0777)", modeProp["maximum"])
	}
	if desc, _ := modeProp["description"].(string); !strings.Contains(desc, "511") ||
		!strings.Contains(desc, "0777") ||
		!strings.Contains(desc, "0600") {
		t.Fatalf("FileDispatchRequest.mode description = %q, want 511/0777 bound and 0600 default", desc)
	}
	policyProp, _ := dispatchProps["policy"].(map[string]any)
	if ref, _ := policyProp["$ref"].(string); ref != "#/components/schemas/OpsStepPolicy" {
		t.Fatalf("FileDispatchRequest.policy $ref = %q, want #/components/schemas/OpsStepPolicy", ref)
	}
	policySchema, _ := doc.Components.Schemas["OpsStepPolicy"].(map[string]any)
	policyProps, _ := policySchema["properties"].(map[string]any)
	if len(policyProps) != 9 {
		t.Fatalf("OpsStepPolicy expected 9 properties, got %d: %#v", len(policyProps), policyProps)
	}
	onFailureProp, _ := policyProps["onFailure"].(map[string]any)
	if enumVals := asStrings(onFailureProp["enum"]); !slices.Equal(enumVals, []string{"fail", "continue"}) {
		t.Fatalf("OpsStepPolicy.onFailure enum = %v, want [fail continue]", enumVals)
	}

	// 3. FileCollectRequest
	collectSchema, _ := doc.Components.Schemas["FileCollectRequest"].(map[string]any)
	collectProps, _ := collectSchema["properties"].(map[string]any)
	if len(collectProps) != 3 {
		t.Fatalf("FileCollectRequest expected 3 properties, got %d: %#v", len(collectProps), collectProps)
	}
	if req := asStrings(collectSchema["required"]); !slices.Equal(req, []string{"hosts", "path"}) {
		t.Fatalf("FileCollectRequest required = %v, want [hosts path]", req)
	}

	// Existing #69 candidate route & legacy OpsExecutionAccount schema remain intact.
	if doc.Components.Schemas["OpsExecutionAccount"] == nil {
		t.Fatal("existing OpsExecutionAccount schema must remain intact")
	}
	if doc.Paths["/environments/{project}/ops/accounts/candidates"]["get"] == nil {
		t.Fatal("prerequisite #69 GET /environments/{project}/ops/accounts/candidates must remain intact")
	}
}

func TestOpsPostRequestContractsOfflineOpenAPI(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()

	var matched int
	for _, s := range specs {
		if matchThreeOpsPostContracts(s) {
			matched++
		}
	}
	if matched != 3 {
		t.Fatalf("expected 3 matched ops POST routes, got %d", matched)
	}
	if problems := openapi.ValidateDomainWriteContracts(specs, doc, matchThreeOpsPostContracts); len(problems) > 0 {
		t.Fatalf("G01 contract validation failed:\n%s", strings.Join(problems, "\n"))
	}

	assertOpsPostDocContracts(t, doc)

	// Verify OpsStepPolicy stays 1:1 with execution.StepPolicy JSON tags and Go field types.
	opsPolicyType := reflect.TypeOf(jobsapi.OpsStepPolicy{})
	execPolicyType := reflect.TypeOf(execution.StepPolicy{})
	if opsPolicyType.NumField() != execPolicyType.NumField() {
		t.Fatalf("OpsStepPolicy field count %d != execution.StepPolicy %d", opsPolicyType.NumField(), execPolicyType.NumField())
	}
	for i := 0; i < execPolicyType.NumField(); i++ {
		ef := execPolicyType.Field(i)
		of, ok := opsPolicyType.FieldByName(ef.Name)
		if !ok {
			t.Fatalf("OpsStepPolicy missing field %s from execution.StepPolicy", ef.Name)
		}
		if of.Type != ef.Type || of.Tag.Get("json") != ef.Tag.Get("json") {
			t.Fatalf("OpsStepPolicy.%s mismatch: got (%v, json=%q), want (%v, json=%q)", ef.Name, of.Type, of.Tag.Get("json"), ef.Type, ef.Tag.Get("json"))
		}
	}

	if typos := openapi.CheckISS24Typos(doc); len(typos) > 0 {
		t.Fatalf("ISS-24 typos found: %v", typos)
	}

	ts := openapi.GenerateTypeScript(doc)
	for _, want := range []string{
		"export interface CreateOpsAccountRequest {",
		"export interface OpsStepPolicy {",
		"export interface FileDispatchRequest {",
		"export interface FileCollectRequest {",
		"/** @writeOnly */\n  secret?: string;",
		"policy?: OpsStepPolicy;",
	} {
		if !strings.Contains(ts, want) {
			t.Fatalf("generated TypeScript missing %q", want)
		}
	}
}

func TestOpsPostContractsRuntimeAndWriteCompatPostgres(t *testing.T) {
	ctx := context.Background()
	dsn := testkit.PostgresDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const adminPass = "OpsPost-Admin!2026"
	srv, err := app.New(ctx, db, app.Options{
		AdminPassword:  adminPass,
		EnvironmentDSN: dsn,
		Delivery:       delivwire.Options{CredentialKey: strings.Repeat("6b", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	h := srv.Handler(nil)
	admin := loginOpsUser(t, h, "admin", adminPass)
	viewer := createOpsMember(t, h, admin, "main", "ops-post-viewer", "只读成员", "ViewerPass!2026", "viewer")

	// 1. Runtime /api/v1/openapi.json matches offline CollectOpenAPIDocument() byte-for-byte and satisfies G01 contracts.
	runtimeRaw := doOpsJSON(t, h, http.MethodGet, "/api/v1/openapi.json", nil, admin, nil, http.StatusOK, nil)
	offlineDoc := app.CollectOpenAPIDocument()
	offlineRaw, err := json.Marshal(offlineDoc)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.TrimSpace(runtimeRaw), bytes.TrimSpace(offlineRaw)) {
		t.Fatal("runtime /api/v1/openapi.json differs from offline app.CollectOpenAPIDocument()")
	}
	var runtimeDoc openapi.Document
	if err := json.Unmarshal(runtimeRaw, &runtimeDoc); err != nil {
		t.Fatal(err)
	}
	assertOpsPostDocContracts(t, runtimeDoc)

	// 2. POST /ops/accounts existing write compatibility (default authKind, encrypted writeOnly secret,
	//    unknown legacy extra fields ignored, idempotency replay, 422/409/403/401 preservation).
	var defaultAcct jobsapi.ExecutionAccountView
	doOpsJSON(t, h, http.MethodPost, "/api/v1/environments/main/ops/accounts", map[string]any{
		"name":     "默认系统账号",
		"username": "ops-default",
	}, admin, nil, http.StatusCreated, &defaultAcct)
	if defaultAcct.AuthKind != "os_user" || defaultAcct.HasSecret || defaultAcct.Username != "ops-default" {
		t.Fatalf("unexpected default account: %+v", defaultAcct)
	}

	const sampleSecret = "SamplePass#OnlyLocal2026"
	var passAcct jobsapi.ExecutionAccountView
	passRaw := doOpsJSON(t, h, http.MethodPost, "/api/v1/environments/main/ops/accounts", map[string]any{
		"name":        "口令执行账号",
		"username":    "ops-pass",
		"authKind":    "password",
		"secret":      sampleSecret,
		"description": "兼容测试账号",
		"legacyExtra": "ignored-field",
	}, admin, map[string]string{httpx.IdempotencyKeyHeader: "ops-acct-idem-1"}, http.StatusCreated, &passAcct)
	if !passAcct.HasSecret || passAcct.AuthKind != "password" || strings.Contains(string(passRaw), sampleSecret) {
		t.Fatalf("password account mismatch or leaked secret: %+v raw=%s", passAcct, passRaw)
	}
	var sealedInDB string
	if err := db.QueryRowContext(ctx, `SELECT secret_enc FROM ops_execution_accounts WHERE id=$1`, passAcct.ID).Scan(&sealedInDB); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sealedInDB, "sealed:") || strings.Contains(sealedInDB, sampleSecret) {
		t.Fatalf("expected encrypted secret_enc in DB, got %q", sealedInDB)
	}
	// Same Idempotency-Key replays exact created account without duplicating rows.
	var replayedAcct jobsapi.ExecutionAccountView
	doOpsJSON(t, h, http.MethodPost, "/api/v1/environments/main/ops/accounts", map[string]any{
		"name":        "口令执行账号",
		"username":    "ops-pass",
		"authKind":    "password",
		"secret":      sampleSecret,
		"description": "兼容测试账号",
		"legacyExtra": "ignored-field",
	}, admin, map[string]string{httpx.IdempotencyKeyHeader: "ops-acct-idem-1"}, http.StatusCreated, &replayedAcct)
	if replayedAcct.ID != passAcct.ID {
		t.Fatalf("idempotency replay returned %q, want %q", replayedAcct.ID, passAcct.ID)
	}
	// Duplicate name -> 409; missing required fields or invalid JSON -> 422; viewer -> 403; anon -> 401.
	doOpsJSON(t, h, http.MethodPost, "/api/v1/environments/main/ops/accounts", map[string]any{
		"name":     "默认系统账号",
		"username": "ops-dup",
	}, admin, nil, http.StatusConflict, nil)
	doOpsJSON(t, h, http.MethodPost, "/api/v1/environments/main/ops/accounts", map[string]any{
		"name":     "缺用户名",
		"username": "   ",
	}, admin, nil, http.StatusUnprocessableEntity, nil)
	doOpsJSON(t, h, http.MethodPost, "/api/v1/environments/main/ops/accounts", map[string]any{
		"name":     "只读越权",
		"username": "denied",
	}, viewer, nil, http.StatusForbidden, nil)
	doOpsJSON(t, h, http.MethodPost, "/api/v1/environments/main/ops/accounts", map[string]any{
		"name":     "未登录",
		"username": "anon",
	}, nil, nil, http.StatusUnauthorized, nil)

	// 3. POST /ops/file-dispatch existing write compatibility (synthetic local host names only; no external host calls).
	var minDispatch execution.Run
	doOpsJSON(t, h, http.MethodPost, "/api/v1/environments/main/ops/file-dispatch", map[string]any{
		"hosts": []string{"sample-local-host-1"},
		"path":  "/opt/sample/min.conf",
	}, admin, nil, http.StatusAccepted, &minDispatch)
	if minDispatch.Kind != execution.KindOpsJob || minDispatch.Name != "文件分发:/opt/sample/min.conf" {
		t.Fatalf("unexpected minimal file-dispatch run: %+v", minDispatch)
	}

	var fullDispatch execution.Run
	doOpsJSON(t, h, http.MethodPost, "/api/v1/environments/main/ops/file-dispatch", map[string]any{
		"name":        "完整字段文件分发",
		"hosts":       []string{"sample-local-host-1", "sample-local-host-2"},
		"path":        "/etc/sample/app.ini",
		"content":     "key=value\n",
		"executeUser": "ops-default",
		"group":       "opsgrp",
		"mode":        0o644,
		"policy": map[string]any{
			"retryCount":              2,
			"retryIntervalSeconds":    3,
			"startAfterSeconds":       5,
			"onFailure":               "continue",
			"timeoutSeconds":          120,
			"batchSize":               1,
			"maxConcurrency":          2,
			"failureTolerancePercent": 25,
			"cancelOthersOnFailure":   false,
		},
	}, admin, nil, http.StatusAccepted, &fullDispatch)

	var stepInputRaw, stepPolicyRaw []byte
	if err := db.QueryRowContext(ctx, `SELECT input_json, policy_json FROM exec_steps WHERE run_id=$1 AND step_key='file-dispatch'`, fullDispatch.ID).Scan(&stepInputRaw, &stepPolicyRaw); err != nil {
		t.Fatalf("query file-dispatch exec_steps: %v", err)
	}
	var gotInput struct {
		Hosts   []string `json:"hosts"`
		Path    string   `json:"path"`
		Content string   `json:"content"`
		User    string   `json:"user"`
		Group   string   `json:"group"`
		Mode    int      `json:"mode"`
	}
	if err := json.Unmarshal(stepInputRaw, &gotInput); err != nil {
		t.Fatalf("decode file-dispatch input_json: %v", err)
	}
	if !slices.Equal(gotInput.Hosts, []string{"sample-local-host-1", "sample-local-host-2"}) ||
		gotInput.Path != "/etc/sample/app.ini" ||
		gotInput.Content != "key=value\n" ||
		gotInput.User != "ops-default" ||
		gotInput.Group != "opsgrp" ||
		gotInput.Mode != 0o644 {
		t.Fatalf("persisted file-dispatch input mismatch: %+v", gotInput)
	}
	var gotPolicy execution.StepPolicy
	if err := json.Unmarshal(stepPolicyRaw, &gotPolicy); err != nil {
		t.Fatalf("decode file-dispatch policy_json: %v", err)
	}
	if gotPolicy.RetryCount != 2 ||
		gotPolicy.RetryIntervalSeconds != 3 ||
		gotPolicy.StartAfterSeconds != 5 ||
		gotPolicy.OnFailure != execution.OnFailureContinue ||
		gotPolicy.TimeoutSeconds != 120 ||
		gotPolicy.BatchSize != 1 ||
		gotPolicy.MaxConcurrency != 2 ||
		gotPolicy.FailureTolerancePercent != 25 ||
		gotPolicy.CancelOthersOnFailure == nil || *gotPolicy.CancelOthersOnFailure {
		t.Fatalf("persisted file-dispatch policy mismatch: %+v", gotPolicy)
	}

	// Validation & permission checks on file-dispatch.
	doOpsJSON(t, h, http.MethodPost, "/api/v1/environments/main/ops/file-dispatch", map[string]any{
		"hosts": []string{},
		"path":  "/etc/sample/app.ini",
	}, admin, nil, http.StatusUnprocessableEntity, nil)
	doOpsJSON(t, h, http.MethodPost, "/api/v1/environments/main/ops/file-dispatch", map[string]any{
		"hosts": []string{"sample-local-host-1"},
		"path":  "   ",
	}, admin, nil, http.StatusUnprocessableEntity, nil)
	doOpsJSON(t, h, http.MethodPost, "/api/v1/environments/main/ops/file-dispatch", map[string]any{
		"hosts": []string{"sample-local-host-1"},
		"path":  "/etc/sample/app.ini",
	}, viewer, nil, http.StatusForbidden, nil)

	// Production environment confirmEnvironment compatibility on file-dispatch.
	var prodEnv struct {
		ID string `json:"id"`
	}
	doOpsJSON(t, h, http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name":  "契约生产环境",
		"class": "production",
	}, admin, nil, http.StatusCreated, &prodEnv)
	doOpsJSON(t, h, http.MethodPost, "/api/v1/environments/"+prodEnv.ID+"/ops/file-dispatch", map[string]any{
		"hosts": []string{"sample-prod-host"},
		"path":  "/opt/sample/prod.conf",
	}, admin, nil, http.StatusUnprocessableEntity, nil)
	doOpsJSON(t, h, http.MethodPost, "/api/v1/environments/"+prodEnv.ID+"/ops/file-dispatch", map[string]any{
		"hosts":              []string{"sample-prod-host"},
		"path":               "/opt/sample/prod.conf",
		"confirmEnvironment": "契约生产环境",
	}, admin, nil, http.StatusAccepted, nil)

	// 4. POST /ops/file-collect existing write compatibility (synthetic local host names only; no external host calls).
	var minCollect execution.Run
	doOpsJSON(t, h, http.MethodPost, "/api/v1/environments/main/ops/file-collect", map[string]any{
		"hosts": []string{"sample-local-host-1"},
		"path":  "/var/log/sample/app.log",
	}, admin, nil, http.StatusAccepted, &minCollect)
	if minCollect.Kind != execution.KindOpsJob || minCollect.Name != "文件收集:/var/log/sample/app.log" {
		t.Fatalf("unexpected minimal file-collect run: %+v", minCollect)
	}

	var fullCollect execution.Run
	doOpsJSON(t, h, http.MethodPost, "/api/v1/environments/main/ops/file-collect", map[string]any{
		"name":  "日志收集验证",
		"hosts": []string{"sample-local-host-1", "sample-local-host-2"},
		"path":  "/var/log/sample/error.log",
	}, admin, nil, http.StatusAccepted, &fullCollect)
	if fullCollect.Name != "日志收集验证" {
		t.Fatalf("unexpected full file-collect name: %q", fullCollect.Name)
	}
	var collectInputRaw []byte
	if err := db.QueryRowContext(ctx, `SELECT input_json FROM exec_steps WHERE run_id=$1 AND step_key='file-collect'`, fullCollect.ID).Scan(&collectInputRaw); err != nil {
		t.Fatalf("query file-collect exec_steps: %v", err)
	}
	var gotCollect struct {
		Hosts []string `json:"hosts"`
		Path  string   `json:"path"`
	}
	if err := json.Unmarshal(collectInputRaw, &gotCollect); err != nil {
		t.Fatalf("decode file-collect input_json: %v", err)
	}
	if !slices.Equal(gotCollect.Hosts, []string{"sample-local-host-1", "sample-local-host-2"}) || gotCollect.Path != "/var/log/sample/error.log" {
		t.Fatalf("persisted file-collect input mismatch: %+v", gotCollect)
	}

	// Validation, malformed JSON, and permission checks on file-collect.
	doOpsJSON(t, h, http.MethodPost, "/api/v1/environments/main/ops/file-collect", map[string]any{
		"hosts": []string{},
		"path":  "/var/log/sample/error.log",
	}, admin, nil, http.StatusUnprocessableEntity, nil)
	doOpsJSON(t, h, http.MethodPost, "/api/v1/environments/main/ops/file-collect", map[string]any{
		"hosts": []string{"sample-local-host-1"},
		"path":  "",
	}, admin, nil, http.StatusUnprocessableEntity, nil)
	badReq := httptest.NewRequest(http.MethodPost, "/api/v1/environments/main/ops/file-collect", strings.NewReader("{bad-json"))
	badReq.Header.Set("Content-Type", "application/json")
	badReq.AddCookie(admin)
	badRec := httptest.NewRecorder()
	h.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("malformed JSON on file-collect: HTTP %d, want 422", badRec.Code)
	}
	doOpsJSON(t, h, http.MethodPost, "/api/v1/environments/main/ops/file-collect", map[string]any{
		"hosts": []string{"sample-local-host-1"},
		"path":  "/var/log/sample/error.log",
	}, viewer, nil, http.StatusForbidden, nil)
}
