package environment_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"hiops/internal/app"
	delivwire "hiops/internal/delivery/wire"
	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/testkit"
)

func TestEnvironmentCandidatesOpenAPIAndSchemaSync(t *testing.T) {
	doc := app.CollectOpenAPIDocument()
	for _, tc := range []struct {
		path string
	}{
		{"/environments/{project}/applications"},
		{"/environments/{project}/deployment-targets"},
	} {
		methods, ok := doc.Paths[tc.path]
		if !ok {
			t.Fatalf("OpenAPI missing path %s", tc.path)
		}
		op, ok := methods["get"].(map[string]any)
		if !ok {
			t.Fatalf("OpenAPI missing GET on %s", tc.path)
		}
		if scope, _ := op["x-hiops-scope"].(string); scope != string(httpx.ScopeEnvironment) {
			t.Errorf("GET %s x-hiops-scope = %q, want %q", tc.path, scope, httpx.ScopeEnvironment)
		}
		perms, _ := op["x-hiops-permissions"].([]string)
		if !slices.Contains(perms, perm.PermEnvSettingsRead) {
			t.Errorf("GET %s x-hiops-permissions = %v, want %s", tc.path, perms, perm.PermEnvSettingsRead)
		}
		if summary, _ := op["summary"].(string); strings.TrimSpace(summary) == "" {
			t.Errorf("GET %s missing summary", tc.path)
		}
		resps, _ := op["responses"].(map[string]any)
		resp200, _ := resps["200"].(map[string]any)
		content, _ := resp200["content"].(map[string]any)
		appJSON, _ := content["application/json"].(map[string]any)
		schema, _ := appJSON["schema"].(map[string]any)
		if ref, _ := schema["$ref"].(string); ref == "" {
			t.Errorf("GET %s 200 response missing $ref schema, got %+v", tc.path, schema)
		}
	}

	if typos := openapi.CheckISS24Typos(doc); len(typos) > 0 {
		t.Fatalf("ISS-24 typos found: %v", typos)
	}
	wantTS := openapi.GenerateTypeScript(doc)
	tsPath := filepath.Join("..", "..", "..", "..", "frontend", "src", "api", "schema.d.ts")
	gotBytes, err := os.ReadFile(tsPath)
	if err != nil {
		t.Fatalf("read %s: %v", tsPath, err)
	}
	if string(gotBytes) != wantTS {
		t.Fatalf("%s is out of date with offline OpenAPI; run: go run ./tools/genapitypes", tsPath)
	}
}

func doEnvJSON(t *testing.T, h http.Handler, method, path string, body any, cookie *http.Cookie, headers map[string]string, wantStatus int, dst any) []byte {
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
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != wantStatus {
		t.Fatalf("%s %s: HTTP %d, want %d; body=%s", method, path, rec.Code, wantStatus, rec.Body.String())
	}
	if dst != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), dst); err != nil {
			t.Fatalf("%s %s decode %s: %v", method, path, rec.Body.String(), err)
		}
	}
	return rec.Body.Bytes()
}

