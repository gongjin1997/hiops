package ops_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"hiops/internal/app"
	delivwire "hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/ops/scriptread"
	"hiops/internal/testkit"
)

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func doScriptReq(t *testing.T, h http.Handler, method, path string, body any, cookies []*http.Cookie, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var rdr *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rdr = bytes.NewReader(raw)
	} else {
		rdr = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rdr)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, c := range cookies {
		if c != nil {
			req.AddCookie(c)
		}
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func loginSessionAndCSRF(t *testing.T, h http.Handler, username, password string) (*http.Cookie, *http.Cookie) {
	t.Helper()
	rec := doScriptReq(t, h, http.MethodPost, "/api/v1/login", map[string]string{
		"username": username,
		"password": password,
	}, nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("login %s failed: HTTP %d %s", username, rec.Code, rec.Body.String())
	}
	var sess, csrf *http.Cookie
	for _, c := range rec.Result().Cookies() {
		switch c.Name {
		case httpx.SessionCookieName:
			sess = c
		case httpx.CSRFCookieName:
			csrf = c
		}
	}
	if sess == nil {
		t.Fatalf("login %s missing session cookie", username)
	}
	return sess, csrf
}

func createUserSession(t *testing.T, h http.Handler, admin *http.Cookie, username, displayName, finalPass string) (string, *http.Cookie, *http.Cookie) {
	t.Helper()
	rec := doScriptReq(t, h, http.MethodPost, "/api/v1/accounts", map[string]any{
		"username": username,
		"name":     displayName,
	}, []*http.Cookie{admin}, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create account %s failed: %d %s", username, rec.Code, rec.Body.String())
	}
	var created struct {
		Account struct {
			ID string `json:"id"`
		} `json:"account"`
		TemporaryPassword string `json:"temporaryPassword"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	tmpSess, _ := loginSessionAndCSRF(t, h, username, created.TemporaryPassword)
	chg := doScriptReq(t, h, http.MethodPost, "/api/v1/me/password", map[string]string{
		"current": created.TemporaryPassword,
		"new":     finalPass,
	}, []*http.Cookie{tmpSess}, nil)
	if chg.Code != http.StatusOK {
		t.Fatalf("change password %s failed: %d %s", username, chg.Code, chg.Body.String())
	}
	sess, csrf := loginSessionAndCSRF(t, h, username, finalPass)
	return created.Account.ID, sess, csrf
}

func TestOpsScriptCandidatesOpenAPIAndRouteContractOffline(t *testing.T) {
	doc := app.CollectOpenAPIDocument()
	item, ok := doc.Paths["/environments/{environment}/ops/scripts/candidates"]
	if !ok {
		t.Fatal("OpenAPI missing /environments/{environment}/ops/scripts/candidates")
	}
	op, ok := item["get"].(map[string]any)
	if !ok {
		t.Fatal("OpenAPI missing GET operation for /ops/scripts/candidates")
	}
	if scope, _ := op["x-hiops-scope"].(string); scope != string(httpx.ScopeEnvironment) {
		t.Fatalf("x-hiops-scope = %q, want %q", scope, httpx.ScopeEnvironment)
	}
	perms, _ := op["x-hiops-permissions"].([]string)
	if !slices.Contains(perms, perm.PermOpsRecordRead) {
		t.Fatalf("x-hiops-permissions = %v, want %s", perms, perm.PermOpsRecordRead)
	}
	schema, ok := doc.Components.Schemas["ScriptCandidateItem"].(map[string]any)
	if !ok {
		t.Fatal("OpenAPI missing ScriptCandidateItem schema")
	}
	props, _ := schema["properties"].(map[string]any)
	for _, forbidden := range []string{"content", "paramRules", "sha256", "approvedSha256", "executeUser"} {
		if _, exists := props[forbidden]; exists {
			t.Fatalf("ScriptCandidateItem schema must NOT expose %q", forbidden)
		}
	}
	for _, required := range []string{"id", "name", "description", "disabled", "disabledReason"} {
		if _, exists := props[required]; !exists {
			t.Fatalf("ScriptCandidateItem schema missing %q", required)
		}
	}
}

func TestOpsScriptCandidatesResolutionEdgeCasesPaginationAndRevocationPostgres(t *testing.T) {
	ctx := context.Background()
	dsn := testkit.PostgresDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const adminPass = "AdminPass!2026"
	srv, err := app.New(ctx, db, app.Options{
		AdminPassword:  adminPass,
		EnvironmentDSN: dsn,
		Delivery:       delivwire.Options{CredentialKey: strings.Repeat("8e", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	h := srv.Handler(nil)
	adminSess, _ := loginSessionAndCSRF(t, h, "admin", adminPass)

	// Create second environment envB to verify strict isolation and cross-env cursor rejection.
	envRec := doScriptReq(t, h, http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name":  "脚本候选隔离环境",
		"class": "staging",
	}, []*http.Cookie{adminSess}, nil)
	if envRec.Code != http.StatusCreated {
		t.Fatalf("create envB failed: %d %s", envRec.Code, envRec.Body.String())
	}
	var envB struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(envRec.Body.Bytes(), &envB); err != nil || envB.ID == "" {
		t.Fatalf("decode envB: %s", envRec.Body.String())
	}

	// Create two read-level members in BOTH main and envB.
	userAID, userASess, userACSRF := createUserSession(t, h, adminSess, "g03-sc-a", "脚本读者A", "ScriptReadA!2026")
	userBID, userBSess, _ := createUserSession(t, h, adminSess, "g03-sc-b", "脚本读者B", "ScriptReadB!2026")
	for _, eid := range []string{"main", envB.ID} {
		for _, uid := range []string{userAID, userBID} {
			r := doScriptReq(t, h, http.MethodPut, "/api/v1/system/environments/"+eid+"/members/"+uid, map[string]any{
				"level": "read",
			}, []*http.Cookie{adminSess}, nil)
			if r.Code != http.StatusOK {
				t.Fatalf("grant member %s on %s failed: %d %s", uid, eid, r.Code, r.Body.String())
			}
		}
	}

	// Create PAT for userA.
	patRec := doScriptReq(t, h, http.MethodPost, "/api/v1/me/tokens", map[string]any{
		"name":          "g03-sc-pat",
		"expiresInDays": 7,
	}, []*http.Cookie{userASess, userACSRF}, map[string]string{"X-CSRF-Token": userACSRF.Value})
	if patRec.Code != http.StatusCreated {
		t.Fatalf("create PAT failed: %d %s", patRec.Code, patRec.Body.String())
	}
	var patResp struct {
		Item struct {
			ID string `json:"id"`
		} `json:"item"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(patRec.Body.Bytes(), &patResp); err != nil || patResp.Token == "" {
		t.Fatalf("decode PAT: %s", patRec.Body.String())
	}
	patHeaders := map[string]string{"Authorization": "Bearer " + patResp.Token}

	var mainNS, envBNS string
	if err := db.QueryRowContext(ctx, `SELECT namespace FROM env_storages WHERE environment_id='main'`).Scan(&mainNS); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT namespace FROM env_storages WHERE environment_id=$1`, envB.ID).Scan(&envBNS); err != nil {
		t.Fatal(err)
	}
	seedViaAPI := func(eid, name, desc, body string) string {
		t.Helper()
		r := doScriptReq(t, h, http.MethodPost, "/api/v1/environments/"+eid+"/ops/scripts", map[string]any{
			"scriptName": name,
			"scriptDesc": desc,
			"type":       "shell",
			"content":    body,
		}, []*http.Cookie{adminSess}, nil)
		if r.Code != http.StatusCreated {
			t.Fatalf("seed script %s on %s failed: %d %s", name, eid, r.Code, r.Body.String())
		}
		var out struct{ ID, EnvID string }
		if err := json.Unmarshal(r.Body.Bytes(), &out); err != nil || out.ID == "" || out.EnvID != eid || strings.Contains(r.Body.String(), `"appId":`) {
			t.Fatalf("script did not belong to %s: %s", eid, r.Body.String())
		}
		return out.ID
	}
	bodyA := "#!/bin/sh\necho SECRET_BODY_MARKER_9911\n"
	seedID := seedViaAPI("main", "check-api-seed", "API登记基线脚本", bodyA)
	seedViaAPI(envB.ID, "envb-api-seed", "乙环境API登记脚本", bodyA)

	insertScript := func(ns, id, envID, name, desc, typ, content, sha, status string, createdAt *time.Time) {
		t.Helper()
		q := `INSERT INTO "` + ns + `".ops_scripts
(id, appid, script_name, script_desc, type, content, sha256, execute_user, param_rules, grade, script_status, created_date)
VALUES ($1,$2,$3,$4,$5,$6,$7,'opsuser','{"token":"SECRET_PARAM_MARKER_9922"}'::jsonb,'ordinary',$8,$9)`
		if _, err := db.ExecContext(ctx, q, id, envID, name, desc, typ, content, sha, status, createdAt); err != nil {
			t.Fatalf("insert script %s (%s): %v", id, name, err)
		}
	}

	t1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

	bodyUTF8CRLF := "#!/usr/bin/env python3\r\nprint('中文校验-SECRET_BODY_MARKER_9911')\r\n"

	// 1. Valid selectable scripts in main:
	insertScript(mainNS, "sc-01", "main", "check-alpha", "标准 Shell 检查", "shell", bodyA, sha256Hex(bodyA), "approved", &t1)
	// Uppercase type + uppercase stored sha256 + UTF-8 CRLF raw bytes -> MUST be selectable!
	insertScript(mainNS, "sc-02", "main", "check-beta", "Python3 检查 %_literal", "PYTHON3", bodyUTF8CRLF, strings.ToUpper(sha256Hex(bodyUTF8CRLF)), "approved", &t1)
	// Registration status belongs to the ID even when two labels match.
	insertScript(mainNS, "sc-03-old", "main", "check-reapproved", "已撤销旧版 OLD_REVOKED_KW", "shell", bodyA, sha256Hex(bodyA), "revoked", &t1)
	insertScript(mainNS, "sc-03-new", "main", "check-reapproved", "重新登记新版", "shell", bodyA, sha256Hex(bodyA), "approved", &t2)

	// The later revoked registration must not shadow the earlier ID.
	insertScript(mainNS, "sc-04-old", "main", "check-latest-revoked", "旧说明命中词 OLD_DESC_TRAP_771", "shell", bodyA, sha256Hex(bodyA), "approved", &t1)
	insertScript(mainNS, "sc-04-new", "main", "check-latest-revoked", "最新说明已撤销", "shell", bodyA, sha256Hex(bodyA), "revoked", &t2)
	// 2b. Digest mismatch on approved script (tampered content vs stored sha256):
	insertScript(mainNS, "sc-05", "main", "check-digest-bad", "摘要篡改脚本", "shell", bodyA+"#tampered", sha256Hex(bodyA), "approved", &t1)
	// 2d. Unsupported script type ("ruby" and padded " shell "):
	insertScript(mainNS, "sc-07", "main", "check-bad-type", "类型不支持", "ruby", bodyA, sha256Hex(bodyA), "approved", &t1)
	insertScript(mainNS, "sc-08", "main", "check-padded-type", "类型带空白", " shell ", bodyA, sha256Hex(bodyA), "approved", &t1)
	// Ties on both timestamp and name are ordered by ID.
	insertScript(mainNS, "sc-09-a", "main", "check-tie-time", "同时间A", "shell", bodyA, sha256Hex(bodyA), "approved", &t1)
	insertScript(mainNS, "sc-09-b", "main", "check-tie-time", "同时间B", "shell", bodyA, sha256Hex(bodyA), "approved", &t1)
	insertScript(mainNS, "sc-10-a", "main", "check-tie-null", "空时间A", "shell", bodyA, sha256Hex(bodyA), "approved", nil)
	insertScript(mainNS, "sc-10-b", "main", "check-tie-null", "空时间B", "shell", bodyA, sha256Hex(bodyA), "approved", nil)
	// 2g. Non-canonical whitespace name alongside canonical sibling + standalone padded name + blank-only name:
	insertScript(mainNS, "sc-11", "main", " check-alpha ", "首尾空白撞名脚本", "shell", bodyA, sha256Hex(bodyA), "approved", &t2)
	insertScript(mainNS, "sc-12", "main", "  only-padded  ", "独立首尾空白脚本", "shell", bodyA, sha256Hex(bodyA), "approved", &t1)
	insertScript(mainNS, "sc-13", "main", "   ", "纯空白名应忽略", "shell", bodyA, sha256Hex(bodyA), "approved", &t1)

	// 3. Foreign environment scripts in envB (must NEVER leak into main):
	insertScript(envBNS, "sc-b1", envB.ID, "envb-only-1", "乙环境脚本1", "shell", bodyA, sha256Hex(bodyA), "approved", &t1)
	insertScript(envBNS, "sc-b2", envB.ID, "envb-only-2", "乙环境脚本2", "shell", bodyA, sha256Hex(bodyA), "approved", &t1)

	// A. Full cursor pagination with limit=2 via PAT -> verify exact ordering, dedup, reasons, no-store, and zero body/param leaks!
	var collected []scriptread.ScriptCandidateItem
	seen := map[string]bool{}
	cursor := ""
	for pageNum := 1; pageNum <= 20; pageNum++ {
		path := "/api/v1/environments/main/ops/scripts/candidates?limit=2"
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		rec := doScriptReq(t, h, http.MethodGet, path, nil, nil, patHeaders)
		if rec.Code != http.StatusOK {
			t.Fatalf("page %d GET %s: HTTP %d %s", pageNum, path, rec.Code, rec.Body.String())
		}
		if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
			t.Fatalf("missing Cache-Control: no-store, got %q", cc)
		}
		rawBody := rec.Body.String()
		for _, leak := range []string{"SECRET_BODY_MARKER_9911", "SECRET_PARAM_MARKER_9922", `"content"`, `"paramRules"`, `"sha256"`, `"approvedSha256"`, `"executeUser"`} {
			if strings.Contains(rawBody, leak) {
				t.Fatalf("candidate payload leaked forbidden token %q: %s", leak, rawBody)
			}
		}
		var page scriptread.ScriptCandidateListResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		for _, it := range page.Items {
			if seen[it.ID] {
				t.Fatalf("duplicate candidate id %q across pages", it.ID)
			}
			seen[it.ID] = true
			collected = append(collected, it)
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}

	wantOrder := []struct {
		id, name              string
		disabled              bool
		reasonSub, descSubstr string
	}{
		{"sc-01", "check-alpha", false, "", "标准 Shell 检查"},
		{seedID, "check-api-seed", false, "", "API登记基线脚本"},
		{"sc-02", "check-beta", false, "", "Python3 检查"},
		{"sc-04-old", "check-latest-revoked", false, "", "OLD_DESC_TRAP_771"},
		{"sc-03-new", "check-reapproved", false, "", "重新登记新版"},
		{"sc-10-a", "check-tie-null", false, "", "空时间A"},
		{"sc-10-b", "check-tie-null", false, "", "空时间B"},
		{"sc-09-a", "check-tie-time", false, "", "同时间A"},
		{"sc-09-b", "check-tie-time", false, "", "同时间B"},
		{"sc-12", "  only-padded  ", true, "首尾空白", "独立首尾空白脚本"},
		{"sc-11", " check-alpha ", true, "首尾空白", "首尾空白撞名脚本"},
		{"sc-07", "check-bad-type", true, "类型", "类型不支持"},
		{"sc-05", "check-digest-bad", true, "摘要不一致", "摘要篡改脚本"},
		{"sc-04-new", "check-latest-revoked", true, "已撤销", "最新说明已撤销"},
		{"sc-08", "check-padded-type", true, "类型", "类型带空白"},
		{"sc-03-old", "check-reapproved", true, "已撤销", "已撤销旧版"},
	}
	if len(collected) != len(wantOrder) {
		t.Fatalf("got %d candidates (%+v), want %d", len(collected), collected, len(wantOrder))
	}
	for i, w := range wantOrder {
		got := collected[i]
		if got.ID != w.id || got.Name != w.name || got.Disabled != w.disabled {
			t.Fatalf("idx %d: got {id=%q name=%q disabled=%v reason=%q}, want {id=%q disabled=%v}", i, got.ID, got.Name, got.Disabled, got.DisabledReason, w.id, w.disabled)
		}
		if w.disabled && !strings.Contains(got.DisabledReason, w.reasonSub) {
			t.Fatalf("idx %d (%q): disabledReason=%q does not contain %q", i, got.ID, got.DisabledReason, w.reasonSub)
		}
		if !w.disabled && got.DisabledReason != "" {
			t.Fatalf("idx %d (%q): selectable candidate has non-empty disabledReason=%q", i, got.ID, got.DisabledReason)
		}
		if w.descSubstr != "" && !strings.Contains(got.Description, w.descSubstr) {
			t.Fatalf("idx %d (%q): description=%q does not contain %q", i, got.ID, got.Description, w.descSubstr)
		}
	}

	// Searching by description returns only the matching registration.
	trapRec := doScriptReq(t, h, http.MethodGet, "/api/v1/environments/main/ops/scripts/candidates?q=OLD_DESC_TRAP_771", nil, []*http.Cookie{userASess}, nil)
	if trapRec.Code != http.StatusOK {
		t.Fatalf("trap q HTTP %d: %s", trapRec.Code, trapRec.Body.String())
	}
	var trapPage scriptread.ScriptCandidateListResponse
	_ = json.Unmarshal(trapRec.Body.Bytes(), &trapPage)
	if len(trapPage.Items) != 1 || trapPage.Items[0].ID != "sc-04-old" || trapPage.Items[0].Disabled {
		t.Fatalf("description did not resolve the selected ID: %+v", trapPage.Items)
	}

	// C. Literal search (%_): only matches check-beta, not all rows.
	litRec := doScriptReq(t, h, http.MethodGet, "/api/v1/environments/main/ops/scripts/candidates?q="+url.QueryEscape("%_literal"), nil, []*http.Cookie{userASess}, nil)
	if litRec.Code != http.StatusOK {
		t.Fatalf("literal q HTTP %d: %s", litRec.Code, litRec.Body.String())
	}
	var litPage scriptread.ScriptCandidateListResponse
	_ = json.Unmarshal(litRec.Body.Bytes(), &litPage)
	if len(litPage.Items) != 1 || litPage.Items[0].ID != "sc-02" {
		t.Fatalf("literal %%_ search got %+v, want [check-beta]", litPage.Items)
	}

	// D. GET /ops/scripts/{scriptId} and GET /ops/scripts still work with no route clash!
	detailRec := doScriptReq(t, h, http.MethodGet, "/api/v1/environments/main/ops/scripts/sc-01", nil, []*http.Cookie{userASess}, nil)
	if detailRec.Code != http.StatusOK || !strings.Contains(detailRec.Body.String(), "SECRET_BODY_MARKER_9911") {
		t.Fatalf("GET /ops/scripts/sc-01 broken: HTTP %d %s", detailRec.Code, detailRec.Body.String())
	}
	listRec := doScriptReq(t, h, http.MethodGet, "/api/v1/environments/main/ops/scripts", nil, []*http.Cookie{userASess}, nil)
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), `"content"`) {
		t.Fatalf("GET /ops/scripts broken: HTTP %d", listRec.Code)
	}

	// E. Query hardening & cursor scope binding (cross-env, cross-actor, cross-query, tampered, duplicates, NUL, bad %).
	firstMain := doScriptReq(t, h, http.MethodGet, "/api/v1/environments/main/ops/scripts/candidates?limit=1", nil, []*http.Cookie{userASess}, nil)
	var p1 scriptread.ScriptCandidateListResponse
	_ = json.Unmarshal(firstMain.Body.Bytes(), &p1)
	if p1.NextCursor == "" {
		t.Fatal("missing main page1 nextCursor")
	}
	firstEnvB := doScriptReq(t, h, http.MethodGet, "/api/v1/environments/"+envB.ID+"/ops/scripts/candidates?limit=1", nil, []*http.Cookie{userASess}, nil)
	var pEnvB scriptread.ScriptCandidateListResponse
	_ = json.Unmarshal(firstEnvB.Body.Bytes(), &pEnvB)
	if pEnvB.NextCursor == "" {
		t.Fatal("missing envB page1 nextCursor")
	}
	badQueries := []struct {
		query string
		field string
	}{
		{"q=%00", "q"},
		{"q=bad%ZZ", "q"},
		{"q=a&q=b", "q"},
		{"limit=1&limit=2", "limit"},
		{"limit=0", "limit"},
		{"limit=201", "limit"},
		{"q=" + strings.Repeat("x", 513), "q"},
		{"before=" + url.QueryEscape(p1.NextCursor), "q"},
		{"pageSize=1", "q"},
		{"cursor=" + url.QueryEscape(p1.NextCursor) + "!", "cursor"},
		{"cursor=" + url.QueryEscape(pEnvB.NextCursor), "cursor"},      // cross-env
		{"q=check&cursor=" + url.QueryEscape(p1.NextCursor), "cursor"}, // cross-query
	}
	for _, tc := range badQueries {
		r := doScriptReq(t, h, http.MethodGet, "/api/v1/environments/main/ops/scripts/candidates?"+tc.query, nil, []*http.Cookie{userASess}, nil)
		if r.Code != http.StatusBadRequest {
			t.Fatalf("query %q got HTTP %d, want 400: %s", tc.query, r.Code, r.Body.String())
		}
		if !strings.Contains(r.Body.String(), `"field":"`+tc.field+`"`) {
			t.Fatalf("query %q missing field %q: %s", tc.query, tc.field, r.Body.String())
		}
	}
	// Cross-actor cursor (userB using userA's cursor) -> 400
	crossActorRec := doScriptReq(t, h, http.MethodGet, "/api/v1/environments/main/ops/scripts/candidates?limit=1&cursor="+url.QueryEscape(p1.NextCursor), nil, []*http.Cookie{userBSess}, nil)
	if crossActorRec.Code != http.StatusBadRequest {
		t.Fatalf("cross-actor cursor got HTTP %d, want 400: %s", crossActorRec.Code, crossActorRec.Body.String())
	}

	// F. Revocation checks: anonymous 401, member removed 404, PAT revoked 401, session logged out 401, account disabled 401/403.
	if anon := doScriptReq(t, h, http.MethodGet, "/api/v1/environments/main/ops/scripts/candidates", nil, nil, nil); anon.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous got %d, want 401", anon.Code)
	}
	// Remove userB from main -> 404
	delMem := doScriptReq(t, h, http.MethodDelete, "/api/v1/system/environments/main/members/"+userBID, nil, []*http.Cookie{adminSess}, nil)
	if delMem.Code != http.StatusOK {
		t.Fatalf("remove member failed: %d %s", delMem.Code, delMem.Body.String())
	}
	if removed := doScriptReq(t, h, http.MethodGet, "/api/v1/environments/main/ops/scripts/candidates", nil, []*http.Cookie{userBSess}, nil); removed.Code != http.StatusNotFound {
		t.Fatalf("removed member got %d, want 404", removed.Code)
	}
	// Revoke userA PAT -> 401
	revPat := doScriptReq(t, h, http.MethodDelete, "/api/v1/me/tokens/"+patResp.Item.ID, nil, []*http.Cookie{userASess, userACSRF}, map[string]string{"X-CSRF-Token": userACSRF.Value})
	if revPat.Code != http.StatusOK {
		t.Fatalf("revoke PAT failed: %d %s", revPat.Code, revPat.Body.String())
	}
	if revokedPat := doScriptReq(t, h, http.MethodGet, "/api/v1/environments/main/ops/scripts/candidates", nil, nil, patHeaders); revokedPat.Code != http.StatusUnauthorized {
		t.Fatalf("revoked PAT got %d, want 401", revokedPat.Code)
	}
	// Logout userA session -> 401
	lo := doScriptReq(t, h, http.MethodPost, "/api/v1/logout", map[string]any{}, []*http.Cookie{userASess, userACSRF}, map[string]string{"X-CSRF-Token": userACSRF.Value})
	if lo.Code != http.StatusOK {
		t.Fatalf("logout failed: %d %s", lo.Code, lo.Body.String())
	}
	if loggedOut := doScriptReq(t, h, http.MethodGet, "/api/v1/environments/main/ops/scripts/candidates", nil, []*http.Cookie{userASess}, nil); loggedOut.Code != http.StatusUnauthorized {
		t.Fatalf("logged-out session got %d, want 401", loggedOut.Code)
	}
	// Disable userB account (still member of envB) -> 401/403
	dis := doScriptReq(t, h, http.MethodPatch, "/api/v1/accounts/"+userBID, map[string]any{"enabled": false}, []*http.Cookie{adminSess}, nil)
	if dis.Code != http.StatusOK {
		t.Fatalf("disable userB failed: %d %s", dis.Code, dis.Body.String())
	}
	if disRec := doScriptReq(t, h, http.MethodGet, "/api/v1/environments/"+envB.ID+"/ops/scripts/candidates", nil, []*http.Cookie{userBSess}, nil); disRec.Code != http.StatusUnauthorized && disRec.Code != http.StatusForbidden {
		t.Fatalf("disabled account on envB got %d, want 401 or 403", disRec.Code)
	}
}

// TestOpsScriptCandidatesWhitespaceTrimSpaceParityPostgres verifies that PostgreSQL whitespace
// trimming in GET /ops/scripts/candidates matches Go strings.TrimSpace / unicode.IsSpace exactly:
//   - never interprets '\v' as literal 'v' (normal names like "verify", "ops-dev", "v" stay selectable)
//   - every Go unicode.IsSpace rune (including vertical tab chr(11)) at the start/end of a script name
//     marks the candidate disabled ("首尾空白"), and pure whitespace names (including "\v") are ignored
func TestOpsScriptCandidatesWhitespaceTrimSpaceParityPostgres(t *testing.T) {
	ctx := context.Background()
	dsn := testkit.PostgresDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const adminPass = "AdminPass!2026"
	srv, err := app.New(ctx, db, app.Options{
		AdminPassword:  adminPass,
		EnvironmentDSN: dsn,
		Delivery:       delivwire.Options{CredentialKey: strings.Repeat("8e", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	h := srv.Handler(nil)
	adminSess, _ := loginSessionAndCSRF(t, h, "admin", adminPass)

	var mainNS string
	if err := db.QueryRowContext(ctx, `SELECT namespace FROM env_storages WHERE environment_id='main'`).Scan(&mainNS); err != nil {
		t.Fatal(err)
	}
	body := "#!/bin/sh\necho ok\n"
	digest := sha256Hex(body)
	t1 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	insert := func(id, name, desc string) {
		t.Helper()
		q := `INSERT INTO "` + mainNS + `".ops_scripts
(id, appid, script_name, script_desc, type, content, sha256, execute_user, param_rules, grade, script_status, created_date)
 VALUES ($1,$2,$3,$4,'shell',$5,$6,'opsuser','{}'::jsonb,'ordinary','approved',$7)`
		if _, err := db.ExecContext(ctx, q, id, "main", name, desc, body, digest, t1); err != nil {
			t.Fatalf("insert %s (%q): %v", id, name, err)
		}
	}

	// 1. Normal names containing leading/trailing/solo 'v' and other escape-prone letters MUST be selectable.
	normalNames := []string{"verify", "ops-dev", "v", "version-v", "t", "r", "n", "f", "b"}
	for i, name := range normalNames {
		insert(fmt.Sprintf("ws-ok-%d", i), name, "正常脚本-"+name)
	}

	// 4. Every Go unicode.IsSpace rune (including chr(11) '\v', '\t', '\r', '\n', '\f', ' ', U+0085, U+00A0, U+3000...):
	//    - as pure script_name -> MUST be ignored (filtered out)
	//    - as leading or trailing char on script_name -> MUST be disabled with "首尾空白"
	var spaceRunes []rune
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if unicode.IsSpace(r) {
			spaceRunes = append(spaceRunes, r)
		}
	}
	if len(spaceRunes) == 0 {
		t.Fatal("expected non-empty unicode.IsSpace set")
	}
	wantSpaceDisabled := make([]string, 0, len(spaceRunes)*2)
	for i, r := range spaceRunes {
		rs := string(r)
		// Pure single-space-rune name -> must be filtered out completely.
		insert(fmt.Sprintf("ws-only-%d", i), rs, "纯空白名应忽略")
		// Leading space rune -> must appear as disabled ("首尾空白").
		lead := fmt.Sprintf("%slead-%04x", rs, r)
		insert(fmt.Sprintf("ws-lead-%d", i), lead, "首部空白控制符")
		wantSpaceDisabled = append(wantSpaceDisabled, lead)
		// Trailing space rune -> must appear as disabled ("首尾空白").
		trail := fmt.Sprintf("trail-%04x%s", r, rs)
		insert(fmt.Sprintf("ws-trail-%d", i), trail, "尾部空白控制符")
		wantSpaceDisabled = append(wantSpaceDisabled, trail)
	}

	// Fetch ALL candidates through HTTP pagination (limit=200).
	rec := doScriptReq(t, h, http.MethodGet, "/api/v1/environments/main/ops/scripts/candidates?limit=200", nil, []*http.Cookie{adminSess}, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET candidates failed: %d %s", rec.Code, rec.Body.String())
	}
	var resp scriptread.ScriptCandidateListResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.NextCursor != "" {
		t.Fatalf("expected all candidates within single limit=200 page, got nextCursor=%q (count=%d)", resp.NextCursor, len(resp.Items))
	}
	byName := make(map[string]scriptread.ScriptCandidateItem, len(resp.Items))
	for _, it := range resp.Items {
		byName[it.Name] = it
	}

	// Verify normal names (verify, ops-dev, v, ...) are present and selectable.
	for _, name := range normalNames {
		it, ok := byName[name]
		if !ok {
			t.Fatalf("normal script %q missing from candidates", name)
		}
		if it.Disabled || it.DisabledReason != "" {
			t.Fatalf("normal script %q unexpectedly disabled: %+v", name, it)
		}
	}

	// Verify every pure whitespace name (including "\v") was excluded.
	for _, r := range spaceRunes {
		if it, exists := byName[string(r)]; exists {
			t.Fatalf("pure whitespace name U+%04X should be filtered out, got %+v", r, it)
		}
	}

	// Verify every leading/trailing unicode.IsSpace name (including chr(11) '\v') is disabled with "首尾空白".
	for _, name := range wantSpaceDisabled {
		it, ok := byName[name]
		if !ok {
			t.Fatalf("leading/trailing whitespace script %q missing", name)
		}
		if !it.Disabled || !strings.Contains(it.DisabledReason, "首尾空白") {
			t.Fatalf("leading/trailing whitespace script %q expected disabled(首尾空白), got %+v", name, it)
		}
	}
}
