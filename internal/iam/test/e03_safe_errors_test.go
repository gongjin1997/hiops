package iam_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/ldap"
	"hiops/internal/iam/menu"
	"hiops/internal/iam/sso"
	"hiops/internal/outbound"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

const iamPrivateFaultMarker = "pq: SELECT private_iam_marker FROM /private/iam_secret.sql"

func assertIAMNoLeak(t *testing.T, body string, forbidden ...string) {
	t.Helper()
	for _, tok := range forbidden {
		if tok != "" && strings.Contains(body, tok) {
			t.Fatalf("response leaked forbidden detail %q in body=%s", tok, body)
		}
	}
}

func TestIAME03NoRawErrorPassThrough(t *testing.T) {
	root := filepath.Join("..")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "test" || d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		f, parseErr := parser.ParseFile(fset, path, nil, 0)
		if parseErr != nil {
			return parseErr
		}
		imports := map[string]string{}
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			alias := filepath.Base(p)
			if imp.Name != nil {
				alias = imp.Name.Name
			}
			imports[alias] = p
		}
		hasDotError := func(expr ast.Expr) bool {
			found := false
			ast.Inspect(expr, func(n ast.Node) bool {
				if c, ok := n.(*ast.CallExpr); ok {
					if sel, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr); ok && sel.Sel.Name == "Error" && len(c.Args) == 0 {
						found = true
						return false
					}
				}
				return !found
			})
			return found
		}
		ast.Inspect(f, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if id, ok := ast.Unparen(c.Fun).(*ast.Ident); ok && id.Name == "fail" {
				for _, arg := range c.Args {
					if hasDotError(arg) {
						t.Errorf("%s: fail(...) 不应直接传入 .Error() 原文", fset.Position(c.Pos()))
					}
				}
			}
			sel, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkgPath := ""
			if id, ok := ast.Unparen(sel.X).(*ast.Ident); ok {
				pkgPath = imports[id.Name]
			}
			if pkgPath == "hiops/internal/httpx" {
				switch sel.Sel.Name {
				case "Fail", "FailCode", "FailField", "FailFields", "FailGate", "WriteJSON":
					for _, arg := range c.Args {
						if hasDotError(arg) {
							t.Errorf("%s: httpx.%s 不应直接传入 .Error() 原文", fset.Position(c.Pos()), sel.Sel.Name)
						}
					}
					if (sel.Sel.Name == "Fail" || sel.Sel.Name == "FailCode") && len(c.Args) >= 2 {
						if lit, ok := ast.Unparen(c.Args[1]).(*ast.BasicLit); ok && lit.Value == "500" {
							t.Errorf("%s: 500 错误应统一使用 httpx.InternalError", fset.Position(c.Pos()))
						}
						if s2, ok := ast.Unparen(c.Args[1]).(*ast.SelectorExpr); ok && s2.Sel.Name == "StatusInternalServerError" {
							t.Errorf("%s: 500 错误应统一使用 httpx.InternalError", fset.Position(c.Pos()))
						}
					}
				}
			}
			if sel.Sel.Name == "Add" && len(c.Args) == 2 && hasDotError(c.Args[1]) {
				t.Errorf("%s: FieldErrors.Add 不应直接传入 .Error() 原文", fset.Position(c.Pos()))
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

type e03SSODBData struct {
	kind         string
	enabled      bool
	configJSON   []byte
	secretCipher []byte
	oidcNonce    string
	oidcVerifier string
	oidcBrowser  string
	failErr      error
}

type e03SSODBState struct {
	mu   sync.Mutex
	data e03SSODBData
}

var e03SSODBGlobal = &e03SSODBState{}

type e03SSODriver struct{}

func (e03SSODriver) Open(string) (driver.Conn, error) { return e03SSOConn{}, nil }

type e03SSOConn struct{}

func (e03SSOConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (e03SSOConn) Close() error                        { return nil }
func (e03SSOConn) Begin() (driver.Tx, error)           { return e03SSOTx{}, nil }

func (e03SSOConn) ExecContext(_ context.Context, _ string, _ []driver.NamedValue) (driver.Result, error) {
	e03SSODBGlobal.mu.Lock()
	err := e03SSODBGlobal.data.failErr
	e03SSODBGlobal.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return driver.RowsAffected(1), nil
}

func (e03SSOConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	e03SSODBGlobal.mu.Lock()
	st := e03SSODBGlobal.data
	e03SSODBGlobal.mu.Unlock()

	if strings.Contains(query, "FROM iam_sessions") {
		return &syntheticRows{
			cols: []string{"id", "name", "username", "is_admin", "last_seen_at"},
			rows: [][]driver.Value{{"u-e03-admin", "合成管理员", "e03admin", true, time.Now()}},
		}, nil
	}
	if st.failErr != nil {
		return nil, st.failErr
	}
	if strings.Contains(query, "FROM iam_sso_providers") {
		if st.kind == "" {
			return &syntheticRows{cols: []string{"id", "kind", "name", "enabled", "auto_provision", "config_json", "secret_ciphertext", "group_mapping", "updated_at"}}, nil
		}
		return &syntheticRows{
			cols: []string{"id", "kind", "name", "enabled", "auto_provision", "config_json", "secret_ciphertext", "group_mapping", "updated_at"},
			rows: [][]driver.Value{{
				"sso-" + st.kind, st.kind, strings.ToUpper(st.kind), st.enabled, true,
				st.configJSON, st.secretCipher, []byte(`{}`), time.Now(),
			}},
		}, nil
	}
	if strings.Contains(query, "DELETE FROM iam_oidc_states") {
		return &syntheticRows{
			cols: []string{"nonce", "verifier", "browser_hash"},
			rows: [][]driver.Value{{st.oidcNonce, st.oidcVerifier, store.TokenDigest(st.oidcBrowser)}},
		}, nil
	}
	if strings.Contains(query, "FROM iam_user_identities") {
		return &syntheticRows{
			cols: []string{"id", "account_status", "password_hash"},
			rows: [][]driver.Value{{"u-sso-1", "active", "sso-managed"}},
		}, nil
	}
	return &syntheticRows{cols: []string{"v"}}, nil
}

type e03SSOTx struct{}

func (e03SSOTx) Commit() error   { return nil }
func (e03SSOTx) Rollback() error { return nil }

func init() {
	sql.Register("hiops_synthetic_iam_e03", e03SSODriver{})
}

func makeHS256JWT(t *testing.T, alg, secret string, claims map[string]any) string {
	t.Helper()
	hdr, _ := json.Marshal(map[string]any{"alg": alg, "typ": "JWT"})
	pl, _ := json.Marshal(claims)
	input := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(pl)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(input))
	return input + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func startE03MockLDAPServer(t *testing.T, mode string) (string, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				if mode == "corrupt_ber" {
					_, _ = c.Write([]byte{0x99, 0x01, 0x00})
					return
				}
				for {
					tag, val, err := ldap.BERReadElement(c)
					if err != nil || tag != 0x30 {
						return
					}
					r := bytes.NewReader(val)
					_, idBytes, err := ldap.BERReadElement(r)
					if err != nil || len(idBytes) == 0 {
						return
					}
					msgID := int(idBytes[len(idBytes)-1])
					opTag, opVal, err := ldap.BERReadElement(r)
					if err != nil {
						return
					}
					switch opTag {
					case 0x60: // BindRequest
						br := bytes.NewReader(opVal)
						_, _, _ = ldap.BERReadElement(br)
						_, dnBytes, _ := ldap.BERReadElement(br)
						_, pwBytes, _ := ldap.BERReadElement(br)
						dn, pw := string(dnBytes), string(pwBytes)
						resCode := 0
						if mode == "service_bind_fail" && dn == "cn=svc,dc=example,dc=com" {
							resCode = 49
						} else if dn != "" && dn != "cn=svc,dc=example,dc=com" && pw != "GoodLdapPass!2026" {
							resCode = 49
						}
						var resp bytes.Buffer
						resp.Write(ldap.BEREnum(resCode))
						resp.Write(ldap.BEROctetString(""))
						resp.Write(ldap.BEROctetString(""))
						var env bytes.Buffer
						env.Write(ldap.BERInteger(msgID))
						env.Write(ldap.BERWrap(0x61, resp.Bytes()))
						_, _ = c.Write(ldap.BERWrap(0x30, env.Bytes()))
					case 0x63: // SearchRequest
						var attrVals bytes.Buffer
						attrVals.Write(ldap.BEROctetString("ldap-alice"))
						var attrPair bytes.Buffer
						attrPair.Write(ldap.BEROctetString("uid"))
						attrPair.Write(ldap.BERWrap(0x31, attrVals.Bytes()))
						var entry bytes.Buffer
						entry.Write(ldap.BEROctetString("uid=ldap-alice,ou=people,dc=example,dc=com"))
						entry.Write(ldap.BERWrap(0x30, ldap.BERWrap(0x30, attrPair.Bytes())))
						var env1 bytes.Buffer
						env1.Write(ldap.BERInteger(msgID))
						env1.Write(ldap.BERWrap(0x64, entry.Bytes()))
						_, _ = c.Write(ldap.BERWrap(0x30, env1.Bytes()))

						var done bytes.Buffer
						done.Write(ldap.BEREnum(0))
						done.Write(ldap.BEROctetString(""))
						done.Write(ldap.BEROctetString(""))
						var env2 bytes.Buffer
						env2.Write(ldap.BERInteger(msgID))
						env2.Write(ldap.BERWrap(0x65, done.Bytes()))
						_, _ = c.Write(ldap.BERWrap(0x30, env2.Bytes()))
					}
				}
			}(conn)
		}
	}()
	return "ldap://" + ln.Addr().String(), func() { _ = ln.Close() }
}