func loginUser(t *testing.T, h http.Handler, username, password string) *http.Cookie {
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

func createActiveMember(t *testing.T, h http.Handler, admin *http.Cookie, envID, username, displayName, finalPass, level string) *http.Cookie {
	t.Helper()
	var created struct {
		Account struct {
			ID string `json:"id"`
		} `json:"account"`
		TemporaryPassword string `json:"temporaryPassword"`
	}
	doEnvJSON(t, h, http.MethodPost, "/api/v1/accounts", map[string]any{
		"username": username,
		"name":     displayName,
	}, admin, nil, http.StatusCreated, &created)
	doEnvJSON(t, h, http.MethodPut, "/api/v1/system/environments/"+envID+"/members/"+created.Account.ID, map[string]any{
		"level": level,
	}, admin, nil, http.StatusOK, nil)
	tempCookie := loginUser(t, h, username, created.TemporaryPassword)
	doEnvJSON(t, h, http.MethodPost, "/api/v1/me/password", map[string]any{
		"current": created.TemporaryPassword,
		"new":     finalPass,
	}, tempCookie, nil, http.StatusOK, nil)
	return loginUser(t, h, username, finalPass)
}

func TestEnvironmentApplicationAndTargetCandidatesG03Postgres(t *testing.T) {
	ctx := context.Background()
	dsn := testkit.PostgresDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const adminPass = "G03-Admin-Pass!2026"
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
	admin := loginUser(t, h, "admin", adminPass)

	// 1. Runtime OpenAPI includes both G03 candidate routes and matches offline spec.
	var runtimeDoc openapi.Document
	doEnvJSON(t, h, http.MethodGet, "/api/v1/openapi.json", nil, admin, nil, http.StatusOK, &runtimeDoc)
	for _, p := range []string{"/environments/{project}/applications", "/environments/{project}/deployment-targets"} {
		if runtimeDoc.Paths[p]["get"] == nil {
			t.Fatalf("runtime openapi.json missing GET %s", p)
		}
	}

	// 2. Empty state on fresh main applications: items must be [] (non-null) and nextCursor "".
	emptyRaw := doEnvJSON(t, h, http.MethodGet, "/api/v1/environments/main/applications", nil, admin, nil, http.StatusOK, nil)
	if !strings.Contains(string(emptyRaw), `"items":[]`) {
		t.Fatalf("empty applications response must serialize items as [], got %s", emptyRaw)
	}
	var emptyResp environment.CandidateListResponse
	if err := json.Unmarshal(emptyRaw, &emptyResp); err != nil || len(emptyResp.Items) != 0 || emptyResp.NextCursor != "" {
		t.Fatalf("unexpected empty applications response: err=%v resp=%+v", err, emptyResp)
	}

	// 3. Create second environment env-beta and role-scoped members for isolation tests.
	var envBeta struct {
		ID string `json:"id"`
	}
	doEnvJSON(t, h, http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name":          "隔离测试环境",
		"class":         "staging",
		"defaultTarget": "staging",
	}, admin, nil, http.StatusCreated, &envBeta)
	if envBeta.ID == "" {
		t.Fatal("failed to create second environment")
	}

	viewerMain := createActiveMember(t, h, admin, "main", "g03-viewer-main", "主环境只读", "G03Viewer!2026a", "read")
	operatorMain := createActiveMember(t, h, admin, "main", "g03-op-main", "主环境实施", "G03Operat!2026b", "operate")
	viewerBeta := createActiveMember(t, h, admin, envBeta.ID, "g03-viewer-beta", "测试环境只读", "G03BetaVw!2026c", "read")

	sendSettings := func(envID, key string, payload map[string]any) {
		t.Helper()
		doEnvJSON(t, h, http.MethodPost, "/api/v1/environments/"+envID+"/settings/commands", payload, admin, map[string]string{
			httpx.IdempotencyKeyHeader: key,
		}, http.StatusOK, nil)
	}

	// 4. Seed 22 active apps + 3 archived apps in main via original settings/commands.
	for i := 1; i <= 22; i++ {
		slug := fmt.Sprintf("app-%02d", i)
		name := fmt.Sprintf("业务应用 %02d", i)
		desc := fmt.Sprintf("核心服务说明 %02d", i)
		if i == 5 {
			name = "支付核心"
			desc = "100% 扣费_核心引擎"
		}
		sendSettings("main", "seed-app-"+slug, map[string]any{
			"action":      "app",
			"slug":        slug,
			"name":        name,
			"description": desc,
			"archived":    false,
			"revision":    0,
		})
	}
	for _, arch := range []struct{ slug, name, desc string }{
		{"app-00-old", "历史计费", "旧账务系统"},
		{"app-12-old", "旧版订单", "已迁移下线"},
		{"app-99-old", "下线报表", "不再维护"},
	} {
		sendSettings("main", "seed-arch-"+arch.slug, map[string]any{
			"action":      "app",
			"slug":        arch.slug,
			"name":        arch.name,
			"description": arch.desc,
			"archived":    true,
			"revision":    0,
		})
	}
	// Seed isolated app and target in env-beta.
	sendSettings(envBeta.ID, "seed-beta-app", map[string]any{
		"action":      "app",
		"slug":        "beta-only-app",
		"name":        "仅测试环境应用",
		"description": "环境隔离验证",
		"archived":    false,
		"revision":    0,
	})
	sendSettings(envBeta.ID, "seed-beta-target", map[string]any{
		"action":    "environment",
		"slug":      "beta-only-target",
		"name":      "测试专用目标",
		"protected": false,
		"revision":  0,
	})

	// Seed 20 extra deployment targets in main (built-in 3 + 20 = 23 total).
	for i := 1; i <= 20; i++ {
		slug := fmt.Sprintf("target-%02d", i)
		name := fmt.Sprintf("部署区 %02d", i)
		protected := false
		if i == 5 {
			name = "灾备生产_核心"
			protected = true
		}
		sendSettings("main", "seed-target-"+slug, map[string]any{
			"action":    "environment",
			"slug":      slug,
			"name":      name,
			"protected": protected,
			"revision":  0,
		})
	}

	// 5. Applications: default limit=20, cursor pagination, archived disabled & reason, active-first ordering.
	var appPage1 environment.CandidateListResponse
	doEnvJSON(t, h, http.MethodGet, "/api/v1/environments/main/applications", nil, viewerMain, nil, http.StatusOK, &appPage1)
	if len(appPage1.Items) != 20 || appPage1.NextCursor == "" {
		t.Fatalf("applications default page 1: len=%d nextCursor=%q, want 20 + non-empty cursor", len(appPage1.Items), appPage1.NextCursor)
	}
	if appPage1.Items[0].ID != "app-01" || appPage1.Items[0].Disabled || appPage1.Items[0].DisabledReason != "" {
		t.Fatalf("expected active app-01 first, got %+v", appPage1.Items[0])
	}
	var appPage2 environment.CandidateListResponse
	doEnvJSON(t, h, http.MethodGet, "/api/v1/environments/main/applications?cursor="+appPage1.NextCursor, nil, viewerMain, nil, http.StatusOK, &appPage2)
	if len(appPage2.Items) != 5 || appPage2.NextCursor != "" {
		t.Fatalf("applications page 2: len=%d nextCursor=%q, want 5 + empty cursor", len(appPage2.Items), appPage2.NextCursor)
	}
	// Last 3 items on page 2 must be the 3 archived apps in slug order with disabled=true and Chinese disabledReason.
	archivedGot := appPage2.Items[2:]
	wantArchived := []string{"app-00-old", "app-12-old", "app-99-old"}
	for i, wantSlug := range wantArchived {
		it := archivedGot[i]
		if it.ID != wantSlug || !it.Disabled || strings.TrimSpace(it.DisabledReason) == "" {
			t.Fatalf("archived item %d = %+v, want id=%s disabled=true non-empty disabledReason", i, it, wantSlug)
		}
	}

	// Multi-page walk with limit=7: zero duplicates, exact 25 items.
	seenApps := map[string]bool{}
	cursor := ""
	for pages := 0; pages < 10; pages++ {
		url := "/api/v1/environments/main/applications?limit=7"
		if cursor != "" {
			url += "&cursor=" + cursor
		}
		var page environment.CandidateListResponse
		doEnvJSON(t, h, http.MethodGet, url, nil, operatorMain, nil, http.StatusOK, &page)
		for _, it := range page.Items {
			if seenApps[it.ID] {
				t.Fatalf("duplicate application %q across paginated walk", it.ID)
			}
			seenApps[it.ID] = true
		}
		cursor = page.NextCursor
		if cursor == "" {
			break
		}
	}
	if len(seenApps) != 25 || cursor != "" {
		t.Fatalf("paginated applications count=%d cursor=%q, want 25 and empty cursor", len(seenApps), cursor)
	}

	// 6. Applications search (q by slug, Chinese name, escaped LIKE wildcards %, _, archived match, unmatched empty).
	var qSlug environment.CandidateListResponse
	doEnvJSON(t, h, http.MethodGet, "/api/v1/environments/main/applications?q=APP-05", nil, viewerMain, nil, http.StatusOK, &qSlug)
	if len(qSlug.Items) != 1 || qSlug.Items[0].ID != "app-05" || qSlug.Items[0].Name != "支付核心" || qSlug.NextCursor != "" {
		t.Fatalf("search by slug APP-05 got %+v", qSlug)
	}
	var qWildcard environment.CandidateListResponse
	doEnvJSON(t, h, http.MethodGet, "/api/v1/environments/main/applications?q=100%25%20%E6%89%A3%E8%B4%B9_%E6%A0%B8%E5%BF%83", nil, viewerMain, nil, http.StatusOK, &qWildcard)
	if len(qWildcard.Items) != 1 || qWildcard.Items[0].ID != "app-05" {
		t.Fatalf("search with literal %% and _ got %+v", qWildcard)
	}
	var qArchived environment.CandidateListResponse
	doEnvJSON(t, h, http.MethodGet, "/api/v1/environments/main/applications?q=%E5%8E%86%E5%8F%B2%E8%AE%A1%E8%B4%B9", nil, viewerMain, nil, http.StatusOK, &qArchived)
	if len(qArchived.Items) != 1 || qArchived.Items[0].ID != "app-00-old" || !qArchived.Items[0].Disabled || qArchived.Items[0].DisabledReason == "" {
		t.Fatalf("search archived app got %+v", qArchived)
	}
	var qNoMatch environment.CandidateListResponse
	doEnvJSON(t, h, http.MethodGet, "/api/v1/environments/main/applications?q=not-existing-xyz", nil, viewerMain, nil, http.StatusOK, &qNoMatch)
	if len(qNoMatch.Items) != 0 || qNoMatch.NextCursor != "" {
		t.Fatalf("unmatched application search got %+v", qNoMatch)
	}

	// 7. Keyset stability: inserting an earlier-sorting active app between page 1 and page 2 does not duplicate or skip items.
	var stableP1 environment.CandidateListResponse
	doEnvJSON(t, h, http.MethodGet, "/api/v1/environments/main/applications?limit=5", nil, admin, nil, http.StatusOK, &stableP1)
	if len(stableP1.Items) != 5 || stableP1.Items[4].ID != "app-05" || stableP1.NextCursor == "" {
		t.Fatalf("unexpected stability page 1: %+v", stableP1)
	}
	sendSettings("main", "seed-app-00-inserted", map[string]any{
		"action":      "app",
		"slug":        "app-00-inserted",
		"name":        "页前新插应用",
		"description": "验证游标稳定性",
		"archived":    false,
		"revision":    0,
	})
	var stableP2 environment.CandidateListResponse
	doEnvJSON(t, h, http.MethodGet, "/api/v1/environments/main/applications?limit=5&cursor="+stableP1.NextCursor, nil, admin, nil, http.StatusOK, &stableP2)
	if len(stableP2.Items) != 5 || stableP2.Items[0].ID != "app-06" || stableP2.Items[4].ID != "app-10" {
		t.Fatalf("cursor pagination shifted after earlier insert: page2=%+v", stableP2.Items)
	}

	// Unarchive app-00-old via original settings/commands -> disabled flips back to false.
	sendSettings("main", "unarchive-app-00-old", map[string]any{
		"action":      "app",
		"slug":        "app-00-old",
		"name":        "历史计费",
		"description": "已恢复启用",
		"archived":    false,
		"revision":    1,
	})
	var unarchResp environment.CandidateListResponse
	doEnvJSON(t, h, http.MethodGet, "/api/v1/environments/main/applications?q=app-00-old", nil, admin, nil, http.StatusOK, &unarchResp)
	if len(unarchResp.Items) != 1 || unarchResp.Items[0].Disabled || unarchResp.Items[0].DisabledReason != "" {
		t.Fatalf("unarchived app must be enabled with empty disabledReason, got %+v", unarchResp.Items)
	}

	// 8. Deployment targets: default limit=20, cursor pagination, protected description, search, empty state.
	var tgtPage1 environment.CandidateListResponse
	doEnvJSON(t, h, http.MethodGet, "/api/v1/environments/main/deployment-targets", nil, viewerMain, nil, http.StatusOK, &tgtPage1)
	if len(tgtPage1.Items) != 20 || tgtPage1.NextCursor == "" {
		t.Fatalf("deployment-targets default page 1: len=%d nextCursor=%q, want 20 + non-empty cursor", len(tgtPage1.Items), tgtPage1.NextCursor)
	}
	var tgtPage2 environment.CandidateListResponse
	doEnvJSON(t, h, http.MethodGet, "/api/v1/environments/main/deployment-targets?cursor="+tgtPage1.NextCursor, nil, viewerMain, nil, http.StatusOK, &tgtPage2)
	if len(tgtPage2.Items) != 3 || tgtPage2.NextCursor != "" {
		t.Fatalf("deployment-targets page 2: len=%d nextCursor=%q, want 3 + empty cursor", len(tgtPage2.Items), tgtPage2.NextCursor)
	}
	var qProd environment.CandidateListResponse
	doEnvJSON(t, h, http.MethodGet, "/api/v1/environments/main/deployment-targets?q=PROD", nil, operatorMain, nil, http.StatusOK, &qProd)
	if len(qProd.Items) != 1 || qProd.Items[0].ID != "production" || qProd.Items[0].Name != "生产环境" || qProd.Items[0].Description == "" || qProd.Items[0].Disabled {
		t.Fatalf("production target candidate mismatch: %+v", qProd)
	}
	var qStage environment.CandidateListResponse
	doEnvJSON(t, h, http.MethodGet, "/api/v1/environments/main/deployment-targets?q=staging", nil, operatorMain, nil, http.StatusOK, &qStage)
	if len(qStage.Items) != 1 || qStage.Items[0].ID != "staging" || qStage.Items[0].Name != "预发布" || qStage.Items[0].Description != "" || qStage.Items[0].Disabled {
		t.Fatalf("staging target candidate mismatch: %+v", qStage)
	}
	var qTgtWildcard environment.CandidateListResponse
	doEnvJSON(t, h, http.MethodGet, "/api/v1/environments/main/deployment-targets?q=%E7%81%BE%E5%A4%87%E7%94%9F%E4%BA%A7_%E6%A0%B8%E5%BF%83", nil, viewerMain, nil, http.StatusOK, &qTgtWildcard)
	if len(qTgtWildcard.Items) != 1 || qTgtWildcard.Items[0].ID != "target-05" || qTgtWildcard.Items[0].Description == "" {
		t.Fatalf("protected custom target wildcard search mismatch: %+v", qTgtWildcard)
	}
	var qTgtEmpty environment.CandidateListResponse
	doEnvJSON(t, h, http.MethodGet, "/api/v1/environments/main/deployment-targets?q=nonexistent-target", nil, viewerMain, nil, http.StatusOK, &qTgtEmpty)
	if len(qTgtEmpty.Items) != 0 || qTgtEmpty.NextCursor != "" {
		t.Fatalf("unmatched target search got %+v", qTgtEmpty)
	}

	// 9. Validation: invalid limit and invalid / cross-endpoint cursor return 400.
	for _, badURL := range []string{
		"/api/v1/environments/main/applications?limit=0",
		"/api/v1/environments/main/applications?limit=201",
		"/api/v1/environments/main/applications?limit=abc",
		"/api/v1/environments/main/applications?cursor=not-valid-base64!!!",
		"/api/v1/environments/main/applications?cursor=" + tgtPage1.NextCursor,
		"/api/v1/environments/main/deployment-targets?limit=0",
		"/api/v1/environments/main/deployment-targets?limit=201",
		"/api/v1/environments/main/deployment-targets?cursor=not-valid-base64!!!",
		"/api/v1/environments/main/deployment-targets?cursor=" + appPage1.NextCursor,
	} {
		doEnvJSON(t, h, http.MethodGet, badURL, nil, admin, nil, http.StatusBadRequest, nil)
	}

	// 10. Environment ownership and authorization isolation.
	for _, ep := range []string{"/applications", "/deployment-targets"} {
		// Unauthenticated -> 401.
		doEnvJSON(t, h, http.MethodGet, "/api/v1/environments/main"+ep, nil, nil, nil, http.StatusUnauthorized, nil)
		// Unknown environment -> 404 even for platform admin.
		doEnvJSON(t, h, http.MethodGet, "/api/v1/environments/no-such-env"+ep, nil, admin, nil, http.StatusNotFound, nil)
		// viewer-main cannot read env-beta.
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/environments/"+envBeta.ID+ep, nil)
		req.AddCookie(viewerMain)
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
			t.Fatalf("viewer-main reading env-beta%s got HTTP %d, want 403 or 404", ep, rec.Code)
		}
		// viewer-beta cannot read main.
		rec2 := httptest.NewRecorder()
		req2 := httptest.NewRequest(http.MethodGet, "/api/v1/environments/main"+ep, nil)
		req2.AddCookie(viewerBeta)
		h.ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusForbidden && rec2.Code != http.StatusNotFound {
			t.Fatalf("viewer-beta reading main%s got HTTP %d, want 403 or 404", ep, rec2.Code)
		}
	}

	var betaApps environment.CandidateListResponse
	doEnvJSON(t, h, http.MethodGet, "/api/v1/environments/"+envBeta.ID+"/applications", nil, viewerBeta, nil, http.StatusOK, &betaApps)
	if len(betaApps.Items) != 1 || betaApps.Items[0].ID != "beta-only-app" || betaApps.Items[0].Name != "仅测试环境应用" {
		t.Fatalf("env-beta applications leaked or missing: %+v", betaApps)
	}
	// Fallback display name check: blank name in DB falls back to slug.
	if _, err := db.ExecContext(ctx, `INSERT INTO env_apps(project_id,slug,name,description,archived) VALUES($1,'beta-blank-name','','无展示名回退测试',false)`, envBeta.ID); err != nil {
		t.Fatal(err)
	}
	var betaFallback environment.CandidateListResponse
	doEnvJSON(t, h, http.MethodGet, "/api/v1/environments/"+envBeta.ID+"/applications?q=beta-blank-name", nil, viewerBeta, nil, http.StatusOK, &betaFallback)
	if len(betaFallback.Items) != 1 || betaFallback.Items[0].ID != "beta-blank-name" || betaFallback.Items[0].Name != "beta-blank-name" {
		t.Fatalf("blank app name must fall back to slug, got %+v", betaFallback)
	}
	var betaTargets environment.CandidateListResponse
	doEnvJSON(t, h, http.MethodGet, "/api/v1/environments/"+envBeta.ID+"/deployment-targets", nil, viewerBeta, nil, http.StatusOK, &betaTargets)
	if len(betaTargets.Items) != 2 || betaTargets.Items[0].ID != "beta-only-target" || betaTargets.Items[1].ID != "staging" {
		t.Fatalf("env-beta deployment-targets leaked or missing: %+v", betaTargets)
	}

	// 11. Original GET /environments/main/settings compatibility remains intact.
	var settingsView struct {
		Environments []struct {
			Slug      string `json:"slug"`
			Name      string `json:"name"`
			Protected bool   `json:"protected"`
			Revision  int    `json:"revision"`
		} `json:"environments"`
		Applications []struct {
			Slug        string `json:"slug"`
			Name        string `json:"name"`
			Description string `json:"description"`
			Archived    bool   `json:"archived"`
			Restricted  bool   `json:"restricted"`
			Revision    int    `json:"revision"`
		} `json:"applications"`
		Parameters []any `json:"parameters"`
	}
	doEnvJSON(t, h, http.MethodGet, "/api/v1/environments/main/settings", nil, viewerMain, nil, http.StatusOK, &settingsView)
	if len(settingsView.Environments) != 23 || len(settingsView.Applications) != 26 {
		t.Fatalf("original settings read regressed: envs=%d apps=%d, want 23 and 26", len(settingsView.Environments), len(settingsView.Applications))
	}
}
