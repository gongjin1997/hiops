package jobsapi_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"hiops/internal/app"
	delivwire "hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/ops/jobsapi"
	"hiops/internal/testkit"
)

func TestOpsAccountCandidatesOpenAPIContract(t *testing.T) {
	doc := app.CollectOpenAPIDocument()
	const path = "/environments/{project}/ops/accounts/candidates"

	methods, ok := doc.Paths[path]
	if !ok {
		t.Fatalf("offline OpenAPI missing path %s", path)
	}
	op, ok := methods["get"].(map[string]any)
	if !ok {
		t.Fatalf("offline OpenAPI missing GET on %s", path)
	}
	if scope, _ := op["x-hiops-scope"].(string); scope != string(httpx.ScopeEnvironment) {
		t.Fatalf("x-hiops-scope = %q, want %q", scope, httpx.ScopeEnvironment)
	}
	perms, _ := op["x-hiops-permissions"].([]string)
	if !slices.Contains(perms, perm.PermOpsRecordRead) {
		t.Fatalf("x-hiops-permissions = %v, want %s (same as GET /ops/accounts)", perms, perm.PermOpsRecordRead)
	}
	if summary, _ := op["summary"].(string); strings.TrimSpace(summary) == "" {
		t.Fatalf("GET %s missing Chinese summary", path)
	}

	// Verify q, limit, cursor query parameters declared.
	wantQuery := map[string]bool{"q": false, "limit": false, "cursor": false}
	if params, ok := op["parameters"].([]map[string]any); ok {
		for _, p := range params {
			if in, _ := p["in"].(string); in == "query" {
				if name, _ := p["name"].(string); name != "" {
					if _, wanted := wantQuery[name]; wanted {
						wantQuery[name] = true
					}
				}
			}
		}
	}
	for k, found := range wantQuery {
		if !found {
			t.Fatalf("GET %s missing query parameter %q in OpenAPI: %+v", path, k, op["parameters"])
		}
	}

	// Verify 200 response schema ref and item fields (no secret fields).
	resps, _ := op["responses"].(map[string]any)
	resp200, _ := resps["200"].(map[string]any)
	content, _ := resp200["content"].(map[string]any)
	appJSON, _ := content["application/json"].(map[string]any)
	schema, _ := appJSON["schema"].(map[string]any)
	if ref, _ := schema["$ref"].(string); ref != "#/components/schemas/AccountCandidateListResponse" {
		t.Fatalf("GET %s 200 schema $ref = %q, want #/components/schemas/AccountCandidateListResponse", path, ref)
	}
	itemSchema, _ := doc.Components.Schemas["AccountCandidateItem"].(map[string]any)
	props, _ := itemSchema["properties"].(map[string]any)
	for _, field := range []string{"id", "name", "description", "disabled", "disabledReason"} {
		if _, exists := props[field]; !exists {
			t.Fatalf("AccountCandidateItem missing field %q", field)
		}
	}
	for _, forbidden := range []string{"secret", "secretEnc", "hasSecret"} {
		if _, exists := props[forbidden]; exists {
			t.Fatalf("AccountCandidateItem must not expose %q", forbidden)
		}
	}

	if typos := openapi.CheckISS24Typos(doc); len(typos) > 0 {
		t.Fatalf("ISS-24 typos found: %v", typos)
	}
	ts := openapi.GenerateTypeScript(doc)
	for _, want := range []string{
		`"/environments/{project}/ops/accounts/candidates"`,
		"export interface AccountCandidateItem",
		"export interface AccountCandidateListResponse",
	} {
		if !strings.Contains(ts, want) {
			t.Fatalf("generated TypeScript missing %q", want)
		}
	}
}

func doOpsJSON(t *testing.T, h http.Handler, method, reqPath string, body any, cookie *http.Cookie, headers map[string]string, wantStatus int, dst any) []byte {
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
	req := httptest.NewRequest(method, reqPath, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != wantStatus {
		t.Fatalf("%s %s: HTTP %d, want %d; body=%s", method, reqPath, rec.Code, wantStatus, rec.Body.String())
	}
	if dst != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), dst); err != nil {
			t.Fatalf("%s %s decode %s: %v", method, reqPath, rec.Body.String(), err)
		}
	}
	return rec.Body.Bytes()
}

func loginOpsUser(t *testing.T, h http.Handler, username, password string) *http.Cookie {
	t.Helper()
	raw, _ := json.Marshal(map[string]string{"username": username, "password": password})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/login", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("login %s failed: HTTP %d %s", username, rec.Code, rec.Body.String())
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == httpx.SessionCookieName {
			return c
		}
	}
	t.Fatalf("login %s returned no session cookie", username)
	return nil
}

func createOpsMember(t *testing.T, h http.Handler, admin *http.Cookie, envID, username, displayName, finalPass, level string) *http.Cookie {
	t.Helper()
	var created struct {
		Account struct {
			ID string `json:"id"`
		} `json:"account"`
		TemporaryPassword string `json:"temporaryPassword"`
	}
	doOpsJSON(t, h, http.MethodPost, "/api/v1/accounts", map[string]any{
		"username": username,
		"name":     displayName,
	}, admin, nil, http.StatusCreated, &created)
	doOpsJSON(t, h, http.MethodPut, "/api/v1/system/environments/"+envID+"/members/"+created.Account.ID, map[string]any{
		"level": level,
	}, admin, nil, http.StatusOK, nil)
	tempCookie := loginOpsUser(t, h, username, created.TemporaryPassword)
	doOpsJSON(t, h, http.MethodPost, "/api/v1/me/password", map[string]any{
		"current": created.TemporaryPassword,
		"new":     finalPass,
	}, tempCookie, nil, http.StatusOK, nil)
	return loginOpsUser(t, h, username, finalPass)
}

