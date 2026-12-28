package iam_test

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/iam/sso"
	"hiops/internal/outbound"
	"hiops/internal/testkit"
)

func signP603RS256JWT(t *testing.T, key *rsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	hdr, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": kid})
	pay, _ := json.Marshal(claims)
	input := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(pay)
	sum := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatalf("stage=sign-jwt failed (type=%T)", err)
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestP603OIDCDefaultCallbackReturnToRecoveryAndIsolationPostgres(t *testing.T) {
	dsn := testkit.PostgresDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("stage=open-db failed (type=%T)", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	srv, err := app.New(context.Background(), db, app.Options{
		AdminPassword: "P603OIDCAdmin!2026",
		DSN:           dsn,
		Delivery:      wire.Options{CredentialKey: strings.Repeat("5e", 32)},
	})
	if err != nil {
		t.Fatalf("stage=app-new failed (type=%T)", err)
	}
	t.Cleanup(func() {
		srv.Envs.Close()
		outbound.SetDefaultCache(nil)
		outbound.SetOutboundPolicyProvider(nil)
		outbound.SetPlatformRegisteredProvider(nil)
		sso.ResetJWKSCacheForTest()
	})

	ts := httptest.NewServer(srv.Handler(nil))
	t.Cleanup(ts.Close)

	privKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("stage=gen-rsa-key failed (type=%T)", err)
	}

	type idpProfile struct {
		sub           string
		prefUsername  string
		name          string
		email         string
		emailVerified bool
		emitError     string
	}
	var mu sync.Mutex
	var currentProfile idpProfile
	type codeRecord struct {
		nonce, challenge, redirectURI string
		profile                       idpProfile
	}
	codes := map[string]codeRecord{}
	var idpURL string
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"issuer":                 idpURL,
				"authorization_endpoint": idpURL + "/authorize",
				"token_endpoint":         idpURL + "/token",
				"jwks_uri":               idpURL + "/jwks.json",
			})
		case "/jwks.json":
			eBytes := big.NewInt(int64(privKey.PublicKey.E)).Bytes()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"keys": []map[string]any{{
					"kty": "RSA", "kid": "p603-k1", "alg": "RS256", "use": "sig",
					"n": base64.RawURLEncoding.EncodeToString(privKey.PublicKey.N.Bytes()),
					"e": base64.RawURLEncoding.EncodeToString(eBytes),
				}},
			})
		case "/authorize":
			q := r.URL.Query()
			mu.Lock()
			prof := currentProfile
			code := "code-" + strings.ReplaceAll(q.Get("state"), "_", "")[:12]
			if prof.emitError == "" {
				codes[code] = codeRecord{
					nonce:       q.Get("nonce"),
					challenge:   q.Get("code_challenge"),
					redirectURI: q.Get("redirect_uri"),
					profile:     prof,
				}
			}
			mu.Unlock()
			if prof.emitError != "" {
				cbQ := url.Values{
					"error":             {prof.emitError},
					"error_description": {"SENSITIVE_INTERNAL_IDP_TEXT"},
					"state":             {q.Get("state")},
				}
				http.Redirect(w, r, q.Get("redirect_uri")+"?"+cbQ.Encode(), http.StatusFound)
				return
			}
			cbQ := url.Values{"code": {code}, "state": {q.Get("state")}}
			http.Redirect(w, r, q.Get("redirect_uri")+"?"+cbQ.Encode(), http.StatusFound)
		case "/token":
			_ = r.ParseForm()
			code := r.FormValue("code")
			verifier := r.FormValue("code_verifier")
			mu.Lock()
			rec, ok := codes[code]
			delete(codes, code)
			mu.Unlock()
			if !ok {
				http.Error(w, "invalid code", http.StatusBadRequest)
				return
			}
			if r.FormValue("redirect_uri") != rec.redirectURI {
				http.Error(w, "redirect_uri mismatch", http.StatusBadRequest)
				return
			}
			sum := sha256.Sum256([]byte(verifier))
			if base64.RawURLEncoding.EncodeToString(sum[:]) != rec.challenge {
				http.Error(w, "pkce mismatch", http.StatusBadRequest)
				return
			}
			claims := map[string]any{
				"iss":            idpURL,
				"sub":            rec.profile.sub,
				"aud":            "hiops-p603",
				"exp":            time.Now().Add(5 * time.Minute).Unix(),
				"nonce":          rec.nonce,
				"name":           rec.profile.name,
				"email":          rec.profile.email,
				"email_verified": rec.profile.emailVerified,
			}
			if rec.profile.prefUsername != "" {
				claims["preferred_username"] = rec.profile.prefUsername
			}
			tok := signP603RS256JWT(t, privKey, "p603-k1", claims)
			_ = json.NewEncoder(w).Encode(map[string]any{"id_token": tok, "access_token": "at-p603"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(idp.Close)
	idpURL = idp.URL

	respStatus := func(r *http.Response) int {
		if r == nil {
			return 0
		}
		return r.StatusCode
	}

	// Admin login helper
	loginResp, err := ts.Client().Post(ts.URL+"/api/v1/login", "application/json",
		strings.NewReader(`{"username":"admin","password":"P603OIDCAdmin!2026"}`))
	if err != nil || loginResp.StatusCode != http.StatusOK {
		t.Fatalf("stage=admin-login status=%d errType=%T", respStatus(loginResp), err)
	}
	var adminSess, adminCSRF *http.Cookie
	for _, ck := range loginResp.Cookies() {
		switch ck.Name {
		case httpx.SessionCookieName:
			adminSess = ck
		case httpx.CSRFCookieName:
			adminCSRF = ck
		}
	}
	loginResp.Body.Close()

	doAdmin := func(stage, method, path string, body any) (int, []byte) {
		t.Helper()
		var rdr io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, ts.URL+path, rdr)
		if err != nil {
			t.Fatalf("stage=%s build-req failed (type=%T)", stage, err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.AddCookie(adminSess)
		req.AddCookie(adminCSRF)
		req.Header.Set("X-CSRF-Token", adminCSRF.Value)
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatalf("stage=%s http-do failed (type=%T)", stage, err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, raw
	}

	noRedir := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	// 1. Without server.external_url and without redirectUri -> 422 on config.redirectUri.
	code, raw := doAdmin("oidc-save-no-redirect", http.MethodPut, "/api/v1/system/sso/oidc", map[string]any{
		"name": "P603 OIDC", "enabled": true, "autoProvision": true, "secret": "p603-client-sec",
		"config": map[string]any{"issuer": idpURL, "clientId": "hiops-p603", "idTokenSigningAlg": "RS256"},
	})
	if code != http.StatusUnprocessableEntity || !strings.Contains(string(raw), `"config.redirectUri"`) {
		t.Fatalf("stage=oidc-save-no-redirect status=%d fieldMatched=%t", code, strings.Contains(string(raw), `"config.redirectUri"`))
	}

	// Configure server.external_url -> omitting redirectUri now succeeds and falls back to /api/v1/sso/oidc/callback (NOT /api/v1/auth/...).
	code, _ = doAdmin("set-external-url", http.MethodPut, "/api/v1/system/settings/runtime", map[string]any{"externalUrl": ts.URL})
	if code != http.StatusOK {
		t.Fatalf("stage=set-external-url status=%d want=200", code)
	}
	saveOIDC := func(autoProvision bool) {
		t.Helper()
		c, _ := doAdmin("save-oidc", http.MethodPut, "/api/v1/system/sso/oidc", map[string]any{
			"name": "P603 OIDC", "enabled": true, "autoProvision": autoProvision, "secret": "p603-client-sec",
			"config": map[string]any{"issuer": idpURL, "clientId": "hiops-p603", "idTokenSigningAlg": "RS256"},
		})
		if c != http.StatusOK {
			t.Fatalf("stage=save-oidc autoProvision=%t status=%d want=200", autoProvision, c)
		}
	}
	saveOIDC(true)

	// Verify start emits exact registered /api/v1/sso/oidc/callback.
	stResp, err := noRedir.Get(ts.URL + "/api/v1/sso/oidc/start?format=json")
	if err != nil || stResp.StatusCode != http.StatusOK {
		t.Fatalf("stage=oidc-start-json status=%d errType=%T", respStatus(stResp), err)
	}
	var stBody struct {
		AuthorizeURL string `json:"authorizeUrl"`
	}
	_ = json.NewDecoder(stResp.Body).Decode(&stBody)
	stResp.Body.Close()
	authParsed, err := url.Parse(stBody.AuthorizeURL)
	if err != nil {
		t.Fatalf("stage=parse-authorize-url failed (type=%T)", err)
	}
	if authParsed.Query().Get("redirect_uri") != ts.URL+"/api/v1/sso/oidc/callback" {
		t.Fatalf("stage=default-redirect-uri matched=false")
	}

	// Helper to execute browser-style OIDC flow (Accept: text/html) and return callback response + cookies.
	runBrowserFlow := func(stage, startQuery string, prof idpProfile, tamperBindCookie bool) (*http.Response, []*http.Cookie) {
		t.Helper()
		mu.Lock()
		currentProfile = prof
		mu.Unlock()
		req1, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/sso/oidc/start"+startQuery, nil)
		req1.Header.Set("Accept", "text/html,application/xhtml+xml")
		r1, err := noRedir.Do(req1)
		if err != nil || r1.StatusCode != http.StatusFound {
			t.Fatalf("stage=%s step=start status=%d errType=%T", stage, respStatus(r1), err)
		}
		bindCookies := r1.Cookies()
		idpAuthLoc := r1.Header.Get("Location")
		r1.Body.Close()

		r2, err := noRedir.Get(idpAuthLoc)
		if err != nil || r2.StatusCode != http.StatusFound {
			t.Fatalf("stage=%s step=idp-authorize status=%d errType=%T", stage, respStatus(r2), err)
		}
		cbLoc := r2.Header.Get("Location")
		r2.Body.Close()

		req3, _ := http.NewRequest(http.MethodGet, cbLoc, nil)
		req3.Header.Set("Accept", "text/html,application/xhtml+xml")
		for _, ck := range bindCookies {
			cCopy := *ck
			if tamperBindCookie && cCopy.Name == "hiops_sso_bind" {
				cCopy.Value = cCopy.Value + "TAMPERED"
			}
			req3.AddCookie(&cCopy)
		}
		r3, err := noRedir.Do(req3)
		if err != nil {
			t.Fatalf("stage=%s step=callback failed (type=%T)", stage, err)
		}
		return r3, r3.Cookies()
	}

	// 2. Dex-style user (no preferred_username, email_verified=true) + whitelisted returnTo=/account/tokens.
	cbResp, sessCookies := runBrowserFlow("dex-autoprovision-returnTo", "?returnTo=%2Faccount%2Ftokens", idpProfile{
		sub: "ChFkZXgtc3ViLTAxEgVsb2NhbA", name: "dex-reader", email: "dex-reader@p603.local", emailVerified: true,
	}, false)
	cbResp.Body.Close()
	if cbResp.StatusCode != http.StatusFound || cbResp.Header.Get("Location") != "/account/tokens" {
		t.Fatalf("stage=dex-autoprovision-returnTo status=%d want=302 locationMatched=%t",
			cbResp.StatusCode, cbResp.Header.Get("Location") == "/account/tokens")
	}
	// Verify auto-provisioned username uses readable verified email local-part (dex-reader), not opaque base64 sub.
	meReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/me?environment=main", nil)
	for _, ck := range sessCookies {
		meReq.AddCookie(ck)
	}
	meResp, err := noRedir.Do(meReq)
	if err != nil || meResp.StatusCode != http.StatusOK {
		t.Fatalf("stage=me-after-oidc status=%d errType=%T", respStatus(meResp), err)
	}
	var meBody struct {
		User struct {
			Username string `json:"username"`
		} `json:"user"`
		Level string `json:"level"`
	}
	_ = json.NewDecoder(meResp.Body).Decode(&meBody)
	meResp.Body.Close()
	if meBody.User.Username != "dex-reader" || meBody.Level != "read" {
		t.Fatalf("stage=me-after-oidc usernameMatched=%t levelMatched=%t",
			meBody.User.Username == "dex-reader", meBody.Level == "read")
	}

	// 3. Query-preserving whitelisted returnTo + parameterless fallback "/" + off-whitelist rejection fallback "/".
	wantQueryTarget := "/console/env/main/delivery/projects?q=demo&page=2"
	cbQuery, _ := runBrowserFlow("returnTo-with-query", "?returnTo="+url.QueryEscape(wantQueryTarget), idpProfile{
		sub: "ChFkZXgtc3ViLTAxEgVsb2NhbA", name: "dex-reader", email: "dex-reader@p603.local", emailVerified: true,
	}, false)
	cbQuery.Body.Close()
	if cbQuery.StatusCode != http.StatusFound || cbQuery.Header.Get("Location") != wantQueryTarget {
		t.Fatalf("stage=returnTo-with-query status=%d want=302 locationMatched=%t",
			cbQuery.StatusCode, cbQuery.Header.Get("Location") == wantQueryTarget)
	}

	for idx, badTarget := range []string{
		"",
		"?returnTo=" + url.QueryEscape("https://evil.example/console"),
		"?returnTo=" + url.QueryEscape("//evil.example/account/tokens"),
		"?returnTo=" + url.QueryEscape("/console/../api/v1/logout"),
		"?returnTo=" + url.QueryEscape("/api/v1/logout"),
		"?returnTo=" + url.QueryEscape("/login"),
		"?returnTo=" + url.QueryEscape(`/account\evil`),
	} {
		r, _ := runBrowserFlow("returnTo-reject-fallback", badTarget, idpProfile{
			sub: "ChFkZXgtc3ViLTAxEgVsb2NhbA", name: "dex-reader", email: "dex-reader@p603.local", emailVerified: true,
		}, false)
		r.Body.Close()
		if r.StatusCode != http.StatusFound || r.Header.Get("Location") != "/" {
			t.Fatalf("stage=returnTo-reject-fallback case=%d status=%d want=302 locationMatched=%t",
				idx, r.StatusCode, r.Header.Get("Location") == "/")
		}
	}

	// Tampered hiops_sso_bind cookie MUST fail (303 -> /login?ssoError=invalid_state) and NEVER preserve tampered returnTo.
	rTamper, _ := runBrowserFlow("tampered-bind-cookie", "?returnTo=%2Faccount%2Ftokens", idpProfile{
		sub: "ChFkZXgtc3ViLTAxEgVsb2NhbA", name: "dex-reader", email: "dex-reader@p603.local", emailVerified: true,
	}, true)
	rTamper.Body.Close()
	if rTamper.StatusCode != http.StatusSeeOther || rTamper.Header.Get("Location") != "/login?ssoError=invalid_state" {
		t.Fatalf("stage=tampered-bind-cookie status=%d want=303 locationMatched=%t",
			rTamper.StatusCode, rTamper.Header.Get("Location") == "/login?ssoError=invalid_state")
	}

	// 4. Protect local temporary-password accounts & verify explicit external-only pre-provisioned + activated local accounts.
	code, raw = doAdmin("create-env2", http.MethodPost, "/api/v1/system/environments", map[string]any{"name": "P603 隔离环境", "class": "staging"})
	if code != http.StatusCreated {
		t.Fatalf("stage=create-env2 status=%d want=201", code)
	}
	var env2 struct{ ID string }
	_ = json.Unmarshal(raw, &env2)

	// 4a. Brand-new local temporary-password account (POST /api/v1/accounts -> must_change_password=true):
	// OIDC login MUST NOT clear must_change_password, overwrite password_hash, or bind iam_user_identities!
	code, raw = doAdmin("create-local-temp", http.MethodPost, "/api/v1/accounts", map[string]any{
		"username": "local-temp-only", "name": "本地临时账号", "email": "local-temp-only@p603.local",
	})
	if code != http.StatusCreated {
		t.Fatalf("stage=create-local-temp status=%d want=201", code)
	}
	var tempAcc struct {
		Account           struct{ ID string }
		TemporaryPassword string `json:"temporaryPassword"`
	}
	_ = json.Unmarshal(raw, &tempAcc)
	var origTempHash string
	var origTempExp sql.NullTime
	if err := db.QueryRow(`SELECT password_hash, temp_password_expires_at FROM iam_users WHERE id=$1`, tempAcc.Account.ID).Scan(&origTempHash, &origTempExp); err != nil {
		t.Fatalf("stage=read-local-temp-before failed (type=%T)", err)
	}

	cbTemp, _ := runBrowserFlow("local-temp-oidc-reject", "?returnTo=%2Faccount%2Fprofile", idpProfile{
		sub: "dex-sub-temp-try", prefUsername: "local-temp-only", name: "local-temp-only", email: "local-temp-only@p603.local", emailVerified: true,
	}, false)
	cbTemp.Body.Close()
	wantTempLoc := "/login?returnTo=%2Faccount%2Fprofile&ssoError=auth_failed"
	if cbTemp.StatusCode != http.StatusSeeOther || cbTemp.Header.Get("Location") != wantTempLoc {
		t.Fatalf("stage=local-temp-oidc-reject status=%d want=303 locationMatched=%t",
			cbTemp.StatusCode, cbTemp.Header.Get("Location") == wantTempLoc)
	}
	var afterTempHash string
	var afterTempMustChange bool
	var afterTempExp sql.NullTime
	var tempBoundCount int
	if err := db.QueryRow(`SELECT password_hash, must_change_password, temp_password_expires_at FROM iam_users WHERE id=$1`, tempAcc.Account.ID).Scan(&afterTempHash, &afterTempMustChange, &afterTempExp); err != nil {
		t.Fatalf("stage=read-local-temp-after failed (type=%T)", err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM iam_user_identities WHERE user_id=$1`, tempAcc.Account.ID).Scan(&tempBoundCount); err != nil {
		t.Fatalf("stage=count-local-temp-identities failed (type=%T)", err)
	}
	if afterTempHash != origTempHash || !afterTempMustChange || !afterTempExp.Valid || tempBoundCount != 0 {
		t.Fatalf("stage=local-temp-intact hashChanged=%t mustChange=%t expValid=%t boundCount=%d",
			afterTempHash != origTempHash, afterTempMustChange, afterTempExp.Valid, tempBoundCount)
	}

	// 4b. Normal activated local account (after completing first password change):
	// OIDC login binds iam_user_identities while PRESERVING local password_hash (local login still works).
	tempLoginBody, _ := json.Marshal(map[string]string{"username": "local-temp-only", "password": tempAcc.TemporaryPassword})
	tempLoginResp, err := noRedir.Post(ts.URL+"/api/v1/login", "application/json", bytes.NewReader(tempLoginBody))
	if err != nil || tempLoginResp.StatusCode != http.StatusOK {
		t.Fatalf("stage=local-temp-login status=%d errType=%T", respStatus(tempLoginResp), err)
	}
	var tempSess, tempCSRF *http.Cookie
	for _, ck := range tempLoginResp.Cookies() {
		if ck.Name == httpx.SessionCookieName {
			tempSess = ck
		}
		if ck.Name == httpx.CSRFCookieName {
			tempCSRF = ck
		}
	}
	tempLoginResp.Body.Close()
	chgBody, _ := json.Marshal(map[string]string{"current": tempAcc.TemporaryPassword, "new": "LocalActive!2026"})
	chgReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/me/password", bytes.NewReader(chgBody))
	chgReq.Header.Set("Content-Type", "application/json")
	chgReq.AddCookie(tempSess)
	chgReq.AddCookie(tempCSRF)
	chgReq.Header.Set("X-CSRF-Token", tempCSRF.Value)
	chgResp, err := noRedir.Do(chgReq)
	if err != nil || chgResp.StatusCode != http.StatusOK {
		t.Fatalf("stage=local-temp-change-password status=%d errType=%T", respStatus(chgResp), err)
	}
	chgResp.Body.Close()
	var activeLocalHashBefore string
	if err := db.QueryRow(`SELECT password_hash FROM iam_users WHERE id=$1`, tempAcc.Account.ID).Scan(&activeLocalHashBefore); err != nil {
		t.Fatalf("stage=read-active-local-before failed (type=%T)", err)
	}
	cbActiveLocal, _ := runBrowserFlow("active-local-oidc-link", "", idpProfile{
		sub: "dex-sub-active-local", prefUsername: "local-temp-only", name: "local-temp-only", email: "local-temp-only@p603.local", emailVerified: true,
	}, false)
	cbActiveLocal.Body.Close()
	if cbActiveLocal.StatusCode != http.StatusFound || cbActiveLocal.Header.Get("Location") != "/" {
		t.Fatalf("stage=active-local-oidc-link status=%d want=302 locationMatched=%t",
			cbActiveLocal.StatusCode, cbActiveLocal.Header.Get("Location") == "/")
	}
	var activeLocalHashAfter string
	if err := db.QueryRow(`SELECT password_hash FROM iam_users WHERE id=$1`, tempAcc.Account.ID).Scan(&activeLocalHashAfter); err != nil {
		t.Fatalf("stage=read-active-local-after failed (type=%T)", err)
	}
	if activeLocalHashAfter != activeLocalHashBefore {
		t.Fatalf("stage=active-local-hash-preserved hashChanged=true")
	}

	// 4c. Explicit SSO pre-provisioned account (password_hash='sso-managed', status='active') + env2 operate isolation,
	// plus explicit external-only pending activation (password_hash='external-only', status='pending').
	preprovID := "u-sso-preprov-1"
	if _, err := db.Exec(`INSERT INTO iam_users(id,username,name,email,password_hash,is_admin,account_status,must_change_password)
VALUES($1,'preprov-sso','预开通单点用户','preprov-sso@p603.local','sso-managed',false,'active',false)`, preprovID); err != nil {
		t.Fatalf("stage=seed-preprov failed (type=%T)", err)
	}
	code, _ = doAdmin("bind-preprov-env2", http.MethodPut, "/api/v1/system/environments/"+env2.ID+"/members/"+preprovID, map[string]any{"level": "operate"})
	if code != http.StatusOK {
		t.Fatalf("stage=bind-preprov-env2 status=%d want=200", code)
	}

	cbPre, preCookies := runBrowserFlow("preprov-oidc-login", "?returnTo=%2Faccount%2Fprofile", idpProfile{
		sub: "dex-sub-preprov", name: "preprov-sso", email: "preprov-sso@p603.local", emailVerified: true,
	}, false)
	cbPre.Body.Close()
	if cbPre.StatusCode != http.StatusFound || cbPre.Header.Get("Location") != "/account/profile" {
		t.Fatalf("stage=preprov-oidc-login status=%d want=302 locationMatched=%t",
			cbPre.StatusCode, cbPre.Header.Get("Location") == "/account/profile")
	}
	checkPre := func(stage, path string, want int) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		for _, ck := range preCookies {
			req.AddCookie(ck)
		}
		resp, err := noRedir.Do(req)
		if err != nil {
			t.Fatalf("stage=%s http-do failed (type=%T)", stage, err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("stage=%s status=%d want=%d", stage, resp.StatusCode, want)
		}
	}
	checkPre("preprov-env2-read", "/api/v1/environments/"+env2.ID+"/configs", http.StatusOK)
	checkPre("preprov-main-isolated", "/api/v1/environments/main/configs", http.StatusNotFound)

	// Explicit external-only pending account activates cleanly to active/sso-managed on first OIDC sign-in.
	extOnlyID := "u-ext-only-pending-1"
	if _, err := db.Exec(`INSERT INTO iam_users(id,username,name,email,password_hash,is_admin,account_status,must_change_password)
VALUES($1,'ext-pending','外源待启用','ext-pending@p603.local','external-only',false,'pending',false)`, extOnlyID); err != nil {
		t.Fatalf("stage=seed-external-only failed (type=%T)", err)
	}
	cbExt, _ := runBrowserFlow("external-only-activate", "", idpProfile{
		sub: "dex-sub-ext-pending", name: "ext-pending", email: "ext-pending@p603.local", emailVerified: true,
	}, false)
	cbExt.Body.Close()
	if cbExt.StatusCode != http.StatusFound || cbExt.Header.Get("Location") != "/" {
		t.Fatalf("stage=external-only-activate status=%d want=302 locationMatched=%t",
			cbExt.StatusCode, cbExt.Header.Get("Location") == "/")
	}
	var mustChangeAfter bool
	var passHashAfter, statusAfter string
	if err := db.QueryRow(`SELECT must_change_password, password_hash, account_status FROM iam_users WHERE id=$1`, extOnlyID).Scan(&mustChangeAfter, &passHashAfter, &statusAfter); err != nil {
		t.Fatalf("stage=read-external-only-after failed (type=%T)", err)
	}
	if mustChangeAfter || passHashAfter != "sso-managed" || statusAfter != "active" {
		t.Fatalf("stage=external-only-state activeMatched=%t ssoManaged=%t mustChange=%t",
			statusAfter == "active", passHashAfter == "sso-managed", mustChangeAfter)
	}

	// 4d. Ambiguous match (username hits Account A, verified email hits Account B) -> MUST reject 403 identity_conflict without auto-picking!
	if _, err := db.Exec(`INSERT INTO iam_users(id,username,name,email,password_hash,is_admin,account_status,must_change_password) VALUES
('u-ambig-a','ambig-user','歧义甲','ambig-a@p603.local','sso-managed',false,'active',false),
('u-ambig-b','ambig-other','歧义乙','ambig-b@p603.local','sso-managed',false,'active',false)`); err != nil {
		t.Fatalf("stage=seed-ambiguous failed (type=%T)", err)
	}
	rAmbig, _ := runBrowserFlow("ambiguous-match-reject", "", idpProfile{
		sub: "dex-sub-ambig", prefUsername: "ambig-user", name: "ambig", email: "ambig-b@p603.local", emailVerified: true,
	}, false)
	rAmbig.Body.Close()
	if rAmbig.StatusCode != http.StatusSeeOther || rAmbig.Header.Get("Location") != "/login?ssoError=identity_conflict" {
		t.Fatalf("stage=ambiguous-match-reject status=%d want=303 locationMatched=%t",
			rAmbig.StatusCode, rAmbig.Header.Get("Location") == "/login?ssoError=identity_conflict")
	}
	var ambigBound int
	if err := db.QueryRow(`SELECT count(*) FROM iam_user_identities WHERE user_id IN ('u-ambig-a','u-ambig-b')`).Scan(&ambigBound); err != nil || ambigBound != 0 {
		t.Fatalf("stage=ambiguous-bound-count count=%d want=0 errType=%T", ambigBound, err)
	}

	// 5. Unverified email MUST NOT hijack an existing local account; colliding second subject MUST fail 403 (identity_conflict), never 500!
	saveOIDC(false)
	rUnverif, _ := runBrowserFlow("unverified-email-reject", "?returnTo=%2Faccount%2Ftokens", idpProfile{
		sub: "dex-sub-unverified", name: "unverif", email: "preprov-sso@p603.local", emailVerified: false,
	}, false)
	rUnverif.Body.Close()
	wantUnverifLoc := "/login?returnTo=%2Faccount%2Ftokens&ssoError=not_provisioned"
	if rUnverif.StatusCode != http.StatusSeeOther || rUnverif.Header.Get("Location") != wantUnverifLoc {
		t.Fatalf("stage=unverified-email-reject status=%d want=303 locationMatched=%t",
			rUnverif.StatusCode, rUnverif.Header.Get("Location") == wantUnverifLoc)
	}

	// Colliding second external_subject with verified email of ALREADY-BOUND preprov-sso -> browser 303 identity_conflict!
	saveOIDC(true)
	rCollide, _ := runBrowserFlow("subject-collision-reject", "", idpProfile{
		sub: "dex-sub-attacker-2", name: "attacker", email: "preprov-sso@p603.local", emailVerified: true,
	}, false)
	rCollide.Body.Close()
	if rCollide.StatusCode != http.StatusSeeOther || rCollide.Header.Get("Location") != "/login?ssoError=identity_conflict" {
		t.Fatalf("stage=subject-collision-reject status=%d want=303 locationMatched=%t",
			rCollide.StatusCode, rCollide.Header.Get("Location") == "/login?ssoError=identity_conflict")
	}

	// 6. Concurrent disable racing against OIDC login (FOR UPDATE pre-commit protection):
	// Lock preprov-sso FOR UPDATE and disable it while OIDC callback runs concurrently -> callback MUST wait, observe disabled, and reject 303 account_disabled with 0 new sessions!
	lockTx, err := db.Begin()
	if err != nil {
		t.Fatalf("stage=concurrent-disable-begin failed (type=%T)", err)
	}
	if _, err := lockTx.Exec(`UPDATE iam_users SET account_status='disabled' WHERE id=$1`, preprovID); err != nil {
		_ = lockTx.Rollback()
		t.Fatalf("stage=concurrent-disable-update failed (type=%T)", err)
	}
	var sessionsBeforeConcurrent int
	_ = db.QueryRow(`SELECT count(*) FROM iam_sessions WHERE user_id=$1`, preprovID).Scan(&sessionsBeforeConcurrent)
	concDone := make(chan *http.Response, 1)
	go func() {
		rConc, _ := runBrowserFlow("concurrent-disable-race", "", idpProfile{
			sub: "dex-sub-preprov", name: "preprov-sso", email: "preprov-sso@p603.local", emailVerified: true,
		}, false)
		concDone <- rConc
	}()
	time.Sleep(150 * time.Millisecond)
	if err := lockTx.Commit(); err != nil {
		t.Fatalf("stage=concurrent-disable-commit failed (type=%T)", err)
	}
	rConc := <-concDone
	rConc.Body.Close()
	if rConc.StatusCode != http.StatusSeeOther || rConc.Header.Get("Location") != "/login?ssoError=account_disabled" {
		t.Fatalf("stage=concurrent-disable-race status=%d want=303 locationMatched=%t",
			rConc.StatusCode, rConc.Header.Get("Location") == "/login?ssoError=account_disabled")
	}
	var disabledStatus string
	var sessionsAfterConcurrent int
	_ = db.QueryRow(`SELECT account_status FROM iam_users WHERE id=$1`, preprovID).Scan(&disabledStatus)
	_ = db.QueryRow(`SELECT count(*) FROM iam_sessions WHERE user_id=$1`, preprovID).Scan(&sessionsAfterConcurrent)
	if disabledStatus != "disabled" || sessionsAfterConcurrent != sessionsBeforeConcurrent {
		t.Fatalf("stage=concurrent-disable-state stillDisabled=%t before=%d after=%d",
			disabledStatus == "disabled", sessionsBeforeConcurrent, sessionsAfterConcurrent)
	}

	// 7. IdP error callback (?error=access_denied&state=...) consumes ONLY the bound state, clears bind cookie,
	// recovers browser to /login?returnTo=...&ssoError=cancelled, and returns 401 JSON without leaking error_description.
	// First seed an unrelated browser's pending state and prove third-party error callback cannot delete it.
	var baseStates int
	if err := db.QueryRow(`SELECT count(*) FROM iam_oidc_states`).Scan(&baseStates); err != nil {
		t.Fatalf("stage=count-base-states failed (type=%T)", err)
	}
	victimStart, err := noRedir.Get(ts.URL + "/api/v1/sso/oidc/start?format=json")
	if err != nil {
		t.Fatalf("stage=victim-start failed (type=%T)", err)
	}
	var victimData struct{ State string }
	_ = json.NewDecoder(victimStart.Body).Decode(&victimData)
	victimStart.Body.Close()

	// Unbound attacker sends ?error=access_denied&state=<victimState> without victim's bind cookie -> victim state MUST survive.
	atkResp, err := noRedir.Get(ts.URL + "/api/v1/sso/oidc/callback?error=access_denied&error_description=SECRET_ATK&state=" + url.QueryEscape(victimData.State) + "&format=json")
	if err != nil {
		t.Fatalf("stage=unbound-idp-error failed (type=%T)", err)
	}
	atkBody, _ := io.ReadAll(atkResp.Body)
	atkResp.Body.Close()
	if atkResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("stage=unbound-idp-error status=%d want=401", atkResp.StatusCode)
	}
	if strings.Contains(string(atkBody), "SECRET_ATK") {
		t.Fatalf("stage=unbound-idp-error leakedForbiddenDetail=true")
	}
	var victimStates int
	if err := db.QueryRow(`SELECT count(*) FROM iam_oidc_states`).Scan(&victimStates); err != nil || victimStates != baseStates+1 {
		t.Fatalf("stage=victim-state-preserved count=%d want=%d errType=%T", victimStates, baseStates+1, err)
	}

	// Legitimate browser receives ?error=access_denied -> bound state consumed, bind cookie cleared, 303 /login?returnTo=...&ssoError=cancelled.
	rCancel, cancelCookies := runBrowserFlow("idp-cancel-browser", "?returnTo=%2Faccount%2Ftokens", idpProfile{
		emitError: "access_denied",
	}, false)
	_, _ = io.Copy(io.Discard, rCancel.Body)
	rCancel.Body.Close()
	wantCancelLoc := "/login?returnTo=%2Faccount%2Ftokens&ssoError=cancelled"
	if rCancel.StatusCode != http.StatusSeeOther || rCancel.Header.Get("Location") != wantCancelLoc {
		t.Fatalf("stage=idp-cancel-browser status=%d want=303 locationMatched=%t",
			rCancel.StatusCode, rCancel.Header.Get("Location") == wantCancelLoc)
	}
	if strings.Contains(rCancel.Header.Get("Location"), "SENSITIVE_INTERNAL_IDP_TEXT") {
		t.Fatalf("stage=idp-cancel-browser leakedForbiddenDetail=true")
	}
	bindCleared := false
	cancelCookieCount := 0
	for _, ck := range cancelCookies {
		cancelCookieCount++
		if ck.Name == "hiops_sso_bind" && ck.MaxAge < 0 {
			bindCleared = true
		}
	}
	if !bindCleared {
		t.Fatalf("stage=idp-cancel-bind-cookie cleared=false cookieCount=%d", cancelCookieCount)
	}
	// Cancelled browser's own state was deleted, leaving baseStates+1 (victim's state intact).
	if err := db.QueryRow(`SELECT count(*) FROM iam_oidc_states`).Scan(&victimStates); err != nil || victimStates != baseStates+1 {
		t.Fatalf("stage=idp-cancel-state-consumed count=%d want=%d errType=%T", victimStates, baseStates+1, err)
	}
}
