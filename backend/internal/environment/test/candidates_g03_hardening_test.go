package environment_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"hiops/internal/app"
	delivwire "hiops/internal/delivery/wire"
	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/testkit"
)

func doEnvJSONWithCSRF(t *testing.T, h http.Handler, method, path string, body any, cookie *http.Cookie, csrf string, wantStatus int, dst any) []byte {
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
	if csrf != "" {
		req.AddCookie(&http.Cookie{Name: httpx.CSRFCookieName, Value: csrf})
		req.Header.Set("X-CSRF-Token", csrf)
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

func doEnvRawWithHeaders(t *testing.T, h http.Handler, method, path string, body any, cookie *http.Cookie, headers map[string]string) *httptest.ResponseRecorder {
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
	return rec
}

func assertBadCandidateField(t *testing.T, rec *httptest.ResponseRecorder, wantField string) {
	t.Helper()
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got HTTP %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
	var env struct {
		Error struct {
			Code    string         `json:"code"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode error body %s: %v", rec.Body.String(), err)
	}
	if env.Error.Code != httpx.ErrCodeBadRequest {
		t.Fatalf("error.code = %q, want %q; body=%s", env.Error.Code, httpx.ErrCodeBadRequest, rec.Body.String())
	}
	if got, _ := env.Error.Details["field"].(string); got != wantField {
		t.Fatalf("error.details.field = %q, want %q; body=%s", got, wantField, rec.Body.String())
	}
}

func createUserAndCookie(t *testing.T, h http.Handler, admin *http.Cookie, username, displayName, finalPass string) (string, *http.Cookie, string) {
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
	tempCookie := loginUser(t, h, username, created.TemporaryPassword)
	doEnvJSON(t, h, http.MethodPost, "/api/v1/me/password", map[string]any{
		"current": created.TemporaryPassword,
		"new":     finalPass,
	}, tempCookie, nil, http.StatusOK, nil)
	raw, _ := json.Marshal(map[string]string{"username": username, "password": finalPass})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/login", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("login %s failed: %d %s", username, rec.Code, rec.Body.String())
	}
	var sess *http.Cookie
	var csrf string
	for _, c := range rec.Result().Cookies() {
		switch c.Name {
		case httpx.SessionCookieName:
			sess = c
		case httpx.CSRFCookieName:
			csrf = c.Value
		}
	}
	if sess == nil {
		t.Fatalf("login %s missing session cookie", username)
	}
	return created.Account.ID, sess, csrf
}

func TestEnvironmentCandidatesG03HardeningCursorScopeAndRevocationPostgres(t *testing.T) {
	ctx := context.Background()
	dsn := testkit.PostgresDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const adminPass = "G03-Hard-Pass!2026"
	srv, err := app.New(ctx, db, app.Options{
		AdminPassword:  adminPass,
		EnvironmentDSN: dsn,
		Delivery:       delivwire.Options{CredentialKey: strings.Repeat("8d", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	h := srv.Handler(nil)
	admin := loginUser(t, h, "admin", adminPass)

	// Allow loopback outbound so database connections can be seeded cleanly.
	doEnvJSON(t, h, http.MethodPut, "/api/v1/system/settings/security", map[string]any{
		"outboundStrict": false,
	}, admin, nil, http.StatusOK, nil)

	// Create second environment envB.
	var envB struct {
		ID string `json:"id"`
	}
	doEnvJSON(t, h, http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name":          "G03加固环境B",
		"class":         "staging",
		"defaultTarget": "staging",
	}, admin, nil, http.StatusCreated, &envB)
	if envB.ID == "" {
		t.Fatal("failed to create envB")
	}

	// Seed 3 apps, 3 extra targets (including protected), and 3 DB connections in main and envB.
	sendSettings := func(envID, key string, payload map[string]any) {
		t.Helper()
		doEnvJSON(t, h, http.MethodPost, "/api/v1/environments/"+envID+"/settings/commands", payload, admin, map[string]string{
			httpx.IdempotencyKeyHeader: key,
		}, http.StatusOK, nil)
	}
	for _, envID := range []string{"main", envB.ID} {
		for i := 1; i <= 3; i++ {
			sendSettings(envID, fmt.Sprintf("app-%s-%d", envID, i), map[string]any{
				"action":      "app",
				"slug":        fmt.Sprintf("svc-%02d", i),
				"name":        fmt.Sprintf("服务 %02d", i),
				"description": fmt.Sprintf("说明 %02d", i),
				"archived":    false,
				"revision":    0,
			})
			sendSettings(envID, fmt.Sprintf("tgt-%s-%d", envID, i), map[string]any{
				"action":    "environment",
				"slug":      fmt.Sprintf("zone-%02d", i),
				"name":      fmt.Sprintf("发布区 %02d", i),
				"protected": i == 1,
				"revision":  0,
			})
			doEnvJSON(t, h, http.MethodPost, "/api/v1/environments/"+envID+"/database-connections", map[string]any{
				"name":     fmt.Sprintf("db-conn-%02d", i),
				"dbname":   "appdb",
				"host":     "127.0.0.1",
				"port":     5432,
				"username": "dbuser",
				"password": "fixture-password-not-secret",
			}, admin, map[string]string{httpx.IdempotencyKeyHeader: fmt.Sprintf("db-%s-%d", envID, i)}, http.StatusCreated, nil)
		}
	}

	// Create two members userA and userB granted read on BOTH main and envB, plus a PAT for userA.
	userAID, userACookie, userACSRF := createUserAndCookie(t, h, admin, "g03-hard-a", "候选用户A", "G03HardA!2026")
	userBID, userBCookie, _ := createUserAndCookie(t, h, admin, "g03-hard-b", "候选用户B", "G03HardB!2026")
	for _, envID := range []string{"main", envB.ID} {
		for _, uid := range []string{userAID, userBID} {
			doEnvJSON(t, h, http.MethodPut, "/api/v1/system/environments/"+envID+"/members/"+uid, map[string]any{
				"level": "read",
			}, admin, nil, http.StatusOK, nil)
		}
	}
	var patResp struct {
		Item struct {
			ID string `json:"id"`
		} `json:"item"`
		Token string `json:"token"`
	}
	doEnvJSONWithCSRF(t, h, http.MethodPost, "/api/v1/me/tokens", map[string]any{
		"name":          "g03-hard-pat",
		"expiresInDays": 7,
	}, userACookie, userACSRF, http.StatusCreated, &patResp)
	if patResp.Token == "" || patResp.Item.ID == "" {
		t.Fatalf("failed to create PAT: id=%q", patResp.Item.ID)
	}
	patHeaders := map[string]string{"Authorization": "Bearer " + patResp.Token}

	endpoints := []string{
		"/applications",
		"/deployment-targets",
		"/database-connections",
		"/database-connections/candidates",
	}

	// 1. Cache-Control: no-store + query hardening (NUL, bad % escape, invalid UTF-8, duplicates, oversized q, cursor+before).
	for _, ep := range endpoints {
		baseMain := "/api/v1/environments/main" + ep
		okRec := doEnvRawWithHeaders(t, h, http.MethodGet, baseMain+"?limit=1", nil, userACookie, nil)
		if okRec.Code != http.StatusOK {
			t.Fatalf("GET %s?limit=1 got %d: %s", baseMain, okRec.Code, okRec.Body.String())
		}
		if cc := okRec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
			t.Fatalf("GET %s missing Cache-Control no-store, got %q", baseMain, cc)
		}
		var page1 struct {
			Items      []json.RawMessage `json:"items"`
			NextCursor string            `json:"nextCursor"`
		}
		if err := json.Unmarshal(okRec.Body.Bytes(), &page1); err != nil || len(page1.Items) != 1 || page1.NextCursor == "" {
			t.Fatalf("GET %s?limit=1 unexpected page1: err=%v body=%s", baseMain, err, okRec.Body.String())
		}

		badCases := []struct {
			qs        string
			wantField string
		}{
			{"?q=%00", "q"},
			{"?q=abc%00def", "q"},
			{"?q=%ZZ", "q"},
			{"?q=%ff", "q"},
			{"?q=a&q=b", "q"},
			{"?q=" + strings.Repeat("a", 513), "q"},
			{"?limit=1&limit=2", "limit"},
			{"?limit=0", "limit"},
			{"?limit=201", "limit"},
			{"?limit=abc", "limit"},
			{"?cursor=a&cursor=b", "cursor"},
			{"?cursor=" + url.QueryEscape(page1.NextCursor) + "&before=" + url.QueryEscape(page1.NextCursor), "cursor"},
			{"?cursor=" + url.QueryEscape(page1.NextCursor) + "=", "cursor"},
			{"?cursor=" + strings.Repeat("a", 32769), "cursor"},
		}
		for _, tc := range badCases {
			rec := doEnvRawWithHeaders(t, h, http.MethodGet, baseMain+tc.qs, nil, userACookie, nil)
			assertBadCandidateField(t, rec, tc.wantField)
		}

		// 2. Cursor scope binding: cross-env, cross-user, cross-subject-type (cookie vs PAT), cross-query ALL rejected 400!
		curQ := "?limit=1&cursor=" + url.QueryEscape(page1.NextCursor)
		// Same user, same env, same q -> 200.
		if rec := doEnvRawWithHeaders(t, h, http.MethodGet, baseMain+curQ, nil, userACookie, nil); rec.Code != http.StatusOK {
			t.Fatalf("same-scope page 2 %s failed: %d %s", baseMain, rec.Code, rec.Body.String())
		}
		// Cross-env replay (main cursor on envB) -> 400 field=cursor.
		assertBadCandidateField(t, doEnvRawWithHeaders(t, h, http.MethodGet, "/api/v1/environments/"+envB.ID+ep+curQ, nil, userACookie, nil), "cursor")
		// Cross-user replay (userA cursor used by userB) -> 400 field=cursor.
		assertBadCandidateField(t, doEnvRawWithHeaders(t, h, http.MethodGet, baseMain+curQ, nil, userBCookie, nil), "cursor")
		// Cross-subject-type replay (userA cookie cursor used with userA PAT) -> 400 field=cursor.
		assertBadCandidateField(t, doEnvRawWithHeaders(t, h, http.MethodGet, baseMain+curQ, nil, nil, patHeaders), "cursor")
		// Cross-query replay (cursor from q="" used with q="svc") -> 400 field=cursor.
		assertBadCandidateField(t, doEnvRawWithHeaders(t, h, http.MethodGet, baseMain+curQ+"&q=svc", nil, userACookie, nil), "cursor")
	}

	// 3. Deployment-targets q matches protected description ("受保护目标") as documented in OpenAPI.
	var protectedOnly environment.CandidateListResponse
	doEnvJSON(t, h, http.MethodGet, "/api/v1/environments/main/deployment-targets?q="+url.QueryEscape("受保护"), nil, userACookie, nil, http.StatusOK, &protectedOnly)
	if len(protectedOnly.Items) == 0 {
		t.Fatalf("expected protected deployment-targets when searching 受保护, got empty")
	}
	for _, it := range protectedOnly.Items {
		if !strings.Contains(it.Description, "受保护") {
			t.Fatalf("unprotected target returned for q=受保护: %+v", it)
		}
	}

	// 4. Mid-pagination revocation (失权): capture valid cursors for PAT & Cookie, then revoke membership / PAT / logout / disable.
	patCursors := map[string]string{}
	cookieCursors := map[string]string{}
	for _, ep := range endpoints {
		recPAT := doEnvRawWithHeaders(t, h, http.MethodGet, "/api/v1/environments/main"+ep+"?limit=1", nil, nil, patHeaders)
		if recPAT.Code != http.StatusOK {
			t.Fatalf("PAT page1 %s failed: %d %s", ep, recPAT.Code, recPAT.Body.String())
		}
		var p struct {
			NextCursor string `json:"nextCursor"`
		}
		_ = json.Unmarshal(recPAT.Body.Bytes(), &p)
		if p.NextCursor == "" {
			t.Fatalf("PAT page1 %s missing nextCursor", ep)
		}
		patCursors[ep] = p.NextCursor

		recB := doEnvRawWithHeaders(t, h, http.MethodGet, "/api/v1/environments/main"+ep+"?limit=1", nil, userBCookie, nil)
		if recB.Code != http.StatusOK {
			t.Fatalf("userB page1 %s failed: %d %s", ep, recB.Code, recB.Body.String())
		}
		p.NextCursor = ""
		_ = json.Unmarshal(recB.Body.Bytes(), &p)
		if p.NextCursor == "" {
			t.Fatalf("userB page1 %s missing nextCursor", ep)
		}
		cookieCursors[ep] = p.NextCursor
	}

	// 4a. Remove userB from main -> valid cursor immediately gets 404 on ALL 4 endpoints.
	doEnvJSON(t, h, http.MethodDelete, "/api/v1/system/environments/main/members/"+userBID, nil, admin, nil, http.StatusOK, nil)
	for _, ep := range endpoints {
		rec := doEnvRawWithHeaders(t, h, http.MethodGet, "/api/v1/environments/main"+ep+"?limit=1&cursor="+url.QueryEscape(cookieCursors[ep]), nil, userBCookie, nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("revoked member %s got %d, want 404", ep, rec.Code)
		}
	}

	// 4b. Revoke userA PAT -> valid PAT cursor immediately gets 401 on ALL 4 endpoints.
	doEnvJSONWithCSRF(t, h, http.MethodDelete, "/api/v1/me/tokens/"+patResp.Item.ID, nil, userACookie, userACSRF, http.StatusOK, nil)
	for _, ep := range endpoints {
		rec := doEnvRawWithHeaders(t, h, http.MethodGet, "/api/v1/environments/main"+ep+"?limit=1&cursor="+url.QueryEscape(patCursors[ep]), nil, nil, patHeaders)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("revoked PAT %s got %d, want 401", ep, rec.Code)
		}
	}

	// 4c. Logout userA session -> valid cookie cursor immediately gets 401 on ALL 4 endpoints.
	userACursorRec := doEnvRawWithHeaders(t, h, http.MethodGet, "/api/v1/environments/main/applications?limit=1", nil, userACookie, nil)
	var aPage struct {
		NextCursor string `json:"nextCursor"`
	}
	_ = json.Unmarshal(userACursorRec.Body.Bytes(), &aPage)
	doEnvJSONWithCSRF(t, h, http.MethodPost, "/api/v1/logout", map[string]any{}, userACookie, userACSRF, http.StatusOK, nil)
	for _, ep := range endpoints {
		rec := doEnvRawWithHeaders(t, h, http.MethodGet, "/api/v1/environments/main"+ep+"?limit=1&cursor="+url.QueryEscape(aPage.NextCursor), nil, userACookie, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("logged-out session %s got %d, want 401", ep, rec.Code)
		}
	}

	// 4d. Disable userB account (still member of envB) -> envB candidate read immediately denied (401/403).
	doEnvJSON(t, h, http.MethodPatch, "/api/v1/accounts/"+userBID, map[string]any{"enabled": false}, admin, nil, http.StatusOK, nil)
	for _, ep := range endpoints {
		rec := doEnvRawWithHeaders(t, h, http.MethodGet, "/api/v1/environments/"+envB.ID+ep+"?limit=1", nil, userBCookie, nil)
		if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
			t.Fatalf("disabled account %s on envB got %d, want 401 or 403", ep, rec.Code)
		}
	}
}
