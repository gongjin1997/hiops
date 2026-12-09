package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/delivery"
	"hiops/internal/iam"
	"hiops/internal/objectstore"
	"hiops/internal/store"
)

func TestPersonalAccessTokenLifecycleAndCapping(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{
		AdminPassword: "TokenAdmin-Pass!2026",
		StrictCSRF:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)

	loginWithCSRF := func(user, pass string) (sess, csrf *http.Cookie) {
		rec := identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
			"username": user, "password": pass,
		}, nil, 200, nil)
		for _, c := range rec.Result().Cookies() {
			if c.Name == sessionCookieName {
				sess = c
			}
			if c.Name == iam.CSRFCookieName {
				csrf = c
			}
		}
		if sess == nil || csrf == nil {
			t.Fatalf("expected session + csrf cookies for %s", user)
		}
		return sess, csrf
	}
	callCookie := func(method, path string, body any, sess, csrf *http.Cookie, want int, out any) {
		t.Helper()
		var rdr *bytes.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			rdr = bytes.NewReader(raw)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(sess)
		req.AddCookie(csrf)
		req.Header.Set("X-CSRF-Token", csrf.Value)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s got %d want %d: %s", method, path, rec.Code, want, rec.Body.String())
		}
		if out != nil {
			if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
				t.Fatalf("decode %s %s: %v", method, path, err)
			}
		}
	}
	callBearer := func(method, path string, body any, token, ip string, want int, out any) {
		t.Helper()
		var rdr *bytes.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			rdr = bytes.NewReader(raw)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		if ip != "" {
			req.RemoteAddr = ip + ":54321"
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("Bearer %s %s got %d want %d: %s", method, path, rec.Code, want, rec.Body.String())
		}
		if out != nil {
			if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
				t.Fatalf("decode bearer %s %s: %v", method, path, err)
			}
		}
	}

	adminSess, adminCSRF := loginWithCSRF("admin", "TokenAdmin-Pass!2026")
	var env2 struct{ ID string }
	callCookie("POST", "/api/v1/system/environments", map[string]any{"name": "令牌隔离环境", "class": "staging"}, adminSess, adminCSRF, 201, &env2)

	// Provision operator user in main & env2.
	var opUser struct{ Account struct{ ID string } }
	callCookie("POST", "/api/v1/accounts", map[string]any{
		"username": "pat-op", "name": "令牌操作员", "initialPassword": "PatOpPass!2026", "mustChangePassword": false,
	}, adminSess, adminCSRF, 201, &opUser)
	callCookie("PUT", "/api/v1/system/environments/main/members/"+opUser.Account.ID, map[string]string{"role": "operator"}, adminSess, adminCSRF, 200, nil)
	callCookie("PUT", "/api/v1/system/environments/"+env2.ID+"/members/"+opUser.Account.ID, map[string]string{"role": "operator"}, adminSess, adminCSRF, 200, nil)
	opSess, opCSRF := loginWithCSRF("pat-op", "PatOpPass!2026")

	// 1. Expiry mandatory & <= 365 days; cannot request permissions owner does not have!
	callCookie("POST", "/api/v1/me/tokens", map[string]any{"name": "缺有效期"}, opSess, opCSRF, 422, nil)
	callCookie("POST", "/api/v1/me/tokens", map[string]any{"name": "超一年", "expiresInDays": 366}, opSess, opCSRF, 422, nil)
	callCookie("POST", "/api/v1/me/tokens", map[string]any{
		"name": "越权令牌", "expiresInDays": 30, "scopePermissions": []string{iam.PermSystemUserWrite},
	}, opSess, opCSRF, 403, nil)

	// 2. Create narrowed PAT (main only, config.file:write + release.release:read).
	var narrowed iam.TokenCreateResponse
	callCookie("POST", "/api/v1/me/tokens", map[string]any{
		"name":             "CI 发布读取与配置写",
		"expiresInDays":    30,
		"scopeEnvs":        []string{"main"},
		"scopePermissions": []string{iam.PermReleaseRead, iam.PermConfigFileWrite},
	}, opSess, opCSRF, 201, &narrowed)
	if !strings.HasPrefix(narrowed.Token, iam.PATTokenPrefix) {
		t.Fatalf("unexpected PAT prefix: %q", narrowed.Token)
	}

	// Token secret is NEVER returned by list endpoint.
	var listResp struct {
		Items []iam.TokenView `json:"items"`
	}
	callCookie("GET", "/api/v1/me/tokens", nil, opSess, opCSRF, 200, &listResp)
	if len(listResp.Items) != 1 || listResp.Items[0].TokenPrefix == "" || strings.Contains(listResp.Items[0].TokenPrefix, narrowed.Token) {
		t.Fatalf("unexpected token list view: %+v", listResp.Items)
	}

	// 3. Bearer auth works without CSRF header, obeys env + permission narrowing, tracks last_used_at/last_used_ip + audit!
	callBearer("GET", "/api/v1/environments/main/releases", nil, narrowed.Token, "10.1.2.3", 200, nil)
	callBearer("GET", "/api/v1/environments/"+env2.ID+"/releases", nil, narrowed.Token, "10.1.2.3", 403, nil)
	callBearer("GET", "/api/v1/environments/main/overview", nil, narrowed.Token, "10.1.2.3", 403, nil)
	// Write with Bearer works even with StrictCSRF: true!
	callBearer("POST", "/api/v1/environments/main/configs", map[string]any{
		"name": "pat-cfg", "environment": "staging", "content": "ok",
	}, narrowed.Token, "10.1.2.4", 201, nil)

	callCookie("GET", "/api/v1/me/tokens", nil, opSess, opCSRF, 200, &listResp)
	if listResp.Items[0].LastUsedAt == nil || listResp.Items[0].LastUsedIP != "10.1.2.4" {
		t.Fatalf("expected lastUsedAt and lastUsedIp=10.1.2.4, got %+v", listResp.Items[0])
	}
	var auditCount int
	if err := db.QueryRow(`SELECT count(*) FROM audit_events WHERE action IN ('iam.token.first_use','iam.token.source_change')`).Scan(&auditCount); err != nil || auditCount < 2 {
		t.Fatalf("expected first_use and source_change audit events, got count=%d err=%v", auditCount, err)
	}

	// 4. Live owner capping: downgrading pat-op to env_viewer immediately revokes PAT's config.file:write!
	callCookie("PUT", "/api/v1/system/environments/main/members/"+opUser.Account.ID, map[string]string{"role": "viewer"}, adminSess, adminCSRF, 200, nil)
	callBearer("POST", "/api/v1/environments/main/configs", map[string]any{
		"name": "pat-cfg-denied", "environment": "staging", "content": "no",
	}, narrowed.Token, "10.1.2.4", 403, nil)
	// Read still works because viewer still holds release.release:read.
	callBearer("GET", "/api/v1/environments/main/releases", nil, narrowed.Token, "10.1.2.4", 200, nil)

	// 5. Revocation immediately invalidates the PAT (401).
	callCookie("DELETE", "/api/v1/me/tokens/"+narrowed.Item.ID, nil, opSess, opCSRF, 200, nil)
	callBearer("GET", "/api/v1/environments/main/releases", nil, narrowed.Token, "10.1.2.4", 401, nil)
}