func TestOpsAccountCandidatesG03Postgres(t *testing.T) {
	ctx := context.Background()
	dsn := testkit.PostgresDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const adminPass = "OpsCand-Admin!2026"
	srv, err := app.New(ctx, db, app.Options{
		AdminPassword:  adminPass,
		EnvironmentDSN: dsn,
		Delivery:       delivwire.Options{CredentialKey: strings.Repeat("5a", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	h := srv.Handler(nil)
	admin := loginOpsUser(t, h, "admin", adminPass)

	// 1. Runtime /api/v1/openapi.json matches offline CollectOpenAPIDocument() and declares candidates route.
	runtimeRaw := doOpsJSON(t, h, http.MethodGet, "/api/v1/openapi.json", nil, admin, nil, http.StatusOK, nil)
	offlineRaw, err := json.Marshal(app.CollectOpenAPIDocument())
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
	if runtimeDoc.Paths["/environments/{project}/ops/accounts/candidates"]["get"] == nil {
		t.Fatal("runtime openapi.json missing GET /environments/{project}/ops/accounts/candidates")
	}

	// 2. Empty state returns non-null items:[] and empty nextCursor.
	emptyRaw := doOpsJSON(t, h, http.MethodGet, "/api/v1/environments/main/ops/accounts/candidates", nil, admin, nil, http.StatusOK, nil)
	if !strings.Contains(string(emptyRaw), `"items":[]`) {
		t.Fatalf("empty response must serialize items as [], got %s", emptyRaw)
	}
	var emptyResp jobsapi.AccountCandidateListResponse
	if err := json.Unmarshal(emptyRaw, &emptyResp); err != nil || len(emptyResp.Items) != 0 || emptyResp.NextCursor != "" {
		t.Fatalf("unexpected empty response: err=%v resp=%+v", err, emptyResp)
	}

	// 3. Create second environment and role-scoped members for access scope & isolation checks.
	var envBeta struct {
		ID string `json:"id"`
	}
	doOpsJSON(t, h, http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name":          "账号候选隔离环境",
		"class":         "staging",
		"defaultTarget": "staging",
	}, admin, nil, http.StatusCreated, &envBeta)
	if envBeta.ID == "" {
		t.Fatal("failed to create second environment")
	}

	viewerMain := createOpsMember(t, h, admin, "main", "ops-cand-viewer", "主环境只读", "OpsCandVw!2026a", "read")
	operatorMain := createOpsMember(t, h, admin, "main", "ops-cand-op", "主环境实施", "OpsCandOp!2026b", "operate")
	viewerBeta := createOpsMember(t, h, admin, envBeta.ID, "ops-cand-beta", "测试环境只读", "OpsCandBt!2026c", "read")

	// Unauthenticated 401; unknown environment 404; cross-environment denied (matching legacy GET /ops/accounts).
	doOpsJSON(t, h, http.MethodGet, "/api/v1/environments/main/ops/accounts/candidates", nil, nil, nil, http.StatusUnauthorized, nil)
	doOpsJSON(t, h, http.MethodGet, "/api/v1/environments/no-such-env/ops/accounts/candidates", nil, admin, nil, http.StatusNotFound, nil)
	checkDeniedSameAsLegacy := func(envID string, cookie *http.Cookie) {
		t.Helper()
		recCand := httptest.NewRecorder()
		reqCand := httptest.NewRequest(http.MethodGet, "/api/v1/environments/"+envID+"/ops/accounts/candidates", nil)
		reqCand.AddCookie(cookie)
		h.ServeHTTP(recCand, reqCand)

		recLegacy := httptest.NewRecorder()
		reqLegacy := httptest.NewRequest(http.MethodGet, "/api/v1/environments/"+envID+"/ops/accounts", nil)
		reqLegacy.AddCookie(cookie)
		h.ServeHTTP(recLegacy, reqLegacy)

		if recCand.Code != http.StatusForbidden && recCand.Code != http.StatusNotFound {
			t.Fatalf("cross-env candidates on %s got HTTP %d, want 403 or 404", envID, recCand.Code)
		}
		if recCand.Code != recLegacy.Code {
			t.Fatalf("candidates status (%d) != legacy /ops/accounts status (%d) on %s", recCand.Code, recLegacy.Code, envID)
		}
	}
	checkDeniedSameAsLegacy(envBeta.ID, viewerMain)
	checkDeniedSameAsLegacy("main", viewerBeta)

	createAcct := func(envID, key, name, username, authKind, secret, desc string) jobsapi.ExecutionAccountView {
		t.Helper()
		var created jobsapi.ExecutionAccountView
		doOpsJSON(t, h, http.MethodPost, "/api/v1/environments/"+envID+"/ops/accounts", map[string]any{
			"name":        name,
			"username":    username,
			"authKind":    authKind,
			"secret":      secret,
			"description": desc,
		}, admin, map[string]string{
			httpx.IdempotencyKeyHeader: key,
		}, http.StatusCreated, &created)
		return created
	}

	// 4. Seed 22 distinct accounts + 2 accounts sharing username "dup-exec" + 1 wildcard-char account with secret in main,
	//    plus 1 isolated account in env-beta.
	const secretVal = "TopSecretCandidatePass!2026"
	for i := 1; i <= 22; i++ {
		createAcct(
			"main",
			fmt.Sprintf("seed-ops-acct-%02d", i),
			fmt.Sprintf("运维账号 %02d", i),
			fmt.Sprintf("ops-user-%02d", i),
			"os_user",
			"",
			fmt.Sprintf("主机执行账号说明 %02d", i),
		)
	}
	dupA := createAcct("main", "seed-dup-a", "重复用户-应用部署", "dup-exec", "os_user", "", "部署专用")
	dupB := createAcct("main", "seed-dup-b", "重复用户-巡检账号", "dup-exec", "ssh_key", secretVal, "巡检专用")
	wildAcct := createAcct("main", "seed-wild", "100%_核心账号", "wild_user", "password", secretVal, "包含 100%_字面量")
	betaAcct := createAcct(envBeta.ID, "seed-beta", "仅测试环境账号", "beta-only-user", "os_user", "", "隔离验证")

	// 5. Default limit=20 and full multi-page traversal with limit=7 (24 unique usernames in main).
	var defPage jobsapi.AccountCandidateListResponse
	doOpsJSON(t, h, http.MethodGet, "/api/v1/environments/main/ops/accounts/candidates", nil, viewerMain, nil, http.StatusOK, &defPage)
	if len(defPage.Items) != 20 || defPage.NextCursor == "" {
		t.Fatalf("expected default page of 20 items + nextCursor, got len=%d nextCursor=%q", len(defPage.Items), defPage.NextCursor)
	}

	var allIDs []string
	seen := map[string]bool{}
	cursor := ""
	for pageNum := 0; pageNum < 10; pageNum++ {
		q := url.Values{}
		q.Set("limit", "7")
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var page jobsapi.AccountCandidateListResponse
		rawPage := doOpsJSON(t, h, http.MethodGet, "/api/v1/environments/main/ops/accounts/candidates?"+q.Encode(), nil, operatorMain, nil, http.StatusOK, &page)
		if strings.Contains(string(rawPage), secretVal) || strings.Contains(string(rawPage), "sealed:") {
			t.Fatalf("candidates response leaked secret material: %s", rawPage)
		}
		for _, item := range page.Items {
			if seen[item.ID] {
				t.Fatalf("duplicate candidate id %q across pages", item.ID)
			}
			if item.ID == betaAcct.Username {
				t.Fatalf("cross-environment leakage: saw %q in main", item.ID)
			}
			if item.Disabled {
				t.Fatalf("expected active execution account disabled=false, got %+v", item)
			}
			seen[item.ID] = true
			allIDs = append(allIDs, item.ID)
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	if len(allIDs) != 24 {
		t.Fatalf("expected 24 unique usernames across main pages (22 + dup-exec + wild_user), got %d: %v", len(allIDs), allIDs)
	}
	if !slices.IsSorted(allIDs) {
		t.Fatalf("expected candidate IDs sorted ascending, got %v", allIDs)
	}

	// Verify env-beta viewer only sees env-beta account.
	var betaPage jobsapi.AccountCandidateListResponse
	doOpsJSON(t, h, http.MethodGet, "/api/v1/environments/"+envBeta.ID+"/ops/accounts/candidates", nil, viewerBeta, nil, http.StatusOK, &betaPage)
	if len(betaPage.Items) != 1 || betaPage.Items[0].ID != "beta-only-user" || betaPage.Items[0].Name != "仅测试环境账号" || betaPage.NextCursor != "" {
		t.Fatalf("unexpected env-beta candidates: %+v", betaPage)
	}

	// 6. Search by Chinese name, case-insensitive username, secondary duplicate-username name, SQL wildcards, and no-match.
	var qName jobsapi.AccountCandidateListResponse
	doOpsJSON(t, h, http.MethodGet, "/api/v1/environments/main/ops/accounts/candidates?q="+url.QueryEscape("运维账号 05"), nil, viewerMain, nil, http.StatusOK, &qName)
	if len(qName.Items) != 1 || qName.Items[0].ID != "ops-user-05" || qName.Items[0].Name != "运维账号 05" {
		t.Fatalf("name search mismatch: %+v", qName)
	}

	var qUser jobsapi.AccountCandidateListResponse
	doOpsJSON(t, h, http.MethodGet, "/api/v1/environments/main/ops/accounts/candidates?q=WILD_USER", nil, viewerMain, nil, http.StatusOK, &qUser)
	if len(qUser.Items) != 1 || qUser.Items[0].ID != wildAcct.Username || qUser.Items[0].Name != wildAcct.Name {
		t.Fatalf("username search mismatch: %+v", qUser)
	}

	var qDupSecond jobsapi.AccountCandidateListResponse
	doOpsJSON(t, h, http.MethodGet, "/api/v1/environments/main/ops/accounts/candidates?q="+url.QueryEscape("重复用户-巡检账号"), nil, viewerMain, nil, http.StatusOK, &qDupSecond)
	if len(qDupSecond.Items) != 1 || qDupSecond.Items[0].ID != "dup-exec" || qDupSecond.Items[0].Name != dupB.Name {
		t.Fatalf("duplicate-username secondary name search mismatch: %+v (dupA=%s dupB=%s)", qDupSecond, dupA.ID, dupB.ID)
	}

	var qWildcard jobsapi.AccountCandidateListResponse
	doOpsJSON(t, h, http.MethodGet, "/api/v1/environments/main/ops/accounts/candidates?q="+url.QueryEscape("100%_"), nil, viewerMain, nil, http.StatusOK, &qWildcard)
	if len(qWildcard.Items) != 1 || qWildcard.Items[0].ID != wildAcct.Username {
		t.Fatalf("wildcard literal search should match only wild_user, got %+v", qWildcard)
	}

	var qMiss jobsapi.AccountCandidateListResponse
	doOpsJSON(t, h, http.MethodGet, "/api/v1/environments/main/ops/accounts/candidates?q=no-such-account-xyz", nil, viewerMain, nil, http.StatusOK, &qMiss)
	if len(qMiss.Items) != 0 || qMiss.NextCursor != "" {
		t.Fatalf("expected empty no-match result, got %+v", qMiss)
	}

	// 7. Mid-pagination cursor stability when rows are inserted before and after current page.
	var stabP1 jobsapi.AccountCandidateListResponse
	doOpsJSON(t, h, http.MethodGet, "/api/v1/environments/main/ops/accounts/candidates?limit=3", nil, viewerMain, nil, http.StatusOK, &stabP1)
	if len(stabP1.Items) != 3 || stabP1.NextCursor == "" {
		t.Fatalf("unexpected stabP1: %+v", stabP1)
	}
	lastP1 := stabP1.Items[2].ID
	insertedBefore := createAcct("main", "seed-aaa-mid", "前置插入账号", "aaa-mid-user", "os_user", "", "")
	insertedAfter := createAcct("main", "seed-zzz-mid", "后置插入账号", "zzz-mid-user", "os_user", "", "")

	var stabP2 jobsapi.AccountCandidateListResponse
	doOpsJSON(t, h, http.MethodGet, "/api/v1/environments/main/ops/accounts/candidates?limit=3&cursor="+url.QueryEscape(stabP1.NextCursor), nil, viewerMain, nil, http.StatusOK, &stabP2)
	if len(stabP2.Items) != 3 {
		t.Fatalf("unexpected stabP2: %+v", stabP2)
	}
	for _, it := range stabP2.Items {
		if it.ID <= lastP1 {
			t.Fatalf("cursor pagination regression: stabP2 item %q <= stabP1 last %q", it.ID, lastP1)
		}
	}

	// 8. Validation errors (400): bad limit, malformed cursor, cross-kind cursor.
	for _, badLimit := range []string{"0", "-1", "201", "abc"} {
		doOpsJSON(t, h, http.MethodGet, "/api/v1/environments/main/ops/accounts/candidates?limit="+badLimit, nil, viewerMain, nil, http.StatusBadRequest, nil)
	}
	doOpsJSON(t, h, http.MethodGet, "/api/v1/environments/main/ops/accounts/candidates?cursor=not-valid-base64", nil, viewerMain, nil, http.StatusBadRequest, nil)
	wrongKindCur := httpx.EncodeCursor(map[string]any{"k": "applications", "s": "app-01"})
	var curErr struct {
		Error struct {
			Code    string         `json:"code"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	doOpsJSON(t, h, http.MethodGet, "/api/v1/environments/main/ops/accounts/candidates?cursor="+url.QueryEscape(wrongKindCur), nil, viewerMain, nil, http.StatusBadRequest, &curErr)
	if curErr.Error.Code != httpx.ErrCodeBadRequest || curErr.Error.Details["field"] != "cursor" {
		t.Fatalf("expected 400 BAD_REQUEST field=cursor for wrong-kind cursor, got %+v", curErr)
	}

	// 9. Backward compatibility: legacy GET /ops/accounts & DELETE /ops/accounts/{id} remain intact.
	var legacyList struct {
		Items []jobsapi.ExecutionAccountView `json:"items"`
	}
	legacyRaw := doOpsJSON(t, h, http.MethodGet, "/api/v1/environments/main/ops/accounts", nil, viewerMain, nil, http.StatusOK, &legacyList)
	if strings.Contains(string(legacyRaw), secretVal) {
		t.Fatalf("legacy GET /ops/accounts leaked plaintext secret")
	}
	// 22 + dupA + dupB + wildAcct + insertedBefore + insertedAfter = 27 rows in main!
	if len(legacyList.Items) != 27 {
		t.Fatalf("legacy GET /ops/accounts expected 27 rows (preserving duplicate-username records), got %d", len(legacyList.Items))
	}

	// Delete both inserted accounts via legacy DELETE (requires ops.account:write) and verify candidate list reflects deletion.
	doOpsJSON(t, h, http.MethodDelete, "/api/v1/environments/main/ops/accounts/"+insertedBefore.ID, nil, operatorMain, nil, http.StatusForbidden, nil)
	doOpsJSON(t, h, http.MethodDelete, "/api/v1/environments/main/ops/accounts/"+insertedBefore.ID, nil, admin, nil, http.StatusOK, nil)
	doOpsJSON(t, h, http.MethodDelete, "/api/v1/environments/main/ops/accounts/"+insertedAfter.ID, nil, admin, nil, http.StatusOK, nil)
	var afterDel jobsapi.AccountCandidateListResponse
	doOpsJSON(t, h, http.MethodGet, "/api/v1/environments/main/ops/accounts/candidates?q=aaa-mid-user", nil, viewerMain, nil, http.StatusOK, &afterDel)
	if len(afterDel.Items) != 0 {
		t.Fatalf("deleted account still appeared in candidates: %+v", afterDel)
	}
}

func TestExecutionAccountPagesPostgres(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL")
	}
	db := testkit.FreshDB(t, dsn)
	const password = "Isolated-List-Test-41"
	srv, err := app.New(t.Context(), db, app.Options{AdminPassword: password, EnvironmentDSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	h := srv.Handler(nil)
	admin := loginOpsUser(t, h, "admin", password)
	viewer := createOpsMember(t, h, admin, "main", "list-reader", "只读成员", "Reader-Test!61", "read")
	var env struct{ ID string }
	doOpsJSON(t, h, "POST", "/api/v1/system/environments", map[string]string{"name": "account-list-other", "class": "staging"}, admin, nil, 201, &env)
	if env.ID == "" {
		t.Fatal("other environment")
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), q, args...); err != nil {
			t.Fatal(err)
		}
	}
	const path = "/api/v1/environments/main/ops/accounts"
	read := func(label, uri string, cookie *http.Cookie, want int) []byte {
		t.Helper()
		r := httptest.NewRequest("GET", uri, nil)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		raw := w.Body.Bytes()
		if w.Code != want || !json.Valid(raw) {
			t.Fatalf("%s got %d expected %d", label, w.Code, want)
		}
		for _, private := range []string{"PRIVATE_SENTINEL", `"secret"`, "secret_enc", "ops_execution_accounts", "pq:"} {
			if bytes.Contains(raw, []byte(private)) {
				t.Fatal("unsafe response", label)
			}
		}
		if want == 200 && w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("cache", label)
		}
		if want == 500 && w.Header().Get(httpx.RequestIDHeader) == "" {
			t.Fatal("missing request ID")
		}
		return raw
	}
	get := func(label, query string, page, size, total, rows int) []jobsapi.ExecutionAccountView {
		t.Helper()
		var v jobsapi.ExecutionAccountPage
		raw := read(label, path+query, viewer, 200)
		if json.Unmarshal(raw, &v) != nil || v.Items == nil || v.Total == nil || *v.Total != int64(total) || v.Page != page || v.PageSize != size || len(v.Items) != rows {
			t.Fatalf("%s invalid page %d of %d, got %d", label, page, total, len(v.Items))
		}
		for _, a := range v.Items {
			if a.EnvID != "main" || a.ID == "" || a.HasSecret != (a.ID == "record-001") {
				t.Fatal("identity or secret flag", label)
			}
		}
		return v.Items
	}
	get("empty", "?page=1", 1, 20, 0, 0)
	exec(`INSERT INTO ops_execution_accounts(id,env_id,name,username,auth_kind,secret_enc,description,created_by,created_at,updated_at)
 SELECT 'record-'||k,'main',CASE WHEN i=1 THEN '边界_100%' ELSE '账号 '||i END,
 CASE WHEN i<=2 THEN 'shared' ELSE 'user-'||k END,
 CASE WHEN i=1 THEN 'password' ELSE 'os_user' END, CASE WHEN i=1 THEN 'PRIVATE_SENTINEL' ELSE '' END,
 'description-only','lab','2026-12-02T00:00:00.123456Z','2026-12-02T00:00:00Z'
 FROM generate_series(1,201) i,lateral(SELECT lpad(i::text,3,'0') k)d`)
	exec(`INSERT INTO ops_execution_accounts(id,env_id,name,username,secret_enc) VALUES ('other',$1,'边界_100%','shared','PRIVATE_SENTINEL')`, env.ID)
	var legacy jobsapi.ExecutionAccountPage
	raw := read("legacy", path, viewer, 200)
	if json.Unmarshal(raw, &legacy) != nil || len(legacy.Items) != 200 || legacy.Total != nil || legacy.Page != 0 || legacy.PageSize != 0 {
		t.Fatal("compatibility")
	}
	first := get("first", "?page=1&pageSize=200", 1, 200, 201, 200)
	last := get("last", "?page=2&pageSize=200", 2, 200, 201, 1)
	if !slices.Equal(legacy.Items, first) || first[199].ID != "record-002" || last[0].ID != "record-001" {
		t.Fatal("200/201")
	}
	all := append(first, last...)
	for j, v := range all {
		if v.ID != fmt.Sprintf("record-%03d", 201-j) {
			t.Fatal("unstable order", j)
		}
	}
	for _, size := range []int{10, 20, 50, 100} {
		var records []jobsapi.ExecutionAccountView
		for n := 1; (n-1)*size < 201; n++ {
			label := ""
			if size == 20 {
				label = fmt.Sprintf("page%02d", n)
			}
			records = append(records, get(label, fmt.Sprintf("?page=%d&pageSize=%d", n, size), n, size, 201, min(size, 201-(n-1)*size))...)
		}
		if !slices.Equal(all, records) {
			t.Fatal("record mismatch", size)
		}
	}
	get("past", "?page=12", 12, 20, 201, 0)
	if !slices.Equal(get("shared", "?q=SHARED", 1, 20, 2, 2), all[199:]) {
		t.Fatal("username deduplication")
	}
	if page := get("second", "?q=shared&pageSize=1&page=2", 2, 1, 2, 1); page[0].ID != last[0].ID {
		t.Fatal("filter after paging")
	}
	for j, q := range []string{"边界", "_", "%", "100%"} {
		if !slices.Equal(get(fmt.Sprintf("literal%d", j), "?q="+url.QueryEscape(q), 1, 20, 1, 1), last) {
			t.Fatal("literal")
		}
	}
	get("none", "?q=description-only", 1, 20, 0, 0)
	var candidates jobsapi.AccountCandidateListResponse
	doOpsJSON(t, h, "GET", path+"/candidates?q=shared", nil, viewer, nil, 200, &candidates)
	if len(candidates.Items) != 1 || candidates.Items[0].ID != "shared" {
		t.Fatal("candidate contract changed")
	}
	for j, q := range []string{"page=0", "page=100001", "pageSize=0", "pageSize=201", "q=%00", "q=x&q=y", "page=1&page=2"} {
		var body httpx.ErrorEnvelope
		if json.Unmarshal(read(fmt.Sprintf("invalid%d", j), path+"?"+q, viewer, 400), &body) != nil || body.Error.Code != "BAD_REQUEST" || body.Error.Details["field"] == nil {
			t.Fatal("invalid query")
		}
	}
	read("anon", path+"?page=0", nil, 401)
	other := strings.Replace(path, "/main/", "/"+env.ID+"/", 1)
	read("denied", other+"?page=1", viewer, 404)
	read("other", other+"?page=1", admin, 200)
	exec(`DELETE FROM iam_memberships WHERE project_id='main' AND user_id=(SELECT id FROM iam_users WHERE username='list-reader')`)
	read("revoked", path+"?page=11", viewer, 404)
	exec(`INSERT INTO iam_memberships(project_id,user_id,role,level) SELECT 'main',id,'viewer','read' FROM iam_users WHERE username='list-reader'`)
	if !slices.Equal(get("restored", "?page=11", 11, 20, 201, 1), last) {
		t.Fatal("restoration")
	}
	exec("ALTER TABLE ops_execution_accounts RENAME TO unavailable_accounts")
	read("failure", path+"?page=1", viewer, 500)
	t.Log("evidence same time 201 rows, 200+1, repeated username, 10/20/50/100, other environment, revocation and restoration")
}

func TestOpsAccountsP611BoundaryAndRevocationPostgres(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL")
	}
	ctx := t.Context()
	db := testkit.FreshDB(t, dsn)
	const adminPass = "P611-Admin-Guard!2026"
	srv, err := app.New(ctx, db, app.Options{
		AdminPassword:  adminPass,
		EnvironmentDSN: dsn,
		Delivery:       delivwire.Options{CredentialKey: strings.Repeat("9d", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	h := srv.Handler(nil)
	admin := loginOpsUser(t, h, "admin", adminPass)

	var envB struct {
		ID string `json:"id"`
	}
	doOpsJSON(t, h, http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name":  "P611隔离环境B",
		"class": "staging",
	}, admin, nil, http.StatusCreated, &envB)
	if envB.ID == "" {
		t.Fatal("failed to create envB")
	}

	readMain := createOpsMember(t, h, admin, "main", "p611-read", "只读成员", "P611Read!2026a", "read")
	operateMain := createOpsMember(t, h, admin, "main", "p611-operate", "实施成员", "P611Oper!2026b", "operate")
	manageMain := createOpsMember(t, h, admin, "main", "p611-manage", "环境管理", "P611Mng!2026c", "manage")

	const (
		mainBase   = "/api/v1/environments/main/ops/accounts"
		secretPass = "P611-PRIVATE-PASS-SENTINEL"
		secretKey  = "P611-PRIVATE-SSH-KEY-SENTINEL"
	)
	envBBase := "/api/v1/environments/" + envB.ID + "/ops/accounts"

	callRaw := func(label, method, uri, rawBody string, cookie *http.Cookie, headers map[string]string, want int) (*httptest.ResponseRecorder, []byte) {
		t.Helper()
		req := httptest.NewRequest(method, uri, strings.NewReader(rawBody))
		if rawBody != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		body := rec.Body.Bytes()
		if rec.Code != want {
			t.Fatalf("%s (%s %s): HTTP %d, want %d; body=%s", label, method, uri, rec.Code, want, string(body))
		}
		for _, leaked := range []string{secretPass, secretKey, `"secret"`, "secret_enc", "sealed:", "ops_execution_accounts", "pq:"} {
			if bytes.Contains(body, []byte(leaked)) {
				t.Fatalf("%s leaked sensitive marker %q in response: %s", label, leaked, string(body))
			}
		}
		return rec, body
	}

	// 1. Role matrix on POST/DELETE: read & operate get 403; manage succeeds in own env and gets 404 in envB.
	for _, tc := range []struct {
		label  string
		cookie *http.Cookie
	}{
		{"read-create", readMain},
		{"operate-create", operateMain},
	} {
		callRaw(tc.label, http.MethodPost, mainBase, `{"name":"越权账号","username":"denied"}`, tc.cookie, nil, http.StatusForbidden)
	}
	callRaw("manage-other-env-create", http.MethodPost, envBBase, `{"name":"跨环境创建","username":"cross"}`, manageMain, nil, http.StatusNotFound)

	// 2. G05 field validation on POST /ops/accounts: invalid authKind & NUL bytes return 422 (never 409/500) with zero writes.
	assertCreate422 := func(label, rawBody string, wantFields []string) {
		t.Helper()
		_, raw := callRaw(label, http.MethodPost, mainBase, rawBody, manageMain, nil, http.StatusUnprocessableEntity)
		var env struct {
			Error struct {
				Code    string `json:"code"`
				Details struct {
					Fields []httpx.FieldError `json:"fields"`
				} `json:"details"`
			} `json:"error"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("%s decode: %v", label, err)
		}
		if env.Error.Code != httpx.ErrCodeValidationFailed {
			t.Fatalf("%s error.code=%q want %q", label, env.Error.Code, httpx.ErrCodeValidationFailed)
		}
		got := make([]string, 0, len(env.Error.Details.Fields))
		for _, f := range env.Error.Details.Fields {
			got = append(got, f.Field)
		}
		if !slices.Equal(got, wantFields) {
			t.Fatalf("%s fields=%v want %v (body=%s)", label, got, wantFields, string(raw))
		}
	}
	assertCreate422("invalid-authKind", `{"name":"非法类型","username":"runner","authKind":"kerberos","secret":"`+secretPass+`"}`, []string{"authKind"})
	assertCreate422("missing-name-and-bad-authKind", `{"name":" ","username":"runner","authKind":"root_sudo","secret":"`+secretPass+`"}`, []string{"name", "authKind"})
	assertCreate422("nul-name", `{"name":"a\u0000b","username":"runner"}`, []string{"name"})
	assertCreate422("nul-username", `{"name":"ok-name","username":"u\u0000x"}`, []string{"username"})
	assertCreate422("nul-description", `{"name":"ok-name","username":"runner","description":"d\u0000e"}`, []string{"description"})

	var rowCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM ops_execution_accounts`).Scan(&rowCount); err != nil || rowCount != 0 {
		t.Fatalf("rejected creates mutated DB: count=%d err=%v", rowCount, err)
	}

	// 3. Persistence, trimmed audit, encrypted secret, same username with distinct IDs, cross-env same name, and COLLATE "C" ordering.
	createAccount := func(base, idemKey string, cookie *http.Cookie, headers map[string]string, payload map[string]any) jobsapi.ExecutionAccountView {
		t.Helper()
		hdr := map[string]string{}
		for k, v := range headers {
			hdr[k] = v
		}
		if idemKey != "" {
			hdr[httpx.IdempotencyKeyHeader] = idemKey
		}
		rawReq, _ := json.Marshal(payload)
		rec, rawResp := callRaw("create-"+idemKey, http.MethodPost, base, string(rawReq), cookie, hdr, http.StatusCreated)
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("create %s missing Cache-Control: no-store", idemKey)
		}
		var v jobsapi.ExecutionAccountView
		if err := json.Unmarshal(rawResp, &v); err != nil || v.ID == "" {
			t.Fatalf("decode created account: err=%v body=%s", err, string(rawResp))
		}
		return v
	}

	acctShared1 := createAccount(mainBase, "p611-idem-shared-1", manageMain, nil, map[string]any{
		"name": " 共享账号甲 ", "username": " shared-runner ", "authKind": "os_user", "description": " 仅系统用户 ",
	})
	acctShared2 := createAccount(mainBase, "p611-idem-shared-2", manageMain, nil, map[string]any{
		"name": "共享账号乙", "username": "shared-runner", "authKind": "password", "secret": secretPass, "description": "口令凭据账号",
	})
	acctSSH := createAccount(mainBase, "p611-idem-ssh", manageMain, nil, map[string]any{
		"name": "密钥账号", "username": "Alpha-01", "authKind": "ssh_key", "secret": secretKey, "description": "大写前缀",
	})
	acctDash := createAccount(mainBase, "p611-idem-dash", manageMain, nil, map[string]any{
		"name": "连字符账号", "username": "alpha-03", "authKind": "os_user", "description": "ASCII 45",
	})
	acctUnder := createAccount(mainBase, "p611-idem-under", manageMain, nil, map[string]any{
		"name": "下划线账号", "username": "alpha_02", "authKind": "os_user", "description": "ASCII 95",
	})
	acctEnvB := createAccount(envBBase, "p611-idem-envb", admin, nil, map[string]any{
		"name": "共享账号甲", "username": "shared-runner", "authKind": "password", "secret": secretPass, "description": "环境B同名记录",
	})
	if acctShared1.ID == acctShared2.ID || acctShared1.Name != "共享账号甲" || acctShared1.Username != "shared-runner" || acctShared1.HasSecret || !acctShared2.HasSecret || !acctSSH.HasSecret {
		t.Fatalf("unexpected created views: s1=%+v s2=%+v ssh=%+v", acctShared1, acctShared2, acctSSH)
	}

	// Read the exact record, not another account with the same name or username.
	detail := func(want jobsapi.ExecutionAccountView, cookie *http.Cookie) {
		t.Helper()
		rec, raw := callRaw("detail", http.MethodGet, mainBase+"/"+want.ID, "", cookie, nil, 200)
		var got jobsapi.ExecutionAccountView
		if json.Unmarshal(raw, &got) != nil || rec.Header().Get("Cache-Control") != "no-store" || got.UpdatedAt.IsZero() {
			t.Fatal("missing account metadata or cache protection")
		}
		if got.UpdatedAt.Sub(want.UpdatedAt).Abs() >= time.Microsecond {
			t.Fatal("stored update time differs")
		}
		got.UpdatedAt = want.UpdatedAt
		if got != want {
			t.Fatal("detail differs from the requested account")
		}
	}
	for _, want := range []jobsapi.ExecutionAccountView{acctShared1, acctShared2, acctSSH} {
		detail(want, readMain)
	}
	callRaw("detail-cross-env", http.MethodGet, mainBase+"/"+acctEnvB.ID, "", admin, nil, 404)
	callRaw("detail-other-scope", http.MethodGet, envBBase+"/"+acctShared1.ID, "", admin, nil, 404)
	callRaw("detail-nul", http.MethodGet, mainBase+"/bad%00id", "", admin, nil, 404)
	callRaw("detail-anonymous", http.MethodGet, mainBase+"/"+acctShared1.ID, "", nil, nil, 401)

	// Duplicate name in same env returns 409 CONFLICT.
	_, dupRaw := callRaw("dup-name-409", http.MethodPost, mainBase, `{"name":"共享账号甲","username":"other-user"}`, manageMain, nil, http.StatusConflict)
	var dupErr httpx.ErrorEnvelope
	if json.Unmarshal(dupRaw, &dupErr) != nil || dupErr.Error.Code != httpx.ErrCodeConflict {
		t.Fatalf("duplicate name expected CONFLICT, got %s", string(dupRaw))
	}

	// Verify DB encryption and audit cleanliness (no secret, trimmed name/username).
	for _, id := range []string{acctShared2.ID, acctSSH.ID} {
		var sealed string
		if err := db.QueryRowContext(ctx, `SELECT secret_enc FROM ops_execution_accounts WHERE id=$1`, id).Scan(&sealed); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(sealed, "sealed:") || strings.Contains(sealed, secretPass) || strings.Contains(sealed, secretKey) {
			t.Fatalf("bad secret_enc for %s: %q", id, sealed)
		}
	}
	var auditDetail string
	if err := db.QueryRowContext(ctx, `SELECT detail::text FROM audit_env_events WHERE project_id='main' AND action='ops.account.create' AND resource_id=$1`, acctShared1.ID).Scan(&auditDetail); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(auditDetail, `"name": "共享账号甲"`) && !strings.Contains(auditDetail, `"name":"共享账号甲"`) ||
		!strings.Contains(auditDetail, `"username": "shared-runner"`) && !strings.Contains(auditDetail, `"username":"shared-runner"`) {
		t.Fatalf("expected trimmed name/username in audit detail, got %s", auditDetail)
	}
	var secretAuditHits int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM audit_env_events WHERE detail::text LIKE '%SENTINEL%'`).Scan(&secretAuditHits); err != nil || secretAuditHits != 0 {
		t.Fatalf("secret leaked into audit_env_events: hits=%d err=%v", secretAuditHits, err)
	}

	// Management list distinguishes same username by ID; candidates deduplicate by username in deterministic C byte order.
	var mgmtShared jobsapi.ExecutionAccountPage
	doOpsJSON(t, h, http.MethodGet, mainBase+"?page=1&pageSize=20&q=shared-runner", nil, readMain, nil, http.StatusOK, &mgmtShared)
	if mgmtShared.Total == nil || *mgmtShared.Total != 2 || len(mgmtShared.Items) != 2 || mgmtShared.Items[0].ID == mgmtShared.Items[1].ID {
		t.Fatalf("management list must distinguish same username by ID: %+v", mgmtShared)
	}

	var candIDs []string
	cursor := ""
	var savedCursorPage1 string
	for step := 0; step < 10; step++ {
		u := mainBase + "/candidates?limit=2"
		if cursor != "" {
			u += "&cursor=" + url.QueryEscape(cursor)
		}
		rec, raw := callRaw(fmt.Sprintf("cand-page-%d", step), http.MethodGet, u, "", manageMain, nil, http.StatusOK)
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("candidates missing Cache-Control: no-store")
		}
		var page jobsapi.AccountCandidateListResponse
		if err := json.Unmarshal(raw, &page); err != nil {
			t.Fatal(err)
		}
		for _, it := range page.Items {
			candIDs = append(candIDs, it.ID)
		}
		if step == 0 {
			savedCursorPage1 = page.NextCursor
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	wantOrder := []string{"Alpha-01", "alpha-03", "alpha_02", "shared-runner"}
	if !slices.Equal(candIDs, wantOrder) {
		t.Fatalf("candidate order/dedup = %v, want %v (C byte order)", candIDs, wantOrder)
	}
	if savedCursorPage1 == "" {
		t.Fatal("expected non-empty savedCursorPage1")
	}

	// 4. Candidate query & cursor hardening (400 BAD_REQUEST, never 500 or silent 200).
	nulCursor := httpx.EncodeCursor(map[string]any{"k": "ops-accounts", "u": "a\x00b", "s": "forged"})
	assertCand400 := func(label, uri string, cookie *http.Cookie, wantField string) {
		t.Helper()
		_, raw := callRaw(label, http.MethodGet, uri, "", cookie, nil, http.StatusBadRequest)
		var env httpx.ErrorEnvelope
		if json.Unmarshal(raw, &env) != nil || env.Error.Code != httpx.ErrCodeBadRequest || env.Error.Details["field"] != wantField {
			t.Fatalf("%s expected 400 BAD_REQUEST field=%q, got %s", label, wantField, string(raw))
		}
	}
	assertCand400("cand-q-nul", mainBase+"/candidates?q=%00", manageMain, "q")
	assertCand400("cand-bad-pct", mainBase+"/candidates?q=%ZZ", manageMain, "q")
	assertCand400("cand-dup-q", mainBase+"/candidates?q=a&q=b", manageMain, "q")
	assertCand400("cand-dup-limit", mainBase+"/candidates?limit=1&limit=2", manageMain, "limit")
	assertCand400("cand-dup-cursor", mainBase+"/candidates?cursor=a&cursor=b", manageMain, "cursor")
	assertCand400("cand-cursor-and-before", mainBase+"/candidates?cursor="+url.QueryEscape(savedCursorPage1)+"&before="+url.QueryEscape(savedCursorPage1), manageMain, "cursor")
	assertCand400("cand-nul-forged-cursor", mainBase+"/candidates?cursor="+url.QueryEscape(nulCursor), manageMain, "cursor")
	assertCand400("cand-padded-cursor", mainBase+"/candidates?cursor=%20"+url.QueryEscape(savedCursorPage1)+"%20", manageMain, "cursor")
	assertCand400("cand-cross-query-cursor", mainBase+"/candidates?q=alpha&cursor="+url.QueryEscape(savedCursorPage1), manageMain, "cursor")
	assertCand400("cand-cross-actor-cursor", mainBase+"/candidates?cursor="+url.QueryEscape(savedCursorPage1), readMain, "cursor")

	// Cross-env cursor check (admin can access both envs, so cursor from main replayed in envB must fail 400).
	var adminMainP1 jobsapi.AccountCandidateListResponse
	doOpsJSON(t, h, http.MethodGet, mainBase+"/candidates?limit=1", nil, admin, nil, http.StatusOK, &adminMainP1)
	if adminMainP1.NextCursor == "" {
		t.Fatal("expected adminMainP1.NextCursor")
	}
	assertCand400("cand-cross-env-cursor", envBBase+"/candidates?limit=1&cursor="+url.QueryEscape(adminMainP1.NextCursor), admin, "cursor")

	// 5. Partial & full deletion of shared username, cross-env delete 404, NUL ID delete 404.
	callRaw("del-operate-403", http.MethodDelete, mainBase+"/"+acctShared1.ID, "", operateMain, nil, http.StatusForbidden)
	callRaw("del-cross-env-404", http.MethodDelete, mainBase+"/"+acctEnvB.ID, "", manageMain, nil, http.StatusNotFound)
	callRaw("del-nul-id-404", http.MethodDelete, mainBase+"/bad%00id", "", manageMain, nil, http.StatusNotFound)

	delRec, _ := callRaw("del-shared-1", http.MethodDelete, mainBase+"/"+acctShared1.ID, "", manageMain, nil, http.StatusOK)
	if delRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("delete missing Cache-Control: no-store")
	}
	callRaw("detail-deleted", http.MethodGet, mainBase+"/"+acctShared1.ID, "", readMain, nil, 404)
	detail(acctShared2, readMain)
	var afterOneDel jobsapi.ExecutionAccountPage
	doOpsJSON(t, h, http.MethodGet, mainBase+"?page=1&pageSize=20&q=shared-runner", nil, readMain, nil, http.StatusOK, &afterOneDel)
	if afterOneDel.Total == nil || *afterOneDel.Total != 1 || len(afterOneDel.Items) != 1 || afterOneDel.Items[0].ID != acctShared2.ID {
		t.Fatalf("after deleting first shared record, expected only %s, got %+v", acctShared2.ID, afterOneDel)
	}
	var candAfterOne jobsapi.AccountCandidateListResponse
	doOpsJSON(t, h, http.MethodGet, mainBase+"/candidates?q=shared-runner", nil, readMain, nil, http.StatusOK, &candAfterOne)
	if len(candAfterOne.Items) != 1 || candAfterOne.Items[0].ID != "shared-runner" {
		t.Fatalf("candidate should still exist while second shared record remains: %+v", candAfterOne)
	}

	callRaw("del-shared-2", http.MethodDelete, mainBase+"/"+acctShared2.ID, "", manageMain, nil, http.StatusOK)
	var candAfterBoth jobsapi.AccountCandidateListResponse
	doOpsJSON(t, h, http.MethodGet, mainBase+"/candidates?q=shared-runner", nil, readMain, nil, http.StatusOK, &candAfterBoth)
	if len(candAfterBoth.Items) != 0 {
		t.Fatalf("candidate should vanish once all shared records are deleted: %+v", candAfterBoth)
	}
	// A stale form cannot submit an inline job after the last local
	// registration disappears. A live namesake in another environment is irrelevant.
	before := snapshotOpsDB(t, ctx, db)
	for _, tc := range []struct{ end, body string }{
		{"commands", `{"executeUser":"shared-runner","hosts":["fixture"],"scriptDigest":"test"}`},
		{"file-dispatch", `{"executeUser":"shared-runner","hosts":["fixture"],"path":"/tmp/test"}`},
	} {
		rec, raw := callRaw("removed-"+tc.end, http.MethodPost, jobBase+"/ops/"+tc.end, tc.body, operateMain, nil, 422)
		assertG05Validation(t, tc.end, rec.Code, raw, []string{"executeUser"})
	}
	if before != snapshotOpsDB(t, ctx, db) {
		t.Fatal("deleted account admitted work")
	}
	reused := createAccount(mainBase, "p611-reuse", manageMain, nil, map[string]any{"name": acctShared1.Name, "username": acctShared1.Username})
	if reused.ID == acctShared1.ID {
		t.Fatal("reused hidden ID")
	}
	detail(reused, readMain)
	callRaw("deleted-after-reuse", http.MethodGet, mainBase+"/"+acctShared1.ID, "", admin, nil, 404)
	// envB record must remain intact.
	var envBList jobsapi.ExecutionAccountPage
	doOpsJSON(t, h, http.MethodGet, envBBase+"?page=1&pageSize=20", nil, admin, nil, http.StatusOK, &envBList)
	if envBList.Total == nil || *envBList.Total != 1 || envBList.Items[0].ID != acctEnvB.ID {
		t.Fatalf("envB account unexpectedly modified: %+v", envBList)
	}

	// 6. Revocation (失权): downgrade, membership removal, user disable, session logout, and PAT create/revoke.
	var managePAT struct {
		Item struct {
			ID string `json:"id"`
		} `json:"item"`
		Token string `json:"token"`
	}
	doOpsJSON(t, h, http.MethodPost, "/api/v1/me/tokens", map[string]any{"name": "p611-manage-pat", "expiresInDays": 1}, manageMain, nil, http.StatusCreated, &managePAT)
	var readPAT struct {
		Item struct {
			ID string `json:"id"`
		} `json:"item"`
		Token string `json:"token"`
	}
	doOpsJSON(t, h, http.MethodPost, "/api/v1/me/tokens", map[string]any{"name": "p611-read-pat", "expiresInDays": 1}, readMain, nil, http.StatusCreated, &readPAT)

	manageAuth := map[string]string{"Authorization": "Bearer " + managePAT.Token}
	readAuth := map[string]string{"Authorization": "Bearer " + readPAT.Token}

	// PAT works according to member level.
	callRaw("pat-read-list", http.MethodGet, mainBase+"?page=1&pageSize=20", "", nil, readAuth, http.StatusOK)
	callRaw("pat-read-cand", http.MethodGet, mainBase+"/candidates", "", nil, readAuth, http.StatusOK)
	callRaw("pat-read-create-403", http.MethodPost, mainBase, `{"name":"只读令牌创建","username":"pat-ro"}`, nil, readAuth, http.StatusForbidden)
	patAcct := createAccount(mainBase, "p611-pat-create", nil, manageAuth, map[string]any{"name": "令牌创建账号", "username": "pat-runner"})
	callRaw("pat-manage-delete", http.MethodDelete, mainBase+"/"+patAcct.ID, "", nil, manageAuth, http.StatusOK)

	// Cross-subjectType cursor (cookie cursor replayed with same user's PAT) -> 400.
	callRaw("pat-replay-cookie-cursor-400", http.MethodGet, mainBase+"/candidates?cursor="+url.QueryEscape(savedCursorPage1), "", nil, manageAuth, http.StatusBadRequest)

	// The revoked token must also lose detail access.
	doOpsJSON(t, h, http.MethodDelete, "/api/v1/me/tokens/"+managePAT.Item.ID, nil, manageMain, nil, http.StatusOK, nil)
	callRaw("revoked-pat-detail", http.MethodGet, mainBase+"/"+acctDash.ID, "", nil, manageAuth, 401)
	callRaw("revoked-pat-list-401", http.MethodGet, mainBase+"?page=1", "", nil, manageAuth, http.StatusUnauthorized)
	callRaw("revoked-pat-cand-401", http.MethodGet, mainBase+"/candidates", "", nil, manageAuth, http.StatusUnauthorized)
	callRaw("revoked-pat-create-401", http.MethodPost, mainBase, `{"name":"吊销后创建","username":"u"}`, nil, manageAuth, http.StatusUnauthorized)
	callRaw("revoked-pat-delete-401", http.MethodDelete, mainBase+"/"+acctDash.ID, "", nil, manageAuth, http.StatusUnauthorized)

	// Downgrade manage -> operate: read/candidates remain 200; create (even replaying earlier Idempotency-Key) & delete become 403.
	if _, err := db.ExecContext(ctx, `UPDATE iam_memberships SET level='operate', role='operator' WHERE project_id='main' AND user_id=(SELECT id FROM iam_users WHERE username='p611-manage')`); err != nil {
		t.Fatal(err)
	}
	detail(acctDash, manageMain)
	callRaw("downgraded-list-200", http.MethodGet, mainBase+"?page=1", "", manageMain, nil, http.StatusOK)
	callRaw("downgraded-cand-200", http.MethodGet, mainBase+"/candidates?limit=2&cursor="+url.QueryEscape(savedCursorPage1), "", manageMain, nil, http.StatusOK)
	callRaw("downgraded-create-replay-403", http.MethodPost, mainBase, `{"name":" 共享账号甲 ","username":" shared-runner ","authKind":"os_user","description":" 仅系统用户 "}`, manageMain, map[string]string{httpx.IdempotencyKeyHeader: "p611-idem-shared-1"}, http.StatusForbidden)
	callRaw("downgraded-delete-403", http.MethodDelete, mainBase+"/"+acctDash.ID, "", manageMain, nil, http.StatusForbidden)

	// Remove membership: all reads and writes are denied, even with a valid cursor.
	if _, err := db.ExecContext(ctx, `DELETE FROM iam_memberships WHERE project_id='main' AND user_id=(SELECT id FROM iam_users WHERE username='p611-manage')`); err != nil {
		t.Fatal(err)
	}
	callRaw("removed-detail", http.MethodGet, mainBase+"/"+acctDash.ID, "", manageMain, nil, 404)
	callRaw("unmembered-list-404", http.MethodGet, mainBase+"?page=1", "", manageMain, nil, http.StatusNotFound)
	callRaw("unmembered-cand-404", http.MethodGet, mainBase+"/candidates?limit=2&cursor="+url.QueryEscape(savedCursorPage1), "", manageMain, nil, http.StatusNotFound)
	callRaw("unmembered-create-404", http.MethodPost, mainBase, `{"name":"无成员","username":"u"}`, manageMain, nil, http.StatusNotFound)
	callRaw("unmembered-delete-404", http.MethodDelete, mainBase+"/"+acctDash.ID, "", manageMain, nil, http.StatusNotFound)

	// Restore membership and verify detail before disabling both users.
	if _, err := db.ExecContext(ctx, `INSERT INTO iam_memberships(project_id,user_id,role,level) SELECT 'main',id,'admin','manage' FROM iam_users WHERE username='p611-manage'`); err != nil {
		t.Fatal(err)
	}
	detail(acctDash, manageMain)
	if _, err := db.ExecContext(ctx, `UPDATE iam_users SET account_status='disabled' WHERE username IN ('p611-manage','p611-read')`); err != nil {
		t.Fatal(err)
	}
	callRaw("disabled-detail", http.MethodGet, mainBase+"/"+acctDash.ID, "", manageMain, nil, 401)
	callRaw("disabled-cookie-list-401", http.MethodGet, mainBase+"?page=1", "", manageMain, nil, http.StatusUnauthorized)
	callRaw("disabled-cookie-cand-401", http.MethodGet, mainBase+"/candidates", "", manageMain, nil, http.StatusUnauthorized)
	callRaw("disabled-cookie-create-401", http.MethodPost, mainBase, `{"name":"停用创建","username":"u"}`, manageMain, nil, http.StatusUnauthorized)
	callRaw("disabled-cookie-delete-401", http.MethodDelete, mainBase+"/"+acctDash.ID, "", manageMain, nil, http.StatusUnauthorized)
	callRaw("disabled-pat-cand-401", http.MethodGet, mainBase+"/candidates", "", nil, readAuth, http.StatusUnauthorized)

	// Logout active session (operateMain) -> immediate 401.
	doOpsJSON(t, h, http.MethodPost, "/api/v1/logout", map[string]any{}, operateMain, nil, http.StatusOK, nil)
	callRaw("logged-out-list-401", http.MethodGet, mainBase+"?page=1", "", operateMain, nil, http.StatusUnauthorized)
	callRaw("logged-out-cand-401", http.MethodGet, mainBase+"/candidates", "", operateMain, nil, http.StatusUnauthorized)

	// 7. DB outage on POST /ops/accounts returns 500 INTERNAL_ERROR (not 409 CONFLICT) without leaking SQL internals.
	if _, err := db.ExecContext(ctx, `ALTER TABLE ops_execution_accounts RENAME TO unavailable_p611_accounts`); err != nil {
		t.Fatal(err)
	}
	callRaw("db-outage-detail", http.MethodGet, mainBase+"/"+acctDash.ID, "", admin, nil, 500)
	failRec, failRaw := callRaw("db-outage-create-500", http.MethodPost, mainBase, `{"name":"断库创建","username":"u"}`, admin, nil, http.StatusInternalServerError)
	if failRec.Header().Get(httpx.RequestIDHeader) == "" {
		t.Fatal("500 response missing X-Request-Id")
	}
	var failEnv httpx.ErrorEnvelope
	if json.Unmarshal(failRaw, &failEnv) != nil || failEnv.Error.Code != httpx.ErrCodeInternal {
		t.Fatalf("expected INTERNAL_ERROR on DB outage, got %s", string(failRaw))
	}
	_ = acctUnder
}
