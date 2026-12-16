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