func TestServiceAccountsAndConfigReadKeyMigration(t *testing.T) {
	db := openTestDB(t)
	credKey := strings.Repeat("42", 32)
	s, err := New(context.Background(), db, Options{
		AdminPassword: "SAAdmin-Pass!2026",
		StrictCSRF:    true,
		Delivery:      delivery.Options{CredentialKey: credKey},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)

	loginRec := identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "SAAdmin-Pass!2026",
	}, nil, 200, nil)
	var adminSess, adminCSRF *http.Cookie
	for _, c := range loginRec.Result().Cookies() {
		if c.Name == sessionCookieName {
			adminSess = c
		}
		if c.Name == iam.CSRFCookieName {
			adminCSRF = c
		}
	}
	doAdmin := func(method, path string, body any, want int, out any) {
		t.Helper()
		var rdr *bytes.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			rdr = bytes.NewReader(raw)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(adminSess)
		req.AddCookie(adminCSRF)
		req.Header.Set("X-CSRF-Token", adminCSRF.Value)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s got %d want %d: %s", method, path, rec.Code, want, rec.Body.String())
		}
		if out != nil {
			_ = json.Unmarshal(rec.Body.Bytes(), out)
		}
	}
	doBearer := func(method, path, token string, want int, out any) {
		t.Helper()
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("SA %s %s got %d want %d: %s", method, path, rec.Code, want, rec.Body.String())
		}
		if out != nil {
			_ = json.Unmarshal(rec.Body.Bytes(), out)
		}
	}

	// 1. Create service account, bind env_viewer on main, issue SA token.
	var sa iam.ServiceAccountView
	doAdmin("POST", "/api/v1/system/service-accounts", map[string]any{
		"name": "ci-reader", "description": "自动化发布读取账号",
	}, 201, &sa)
	doAdmin("POST", "/api/v1/environments/main/bindings", map[string]any{
		"subjectType": iam.SubjectServiceAccount, "subjectId": sa.ID, "role": iam.RoleEnvViewer, "scopeType": iam.ScopeEnvironment,
	}, 201, nil)
	var saTok iam.TokenCreateResponse
	doAdmin("POST", "/api/v1/system/service-accounts/"+sa.ID+"/tokens", map[string]any{
		"name": "ci-token", "expiresInDays": 90,
	}, 201, &saTok)
	if !strings.HasPrefix(saTok.Token, iam.ServiceAccountTokenPrefix) {
		t.Fatalf("unexpected SA token prefix: %q", saTok.Token)
	}

	doBearer("GET", "/api/v1/environments/main/releases", saTok.Token, 200, nil)
	doBearer("POST", "/api/v1/environments/main/configs", saTok.Token, 403, nil)
	// Disabling service account immediately invalidates its tokens (401)!
	doAdmin("PATCH", "/api/v1/system/service-accounts/"+sa.ID, map[string]any{"enabled": false}, 200, nil)
	doBearer("GET", "/api/v1/environments/main/releases", saTok.Token, 401, nil)
	doAdmin("PATCH", "/api/v1/system/service-accounts/"+sa.ID, map[string]any{"enabled": true}, 200, nil)
	doBearer("GET", "/api/v1/environments/main/releases", saTok.Token, 200, nil)

	// 2. Migrate legacy "配置读取密钥" (legacy_config_client) -> Service Account Token + config.file:read (方案 7.4/7.8).
	sealedFile, err := objectstore.SealCredential(credKey, "config/cfg-file-1", "db.host=10.0.0.10\ndb.port=5432\n")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO `+store.LegacyTablePrefix+`config_file(id,appid,group_name,file_name,current_version) VALUES('cfg-file-1','main','order-svc','app.properties',1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO `+store.LegacyTablePrefix+`config_revision(file_id,revision,contents) VALUES('cfg-file-1',1,$1)`, sealedFile); err != nil {
		t.Fatal(err)
	}
	sealedClient, err := objectstore.SealCredential(credKey, "config-client/legacy-reader-1", "old-secret-value")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO `+store.LegacyTablePrefix+`config_client(user_id,api_secret) VALUES('legacy-reader-1',$1)`, sealedClient); err != nil {
		t.Fatal(err)
	}

	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	migrated, err := iam.MigrateConfigClientKeysToServiceAccountsTx(context.Background(), tx, "main", "system")
	if err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if len(migrated) != 1 || !strings.HasPrefix(migrated[0].Token, iam.ServiceAccountTokenPrefix) {
		t.Fatalf("expected 1 migrated config-client SA token, got %+v", migrated)
	}
	// Legacy config_client row removed after migration.
	var remainingLegacy int
	if err := db.QueryRow(`SELECT count(*) FROM ` + store.LegacyTablePrefix + `config_client`).Scan(&remainingLegacy); err != nil || remainingLegacy != 0 {
		t.Fatalf("expected legacy config_client cleared, got count=%d err=%v", remainingLegacy, err)
	}

	// Migrated SA token fetches decrypted config files via Bearer auth and is DENIED everything else!
	var fetched struct {
		Environment string `json:"environment"`
		Group       string `json:"group"`
		Items       []struct {
			Name    string `json:"name"`
			Content string `json:"content"`
		} `json:"items"`
	}
	doBearer("GET", "/api/v1/environments/main/config-files/fetch?group=order-svc", migrated[0].Token, 200, &fetched)
	if len(fetched.Items) != 1 || fetched.Items[0].Name != "app.properties" || !strings.Contains(fetched.Items[0].Content, "db.host=10.0.0.10") {
		t.Fatalf("unexpected fetched config files: %+v", fetched)
	}
	doBearer("GET", "/api/v1/environments/main/releases", migrated[0].Token, 403, nil)
	doBearer("POST", "/api/v1/environments/main/configs", migrated[0].Token, 403, nil)
}