func TestIAME03SSOAndLDAPSafeErrors(t *testing.T) {
	t.Cleanup(func() {
		e03SSODBGlobal.mu.Lock()
		e03SSODBGlobal.data = e03SSODBData{}
		e03SSODBGlobal.mu.Unlock()
		outbound.SetDefaultCache(nil)
		outbound.SetOutboundPolicyProvider(nil)
		outbound.SetPlatformRegisteredProvider(nil)
		outbound.SetOutboundLookupHost(nil)
		sso.ResetJWKSCacheForTest()
	})

	db, err := sql.Open("hiops_synthetic_iam_e03", "")
	if err != nil {
		t.Fatalf("open synthetic iam db: %v", err)
	}
	defer db.Close()

	const (
		oidcClientSecret = "OIDC_SUPER_SECRET_CLIENT_KEY"
		ldapBindSecret   = "LDAP_SUPER_SECRET_BIND_PASS"
		userLoginSecret  = "USER_SUPER_SECRET_PASSWORD"
	)

	ssoSvc := sso.Service{
		DB:                   db,
		Routes:               httpx.NewRouteRegistry("", nil),
		LegacyProject:        func() string { return "main" },
		AllowPasswordAttempt: func(*http.Request) bool { return true },
		ActorAuth: func(w http.ResponseWriter, r *http.Request) (httpx.Actor, bool) {
			if _, err := r.Cookie(httpx.SessionCookieName); err != nil {
				httpx.Fail(w, http.StatusUnauthorized, "请先登录")
				return httpx.Actor{}, false
			}
			return httpx.Actor{ID: "u-e03-admin", Name: "合成管理员", IsAdmin: true}, true
		},
		SealSecret: func(_ string, plain []byte) ([]byte, error) { return plain, nil },
		OpenSecret: func(_ string, cipher []byte) ([]byte, error) { return cipher, nil },
		IssueSession: func(_ http.ResponseWriter, _ *http.Request, userID, _ string) (httpx.Actor, error) {
			return httpx.Actor{ID: userID, Username: "ldap-alice", Name: "LDAP Alice"}, nil
		},
	}
	mux := http.NewServeMux()
	ssoSvc.RegisterRoutes(mux)

	// 1. Unauthenticated PUT /system/sso/ldap stays 401.
	req := httptest.NewRequest(http.MethodPut, "/api/v1/system/sso/ldap", strings.NewReader(`{"enabled":false}`))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated PUT /system/sso/ldap = %d, want 401", rec.Code)
	}

	// 2. PUT /system/sso/ldap (both enabled=true and enabled=false): invalid userFilter returns 422 on config.userFilter
	// with specific Chinese hint and NEVER echoes untrusted filter fragments.
	badFilters := []struct {
		filter string
		marker string
	}{
		{"(uid=alice)", "alice"},
		{"(&(objectClass=person)(uid=%s", "objectClass"},
		{"(uid=%s)SECRET_TRAILING_TEXT", "SECRET_TRAILING_TEXT"},
		{"(bad$attr_marker=%s)", "bad$attr_marker"},
		{"(no_operator_secret_marker)", "no_operator_secret_marker"},
		{"(uid=%s\\ZZ)", "\\ZZ"},
		{"(uid=%d)", "%d"},
	}
	for _, enabled := range []bool{false, true} {
		for _, tc := range badFilters {
			body, _ := json.Marshal(map[string]any{
				"enabled": enabled,
				"config": map[string]any{
					"url":        "ldap://127.0.0.1:389",
					"baseDn":     "dc=example,dc=com",
					"userFilter": tc.filter,
				},
			})
			req := httptest.NewRequest(http.MethodPut, "/api/v1/system/sso/ldap", bytes.NewReader(body))
			req.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: "admin-sess"})
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			assertFieldErrorResponse(t, rec, "config.userFilter")
			assertIAMNoLeak(t, rec.Body.String(), tc.marker)
		}
	}

	// 3. OIDC callback: unreachable JWKS & invalid JWT must return 401 safe Chinese without leaking network/alg/secret.
	closedLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddr := closedLn.Addr().String()
	_ = closedLn.Close()

	var tokenToReturn string
	mockIdP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id_token":     tokenToReturn,
			"access_token": "mock-at",
		})
	}))
	defer mockIdP.Close()

	outbound.SetStaticOutboundPolicy(outbound.OutboundPolicy{Strict: false})
	cfgBytes, _ := json.Marshal(map[string]any{
		"issuer":                mockIdP.URL,
		"clientId":              "hiops-client",
		"redirectUri":           "https://hiops.local/api/v1/sso/oidc/callback",
		"authorizationEndpoint": mockIdP.URL + "/authorize",
		"tokenEndpoint":         mockIdP.URL + "/token",
		"jwksUri":               "http://" + closedAddr + "/jwks",
		"idTokenSigningAlg":     "RS256",
	})
	e03SSODBGlobal.mu.Lock()
	e03SSODBGlobal.data.kind = "oidc"
	e03SSODBGlobal.data.enabled = true
	e03SSODBGlobal.data.configJSON = cfgBytes
	e03SSODBGlobal.data.secretCipher = []byte(oidcClientSecret)
	e03SSODBGlobal.data.oidcNonce = "nonce-1"
	e03SSODBGlobal.data.oidcVerifier = "verifier-1"
	e03SSODBGlobal.data.oidcBrowser = "browser-bind-1"
	e03SSODBGlobal.mu.Unlock()

	callOIDCCallback := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/sso/oidc/callback?code=c1&state=s1&format=json", nil)
		req.AddCookie(&http.Cookie{Name: "hiops_sso_bind", Value: "browser-bind-1"})
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// Case A: RS256 token triggers fetchJWKS against closed port -> 401 with zero dial/network leak.
	tokenToReturn = makeHS256JWT(t, "RS256", oidcClientSecret, map[string]any{
		"iss": mockIdP.URL, "aud": "hiops-client", "sub": "u1", "nonce": "nonce-1", "exp": time.Now().Add(time.Hour).Unix(),
	})
	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	rec = callOIDCCallback()
	log.SetOutput(origOut)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("OIDC unreachable JWKS status = %d, want 401; body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get(httpx.RequestIDHeader) == "" {
		t.Fatalf("expected %s header on OIDC verification failure", httpx.RequestIDHeader)
	}
	assertIAMNoLeak(t, rec.Body.String(), "fetch jwks", "dial tcp", "connection refused", closedAddr, oidcClientSecret, "RS256")
	assertIAMNoLeak(t, logBuf.String(), oidcClientSecret, tokenToReturn, "connection refused")

	// Case B: Alg mismatch ("none" vs "RS256") -> 401 with zero English JWT leak.
	tokenToReturn = makeHS256JWT(t, "none", oidcClientSecret, map[string]any{
		"iss": mockIdP.URL, "aud": "hiops-client", "sub": "u1", "nonce": "nonce-1", "exp": time.Now().Add(time.Hour).Unix(),
	})
	rec = callOIDCCallback()
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("OIDC alg mismatch status = %d, want 401", rec.Code)
	}
	assertIAMNoLeak(t, rec.Body.String(), "jwt alg", "does not match", "provider configured", "RS256", "none", oidcClientSecret)

	// 4. POST /sso/ldap/login: empty fields -> 422 G05 field errors.
	ldapCfgClosed, _ := json.Marshal(map[string]any{
		"url":        "ldap://" + closedAddr,
		"bindDn":     "cn=svc,dc=example,dc=com",
		"baseDn":     "dc=example,dc=com",
		"userFilter": "(uid=%s)",
	})
	e03SSODBGlobal.mu.Lock()
	e03SSODBGlobal.data.kind = "ldap"
	e03SSODBGlobal.data.enabled = true
	e03SSODBGlobal.data.configJSON = ldapCfgClosed
	e03SSODBGlobal.data.secretCipher = []byte(ldapBindSecret)
	e03SSODBGlobal.mu.Unlock()

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/sso/ldap/login", strings.NewReader(`{"username":" ","password":""}`)))
	assertFieldErrorResponse(t, rec, "username", "password")

	// Unreachable LDAP server -> 502 safe Chinese, zero dial/IP/password leak in response & logs.
	logBuf.Reset()
	log.SetOutput(&logBuf)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/sso/ldap/login",
		strings.NewReader(fmt.Sprintf(`{"username":"ldap-alice","password":%q}`, userLoginSecret))))
	log.SetOutput(origOut)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("unreachable LDAP status = %d, want 502; body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get(httpx.RequestIDHeader) == "" {
		t.Fatalf("expected %s header on LDAP 502", httpx.RequestIDHeader)
	}
	assertIAMNoLeak(t, rec.Body.String(), "dial tcp", "connection refused", closedAddr, "127.0.0.1", ldapBindSecret, userLoginSecret)
	assertIAMNoLeak(t, logBuf.String(), ldapBindSecret, userLoginSecret, "connection refused", closedAddr)

	// Outbound strict refusal -> 502 safe policy message without internal IP/purpose leak.
	outbound.SetStaticOutboundPolicy(outbound.OutboundPolicy{Strict: true})
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/sso/ldap/login",
		strings.NewReader(`{"username":"ldap-alice","password":"GoodLdapPass!2026"}`)))
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "出站安全策略") {
		t.Fatalf("outbound-denied LDAP status = %d body=%s", rec.Code, rec.Body.String())
	}
	assertIAMNoLeak(t, rec.Body.String(), "127.0.0.1", closedAddr, "ldap：")

	// Service bind failure (resultCode 49) & corrupt BER -> 502 without protocol/BER/result-code leak.
	outbound.SetStaticOutboundPolicy(outbound.OutboundPolicy{Strict: false})
	for _, mode := range []string{"service_bind_fail", "corrupt_ber"} {
		ldapURL, stop := startE03MockLDAPServer(t, mode)
		cfgB, _ := json.Marshal(map[string]any{
			"url":        ldapURL,
			"bindDn":     "cn=svc,dc=example,dc=com",
			"baseDn":     "dc=example,dc=com",
			"userFilter": "(uid=%s)",
		})
		e03SSODBGlobal.mu.Lock()
		e03SSODBGlobal.data.configJSON = cfgB
		e03SSODBGlobal.mu.Unlock()
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/sso/ldap/login",
			strings.NewReader(`{"username":"ldap-alice","password":"GoodLdapPass!2026"}`)))
		stop()
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("LDAP mode=%s status = %d, want 502; body=%s", mode, rec.Code, rec.Body.String())
		}
		assertIAMNoLeak(t, rec.Body.String(), "ldap service bind", "result code", "49", "unexpected LDAP", "BER", ldapBindSecret)
	}

	// Normal LDAP server: wrong user password -> 401; valid password -> 200.
	ldapURL, stop := startE03MockLDAPServer(t, "ok")
	defer stop()
	cfgOK, _ := json.Marshal(map[string]any{
		"url":        ldapURL,
		"bindDn":     "cn=svc,dc=example,dc=com",
		"baseDn":     "dc=example,dc=com",
		"userFilter": "(uid=%s)",
	})
	e03SSODBGlobal.mu.Lock()
	e03SSODBGlobal.data.configJSON = cfgOK
	e03SSODBGlobal.mu.Unlock()

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/sso/ldap/login",
		strings.NewReader(`{"username":"ldap-alice","password":"wrong-password"}`)))
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "LDAP 账号或密码有误") {
		t.Fatalf("bad LDAP credentials: %d %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/sso/ldap/login",
		strings.NewReader(`{"username":"ldap-alice","password":"GoodLdapPass!2026"}`)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"username":"ldap-alice"`) {
		t.Fatalf("valid LDAP login: %d %s", rec.Code, rec.Body.String())
	}

	// 5. PUT /system/menus: unknown key must NOT echo untrusted key string.
	nav := menu.NavService{
		ActorAuth: func(http.ResponseWriter, *http.Request) (httpx.Actor, bool) {
			return httpx.Actor{ID: "u-e03-admin", Name: "合成管理员", IsAdmin: true}, true
		},
	}
	rec = httptest.NewRecorder()
	nav.HandleUpdateSystemMenus(rec, httptest.NewRequest(http.MethodPut, "/api/v1/system/menus",
		strings.NewReader(`{"items":[{"key":"secret_menu_key_marker"}]}`)))
	assertFieldErrorResponse(t, rec, "items[0].key")
	assertIAMNoLeak(t, rec.Body.String(), "secret_menu_key_marker")

	// 6. Legacy AccountDirectory DB fault returns 500 with requestId and zero SQL leak.
	e03SSODBGlobal.mu.Lock()
	e03SSODBGlobal.data.failErr = errors.New(iamPrivateFaultMarker)
	e03SSODBGlobal.mu.Unlock()
	iamSvc, err := iam.NewService(db, false, "", "", func() string { return "main" }, func() string { return "app" })
	if err != nil {
		t.Fatal(err)
	}
	dirReq := httptest.NewRequest(http.MethodGet, "/api/v1/system/usermanager", nil)
	dirReq.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: "admin-sess"})
	dirRec := httptest.NewRecorder()
	iamSvc.AccountDirectory(dirRec, dirReq)
	if dirRec.Code != http.StatusInternalServerError || dirRec.Header().Get(httpx.RequestIDHeader) == "" {
		t.Fatalf("AccountDirectory DB fault = %d header=%q body=%s", dirRec.Code, dirRec.Header().Get(httpx.RequestIDHeader), dirRec.Body.String())
	}
	assertIAMNoLeak(t, dirRec.Body.String(), "private_iam_marker", "pq:", "/private/")
}

func TestIAME03SSOAndLDAPEndToEndPostgres(t *testing.T) {
	dsn := testkit.PostgresDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	srv, err := app.New(context.Background(), db, app.Options{
		AdminPassword:  "IAME03Admin!2026",
		EnvironmentDSN: dsn,
		Delivery:       wire.Options{CredentialKey: strings.Repeat("7c", 32)},
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	t.Cleanup(func() {
		srv.Close()
		outbound.SetDefaultCache(nil)
		outbound.SetOutboundPolicyProvider(nil)
		outbound.SetPlatformRegisteredProvider(nil)
		sso.ResetJWKSCacheForTest()
	})

	ts := httptest.NewServer(srv.Handler(nil))
	t.Cleanup(ts.Close)

	// Log in as admin.
	loginBody, _ := json.Marshal(map[string]string{"username": "admin", "password": "IAME03Admin!2026"})
	resp, err := ts.Client().Post(ts.URL+"/api/v1/login", "application/json", bytes.NewReader(loginBody))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("admin login failed: %d %s", resp.StatusCode, raw)
	}
	var sessionCookie, csrfCookie *http.Cookie
	for _, ck := range resp.Cookies() {
		switch ck.Name {
		case httpx.SessionCookieName:
			sessionCookie = ck
		case httpx.CSRFCookieName:
			csrfCookie = ck
		}
	}

	doAdmin := func(method, path string, body any) (int, []byte) {
		t.Helper()
		b, _ := json.Marshal(body)
		req, err := http.NewRequest(method, ts.URL+path, bytes.NewReader(b))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(sessionCookie)
		if csrfCookie != nil {
			req.AddCookie(csrfCookie)
			req.Header.Set("X-CSRF-Token", csrfCookie.Value)
		}
		r, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		raw, _ := io.ReadAll(r.Body)
		return r.StatusCode, raw
	}

	// 1. Invalid LDAP userFilter rejected on save (422) without echoing secret input.
	code, raw := doAdmin(http.MethodPut, "/api/v1/system/sso/ldap", map[string]any{
		"name":    "测试 LDAP",
		"enabled": false,
		"config": map[string]any{
			"url":        "ldap://127.0.0.1:389",
			"baseDn":     "dc=example,dc=com",
			"userFilter": "(bad$secret_field=%s)",
		},
	})
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("bad disabled LDAP filter status = %d, want 422; body=%s", code, raw)
	}
	assertIAMNoLeak(t, string(raw), "bad$secret_field")

	// 2. Normal LDAP save & login + wrong password 401 + unreachable 502 without leaks.
	ldapURL, stopLDAP := startE03MockLDAPServer(t, "ok")
	code, raw = doAdmin(http.MethodPut, "/api/v1/system/sso/ldap", map[string]any{
		"name":          "隔离测试 LDAP",
		"enabled":       true,
		"autoProvision": true,
		"secret":        "PG_BIND_SECRET_XYZ",
		"config": map[string]any{
			"url":        ldapURL,
			"bindDn":     "cn=svc,dc=example,dc=com",
			"baseDn":     "dc=example,dc=com",
			"userFilter": "(uid=%s)",
		},
	})
	if code != http.StatusOK {
		stopLDAP()
		t.Fatalf("save LDAP provider: %d %s", code, raw)
	}
	assertIAMNoLeak(t, string(raw), "PG_BIND_SECRET_XYZ")

	// Valid LDAP login -> 200.
	rOK, err := ts.Client().Post(ts.URL+"/api/v1/sso/ldap/login", "application/json",
		strings.NewReader(`{"username":"ldap-alice","password":"GoodLdapPass!2026"}`))
	if err != nil {
		stopLDAP()
		t.Fatal(err)
	}
	rOKBody, _ := io.ReadAll(rOK.Body)
	rOK.Body.Close()
	if rOK.StatusCode != http.StatusOK {
		stopLDAP()
		t.Fatalf("valid LDAP login = %d %s", rOK.StatusCode, rOKBody)
	}

	// Wrong LDAP password -> 401.
	rBad, err := ts.Client().Post(ts.URL+"/api/v1/sso/ldap/login", "application/json",
		strings.NewReader(`{"username":"ldap-alice","password":"WrongPassword!"}`))
	if err != nil {
		stopLDAP()
		t.Fatal(err)
	}
	rBadBody, _ := io.ReadAll(rBad.Body)
	rBad.Body.Close()
	if rBad.StatusCode != http.StatusUnauthorized {
		stopLDAP()
		t.Fatalf("wrong LDAP password = %d %s", rBad.StatusCode, rBadBody)
	}

	// Stop LDAP server -> 502 safe Chinese without dial/IP/bind-password leak.
	stopLDAP()
	rDown, err := ts.Client().Post(ts.URL+"/api/v1/sso/ldap/login", "application/json",
		strings.NewReader(`{"username":"ldap-alice","password":"GoodLdapPass!2026"}`))
	if err != nil {
		t.Fatal(err)
	}
	rDownBody, _ := io.ReadAll(rDown.Body)
	rDown.Body.Close()
	if rDown.StatusCode != http.StatusBadGateway {
		t.Fatalf("stopped LDAP server = %d %s", rDown.StatusCode, rDownBody)
	}
	assertIAMNoLeak(t, string(rDownBody), "dial tcp", "connection refused", "127.0.0.1", "PG_BIND_SECRET_XYZ", "GoodLdapPass!2026")

	// 3. OIDC save + normal HS256 login + tampered token 401 without raw JWT error leak.
	const pgOIDCSecret = "PG_OIDC_HS256_SECRET_VALUE"
	var idpNonce string
	tamperToken := false
	mockOIDC := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/authorize":
			idpNonce = r.URL.Query().Get("nonce")
			q := url.Values{"code": {"auth-code-1"}, "state": {r.URL.Query().Get("state")}, "format": {"json"}}
			http.Redirect(w, r, r.URL.Query().Get("redirect_uri")+"?"+q.Encode(), http.StatusFound)
		case "/token":
			sigSecret := pgOIDCSecret
			if tamperToken {
				sigSecret = "wrong-signing-secret"
			}
			tok := makeHS256JWT(t, "HS256", sigSecret, map[string]any{
				"iss": "https://idp.pg.local", "aud": "hiops-pg", "sub": "oidc-bob",
				"preferred_username": "oidc-bob", "name": "OIDC Bob",
				"nonce": idpNonce, "exp": time.Now().Add(time.Hour).Unix(),
			})
			_ = json.NewEncoder(w).Encode(map[string]any{"id_token": tok, "access_token": "at-1"})
		}
	}))
	defer mockOIDC.Close()

	code, raw = doAdmin(http.MethodPut, "/api/v1/system/sso/oidc", map[string]any{
		"name":          "隔离测试 OIDC",
		"enabled":       true,
		"autoProvision": true,
		"secret":        pgOIDCSecret,
		"config": map[string]any{
			"issuer":                "https://idp.pg.local",
			"clientId":              "hiops-pg",
			"redirectUri":           ts.URL + "/api/v1/sso/oidc/callback",
			"authorizationEndpoint": mockOIDC.URL + "/authorize",
			"tokenEndpoint":         mockOIDC.URL + "/token",
			"jwksUri":               mockOIDC.URL + "/jwks",
			"idTokenSigningAlg":     "HS256",
		},
	})
	if code != http.StatusOK {
		t.Fatalf("save OIDC provider: %d %s", code, raw)
	}

	// Normal OIDC start -> authorize -> callback succeeds with 200.
	startResp, err := ts.Client().Get(ts.URL + "/api/v1/sso/oidc/start?format=json")
	if err != nil {
		t.Fatal(err)
	}
	var startData struct {
		AuthorizeURL string `json:"authorizeUrl"`
		State        string `json:"state"`
	}
	_ = json.NewDecoder(startResp.Body).Decode(&startData)
	bindCookies := startResp.Cookies()
	startResp.Body.Close()

	noRedir := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	authResp, err := noRedir.Get(startData.AuthorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	cbLoc := authResp.Header.Get("Location")
	authResp.Body.Close()

	cbReq, _ := http.NewRequest(http.MethodGet, cbLoc, nil)
	for _, ck := range bindCookies {
		cbReq.AddCookie(ck)
	}
	cbResp, err := noRedir.Do(cbReq)
	if err != nil {
		t.Fatal(err)
	}
	cbBody, _ := io.ReadAll(cbResp.Body)
	cbResp.Body.Close()
	if cbResp.StatusCode != http.StatusOK || !strings.Contains(string(cbBody), `"username":"oidc-bob"`) {
		t.Fatalf("valid OIDC callback = %d %s", cbResp.StatusCode, cbBody)
	}

	// Tampered OIDC ID token -> 401 safe Chinese without leaking "invalid HS256 signature" or secret.
	tamperToken = true
	startResp2, err := ts.Client().Get(ts.URL + "/api/v1/sso/oidc/start?format=json")
	if err != nil {
		t.Fatal(err)
	}
	var startData2 struct {
		AuthorizeURL string `json:"authorizeUrl"`
	}
	_ = json.NewDecoder(startResp2.Body).Decode(&startData2)
	bindCookies2 := startResp2.Cookies()
	startResp2.Body.Close()

	authResp2, err := noRedir.Get(startData2.AuthorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	cbLoc2 := authResp2.Header.Get("Location")
	authResp2.Body.Close()

	cbReq2, _ := http.NewRequest(http.MethodGet, cbLoc2, nil)
	for _, ck := range bindCookies2 {
		cbReq2.AddCookie(ck)
	}
	cbResp2, err := noRedir.Do(cbReq2)
	if err != nil {
		t.Fatal(err)
	}
	cbBody2, _ := io.ReadAll(cbResp2.Body)
	cbResp2.Body.Close()
	if cbResp2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("tampered OIDC callback = %d %s", cbResp2.StatusCode, cbBody2)
	}
	assertIAMNoLeak(t, string(cbBody2), "invalid HS256", "signature", pgOIDCSecret)
}
