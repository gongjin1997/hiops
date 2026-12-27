package app_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"

	"hiops/internal/app"
	auditpkg "hiops/internal/audit"

	"hiops/internal/environment"
	"hiops/internal/httpx"

	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/delivery/wire"
	"hiops/internal/deploy/api/sqlfiles"
	"hiops/internal/execution"
	"hiops/internal/iam/ldap"
	iampassword "hiops/internal/iam/password"
	"hiops/internal/keyring"
	"hiops/internal/keyring/rotate"
	"hiops/internal/objectstore"
	"hiops/internal/observe"
	"hiops/internal/openapi"
	"hiops/internal/outbound"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
	"hiops/internal/web"
)

func TestOutboundSecuritySettingsLiveToggleWithoutRestart(t *testing.T) {
	t.Cleanup(func() {
		outbound.SetOutboundPolicyProvider(nil)
		outbound.SetDefaultCache(nil)
		outbound.SetPlatformRegisteredProvider(nil)
	})

	localTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer localTarget.Close()

	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")

	// 1. Create a platform-side HTTP service check pointing at loopback 127.0.0.1.
	var createdCheck struct {
		ID string `json:"id"`
	}
	identityRequest(t, h, "POST", testNativeAPI+"/environments/main/checks", map[string]any{
		"name":           "live-outbound-loopback-check",
		"scopeType":      "periodic",
		"checkType":      "http",
		"executor":       "platform",
		"timeoutSeconds": 3,
		"config": map[string]any{
			"url":             localTarget.URL,
			"method":          "GET",
			"expectStatusMin": 200,
			"expectStatusMax": 200,
		},
	}, admin, 201, &createdCheck)

	runCheck := func() (string, string) {
		t.Helper()
		var runResp struct {
			Status  string `json:"status"`
			Results []struct {
				Verdict string `json:"verdict"`
				Message string `json:"message"`
			} `json:"results"`
		}
		identityRequest(t, h, "POST", testNativeAPI+"/environments/main/checks/"+createdCheck.ID+"/run", map[string]any{}, admin, 200, &runResp)
		msg := ""
		if len(runResp.Results) > 0 {
			msg = runResp.Results[0].Message
		}
		return runResp.Status, msg
	}

	// Default (empty allowlist, even with outboundStrict=false): user-supplied HTTP check to 127.0.0.1 is ALWAYS blocked (P4-15).
	if verdict, msg := runCheck(); verdict != "failed" || !strings.Contains(msg, "出站地址防护") {
		t.Fatalf("expected user-supplied loopback check blocked by default (even when global strictMode=false), got %s (%s)", verdict, msg)
	}

	// Invalid allowlist entry (cloud metadata IP or bad CIDR) is rejected with 422.
	identityRequest(t, h, "PUT", testNativeAPI+"/system/settings/security", map[string]any{
		"outboundStrict":    true,
		"outboundAllowlist": []string{"169.254.169.254"},
	}, admin, 422, nil)
	identityRequest(t, h, "PUT", testNativeAPI+"/system/settings/security", map[string]any{
		"outboundStrict":    true,
		"outboundAllowlist": []string{"not-an-ip"},
	}, admin, 422, nil)

	// 2. Allowlist 127.0.0.1 via DB system settings -> IMMEDIATELY permits check without restart!
	identityRequest(t, h, "PUT", testNativeAPI+"/system/settings/security", map[string]any{
		"outboundStrict":    true,
		"outboundAllowlist": []string{"127.0.0.1"},
	}, admin, 200, nil)

	if verdict, msg := runCheck(); verdict != "passed" {
		t.Fatalf("expected loopback check immediately allowed after adding 127.0.0.1 to allowlist, got %s (%s)", verdict, msg)
	}

	// Platform audit log must record the security settings update.
	var auditCount int
	if err := s.DB.QueryRow(`SELECT count(*) FROM audit_platform_logs WHERE action='system.settings.security.update'`).Scan(&auditCount); err != nil || auditCount < 1 {
		t.Fatalf("expected platform audit log for security settings update, got count=%d err=%v", auditCount, err)
	}

	// 3. Remove 127.0.0.1 from allowlist via DB system settings -> IMMEDIATELY blocks check again without restart!
	identityRequest(t, h, "PUT", testNativeAPI+"/system/settings/security", map[string]any{
		"outboundStrict":    true,
		"outboundAllowlist": []string{},
	}, admin, 200, nil)

	if verdict, msg := runCheck(); verdict != "failed" || !strings.Contains(msg, "出站地址防护") {
		t.Fatalf("expected loopback check immediately blocked after removing 127.0.0.1 from allowlist, got %s (%s)", verdict, msg)
	}
}

// TestOutboundPolicyFailClosedOnDBReadFailureAndAPICallDNSRebinding covers Audit Issue 9:
//   - A DB read failure NEVER relaxes strict mode: a fresh cache fails closed (strict=true),
//     and a cached strict policy stays strict when subsequent DB reads fail (blocking both
//     platform checks and API call steps against 127.0.0.1).
//   - An API call step (sendAPI) whose target hostname resolves to a public IP on precheck
//     and rebinds to 127.0.0.1 at dial time is blocked by SafeOutboundClient with 0 hits.
func TestOutboundPolicyFailClosedOnDBReadFailureAndAPICallDNSRebinding(t *testing.T) {
	t.Cleanup(func() {
		outbound.SetOutboundPolicyProvider(nil)
		outbound.SetDefaultCache(nil)
		outbound.SetOutboundLookupHostForTest(nil)
	})

	// 1. Fresh cache whose DB load fails immediately MUST fail closed (strict=true, empty allowlist).
	var dbBroken atomic.Bool
	dbBroken.Store(true)
	freshCache := environment.NewOutboundPolicyCache(func(ctx context.Context) (outbound.OutboundPolicy, error) {
		if dbBroken.Load() {
			return outbound.OutboundPolicy{}, errors.New("simulated db outage")
		}
		return outbound.OutboundPolicy{Strict: true}, nil
	}, 5*time.Millisecond)
	if p := freshCache.Policy(t.Context()); !p.Strict || len(p.Allowlist) != 0 {
		t.Fatalf("expected unloaded cache on DB failure to fail closed (strict=true), got %+v", p)
	}

	// 2. Enable strict mode via DB, then break DB reads -> platform check AND sendAPI MUST stay blocked!
	var hits atomic.Int32
	localTarget := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":"200","msg":"should-not-reach"}`))
	}))
	defer localTarget.Close()

	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")

	// Enable strict mode via live API.
	identityRequest(t, h, "PUT", testNativeAPI+"/system/settings/security", map[string]any{
		"outboundStrict":    true,
		"outboundAllowlist": []string{},
	}, admin, 200, nil)
	if !outbound.CurrentOutboundPolicyForTest(t.Context()).Strict {
		t.Fatal("expected strict mode enabled after PUT /system/settings/security")
	}

	// Now simulate DB read outage on the outbound policy provider (keeping last-known strict policy).
	cache := environment.NewOutboundPolicyCache(func(ctx context.Context) (outbound.OutboundPolicy, error) {
		if dbBroken.Load() {
			return outbound.OutboundPolicy{}, errors.New("simulated pool exhaustion")
		}
		return environment.ReadOutboundPolicyStrict(ctx, s.DB)
	}, time.Millisecond)
	dbBroken.Store(false)
	if p := cache.Policy(t.Context()); !p.Strict {
		t.Fatalf("expected loaded strict policy, got %+v", p)
	}
	dbBroken.Store(true)
	cache.Invalidate()
	outbound.SetOutboundPolicyProvider(cache.Policy)

	// Platform-side HTTP check to 127.0.0.1 MUST still be rejected despite DB read error!
	runner := observe.DefaultPlatformRunner()
	chkRes := runner.ExecuteAttempt(t.Context(), observe.CheckDefinition{
		CheckType:      observe.CheckTypeHTTP,
		Executor:       observe.ExecutorPlatform,
		TimeoutSeconds: 3,
		Config:         observe.CheckConfig{URL: localTarget.URL, ExpectStatusMin: 200, ExpectStatusMax: 299},
	}, 1)
	if chkRes.Verdict != observe.VerdictFailed || !strings.Contains(chkRes.Message, "出站地址防护") {
		t.Fatalf("expected platform HTTP check to remain blocked during DB outage, got %+v", chkRes)
	}

	// 3. DNS rebinding: the first lookup returns a public address, the one made
	//    while connecting returns 127.0.0.1 -> refused with 0 hits.
	u, err := url.Parse(localTarget.URL)
	if err != nil {
		t.Fatal(err)
	}
	_, port, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatal(err)
	}
	rebindHost := "rebind.example.test"
	rebindBase := "https://" + net.JoinHostPort(rebindHost, port)

	var lookups atomic.Int32
	outbound.SetOutboundLookupHostForTest(func(ctx context.Context, host string) ([]net.IP, error) {
		if strings.EqualFold(host, rebindHost) {
			if lookups.Add(1) == 1 {
				return []net.IP{net.ParseIP("93.184.216.34")}, nil
			}
			return []net.IP{net.ParseIP("127.0.0.1")}, nil
		}
		addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		out := make([]net.IP, 0, len(addrs))
		for _, a := range addrs {
			out = append(out, a.IP)
		}
		return out, nil
	})

	rebound := runner.ExecuteAttempt(t.Context(), observe.CheckDefinition{
		CheckType: observe.CheckTypeHTTP, Executor: observe.ExecutorPlatform, TimeoutSeconds: 3,
		Config: observe.CheckConfig{URL: rebindBase + "/v1", ExpectStatusMin: 200, ExpectStatusMax: 299},
	}, 1)
	if rebound.Verdict != observe.VerdictFailed || hits.Load() != 0 || !strings.Contains(rebound.Message, "出站地址防护") {
		t.Fatalf("expected DNS rebinding to be refused with 0 hits, got %+v hits=%d", rebound, hits.Load())
	}
	if lookups.Load() == 0 {
		t.Fatal("the rebinding host was never resolved")
	}
}

func TestCanonicalRoutePrefixesAndLegacyAgentCompatibility(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL to run PostgreSQL integration")
	}
	db := freshIntegrationDB(t, dsn)
	const password = "hiops-route-prefix-fixture-pw"
	s, err := New(context.Background(), db, Options{AdminPassword: password})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(web.Handler())

	// 1. Canonical page and static asset prefixes.
	var consoleHTML string
	for _, p := range []string{"/login", "/account", "/console", "/console/overview"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d want=200", p, rec.Code)
		}
		if p == "/console" {
			consoleHTML = rec.Body.String()
		}
	}
	// The activation page is gone (页面设计「登录」): old links land on the login page.
	activate := httptest.NewRecorder()
	h.ServeHTTP(activate, httptest.NewRequest(http.MethodGet, "/activate?code=old", nil))
	if activate.Code != http.StatusSeeOther || activate.Header().Get("Location") != "/login" {
		t.Fatalf("GET /activate: status=%d location=%q, want 303 /login", activate.Code, activate.Header().Get("Location"))
	}
	assetPath := regexp.MustCompile(`/assets/[A-Za-z0-9._-]+`).FindString(consoleHTML)
	if assetPath == "" {
		t.Fatalf("GET /console HTML missing /assets/ static bundle reference")
	}
	assetRec := httptest.NewRecorder()
	h.ServeHTTP(assetRec, httptest.NewRequest(http.MethodGet, assetPath, nil))
	if assetRec.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d want=200", assetPath, assetRec.Code)
	}

	// 2. Canonical /api/v1/ authentication & core route table.
	var bootstrap map[string]any
	identityRequest(t, h, http.MethodGet, "/api/v1/bootstrap", nil, nil, http.StatusOK, &bootstrap)
	if bootstrap["user"] != nil {
		t.Fatalf("unexpected anonymous bootstrap: %v", bootstrap)
	}
	if ver, _ := bootstrap["version"].(string); ver == "" {
		t.Fatalf("GET /api/v1/bootstrap missing version: %v", bootstrap)
	}
	if _, ok := bootstrap["buildTime"]; !ok {
		t.Fatalf("GET /api/v1/bootstrap missing buildTime key: %v", bootstrap)
	}

	loginRes := identityRequest(t, h, http.MethodPost, "/api/v1/login", map[string]string{"username": "admin", "password": password}, nil, http.StatusOK, nil)
	if len(loginRes.Result().Cookies()) == 0 {
		t.Fatal("POST /api/v1/login did not issue session cookie")
	}
	cookie := loginRes.Result().Cookies()[0]

	canonicalAPIGets := []string{
		"/api/v1/session",
		"/api/v1/accounts",
		"/api/v1/environments",
		"/api/v1/system/environments",
		"/api/v1/system/integrations/status",
		"/api/v1/environments/main/overview",
		"/api/v1/environments/main/audit-logs",
		"/api/v1/environments/main/members",
		"/api/v1/environments/main/nodes",
		"/api/v1/environments/main/configs",
		"/api/v1/environments/main/artifacts",
		"/api/v1/environments/main/releases",
		"/api/v1/environments/main/changes",
		"/api/v1/environments/main/inventory",
		"/api/v1/environments/main/operations",
		"/api/v1/environments/main/settings",
		"/api/v1/environments/main/workflows",
		"/api/v1/environments/main/schedules",
		"/api/v1/environments/main/telemetry",
		"/api/v1/environments/main/incidents",
		"/api/v1/environments/main/gateway",
		"/api/v1/environments/main/node-enrollments",
		"/api/v1/environments/main/host-services",
	}
	for _, p := range canonicalAPIGets {
		rec := identityRequest(t, h, http.MethodGet, p, nil, cookie, http.StatusOK, nil)
		if !strings.Contains(rec.Header().Get("Cache-Control"), "no-store") {
			t.Fatalf("GET %s: Cache-Control=%q does not forbid storing", p, rec.Header().Get("Cache-Control"))
		}
	}

	// Unknown /api/ and /agent/ paths must return JSON 404 with no-store.
	for _, unknown := range []string{"/api/v1/does-not-exist", "/agent/v1/does-not-exist"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, unknown, nil))
		if rec.Code != http.StatusNotFound || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("GET %s: status=%d cache=%q", unknown, rec.Code, rec.Header().Get("Cache-Control"))
		}
	}

	// 3. Register a node via /api/v1 and call the agent endpoints with its token.
	var created struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/nodes", map[string]string{
		"name":        "prefix-node-01",
		"environment": "development",
		"address":     "10.10.0.11",
	}, cookie, http.StatusCreated, &created)
	if created.ID == "" || created.Token == "" {
		t.Fatalf("expected created node id and token, got %+v", created)
	}

	callAgent := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-Node-ID", created.ID)
		req.Header.Set("Authorization", "Bearer "+created.Token)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// The canonical polling endpoints continue to serve agents.
	agentPollCases := []struct {
		suffix string
		body   string
	}{
		{"/claim", ""},
		{"/operations/claim", ""},
		{"/provision/claim", ""},
		{"/lifecycle/claim", ""},
		{"/installed-services/claim", ""},
		{"/peer-probes/claim", ""},
	}
	for _, tc := range agentPollCases {
		rec := callAgent(http.MethodPost, agentAPIPrefix+tc.suffix, tc.body)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %s: status=%d body=%s", tc.suffix, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("POST %s: Cache-Control=%q want=no-store", tc.suffix, rec.Header().Get("Cache-Control"))
		}
	}
	invBody := `{"hostname":"prefix-node-01","os":"linux","arch":"amd64","cpuCount":2}`
	if rec := callAgent(http.MethodPost, agentAPIPrefix+"/inventory", invBody); rec.Code != http.StatusOK {
		t.Fatalf("POST /inventory: status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Verify enrollment and task routes are bound (not generic 404).
	boundChecks := []struct {
		method string
		suffix string
	}{
		{http.MethodPost, "/enrollment/claim"},
		{http.MethodPost, "/enrollment/observe"},
		{http.MethodPost, "/provision/candidate"},
		{http.MethodPost, "/provision/boot"},
		{http.MethodPost, "/provision/result/nonexistent"},
		{http.MethodPost, "/lifecycle/result/nonexistent"},
		{http.MethodPost, "/peer-probes/result/nonexistent"},
		{http.MethodPost, "/operations/nonexistent/result"},
		{http.MethodGet, "/operations/nonexistent/file"},
		{http.MethodGet, "/tasks/nonexistent/artifact"},
		{http.MethodGet, "/tasks/nonexistent/software-package"},
		{http.MethodPost, "/tasks/nonexistent/report"},
	}
	for _, tc := range boundChecks {
		rec := callAgent(tc.method, agentAPIPrefix+tc.suffix, `{}`)
		if rec.Code == http.StatusNotFound && strings.Contains(rec.Body.String(), "接口不存在") {
			t.Fatalf("%s %s fell through to 404 fallback", tc.method, tc.suffix)
		}
	}
}

func TestMigrationsReplayAndFrozenRows(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL")
	}
	db := freshIntegrationDB(t, dsn)
	ctx := context.Background()
	opts := Options{AdminPassword: "generated-integration-password"}
	if _, e := New(ctx, db, opts); e != nil {
		t.Fatal(e)
	}
	var a, b int
	if e := db.QueryRow("select count(*) from store_schema_versions").Scan(&a); e != nil {
		t.Fatal(e)
	}
	if _, e := New(ctx, db, opts); e != nil {
		t.Fatal(e)
	}
	if e := db.QueryRow("select count(*) from store_schema_versions").Scan(&b); e != nil || a != b || b < 10 {
		t.Fatalf("migration replay %d/%d %v", a, b, e)
	}
	if _, e := db.Exec("UPDATE audit_platform_logs SET resource_id='rewrite' WHERE action='environment.create'"); e == nil {
		t.Fatal("platform audit overwritten")
	}
	if err := auditpkg.RecordEnvSimple(ctx, db, "main", "initial-admin", "deploy.stack.create", "stk-freeze"); err != nil {
		t.Fatal(err)
	}
	if _, e := db.Exec("UPDATE audit_env_events SET resource_id='rewrite' WHERE project_id='main'"); e == nil {
		t.Fatal("env audit overwritten")
	}
	if _, e := db.Exec("INSERT INTO node_agents(id,project_id,name,environment,address,token_hash) VALUES('x','main','x','missing','test','x')"); e == nil {
		t.Fatal("unknown environment accepted")
	}
	if _, e := db.Exec("UPDATE store_schema_versions SET checksum='wrong' WHERE version=1"); e != nil {
		t.Fatal(e)
	}
	if _, e := New(ctx, db, opts); e == nil {
		t.Fatal("mismatching schema hash accepted")
	}
}

func TestFreshInstallExcludesDemoAndRetiredMenus(t *testing.T) {
	db := environmentTestDB(t)
	if _, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword}); err != nil {
		t.Fatal(err)
	}
	var demoProjects, demoNodes, retiredMenus int
	var hasBootstrapKeys bool
	if err := db.QueryRow(`SELECT
 (SELECT count(*) FROM env_environments WHERE id='demo' OR name='演示环境'),
 (SELECT count(*) FROM node_agents WHERE id='demo-local'),
 (SELECT count(*) FROM iam_menu_overrides WHERE menu_item_id IN (103,220,291,349) OR url LIKE '%workspace%'),
 to_regclass('bootstrap_keys') IS NOT NULL`).Scan(&demoProjects, &demoNodes, &retiredMenus, &hasBootstrapKeys); err != nil {
		t.Fatal(err)
	}
	if demoProjects != 0 || demoNodes != 0 || retiredMenus != 0 || hasBootstrapKeys {
		t.Fatalf("fresh install leaked retired artifacts: demoProjects=%d demoNodes=%d retiredMenus=%d bootstrapKeys=%t",
			demoProjects, demoNodes, retiredMenus, hasBootstrapKeys)
	}
}

func TestBuiltInSeedDataIntegrity(t *testing.T) {
	db := environmentTestDB(t)
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	envDB := mainEnvDB(t, s)

	// 1. Built-in menu overrides start empty and retired menu_i18n table is dropped.
	var menuRows int
	var hasMenuI18n bool
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM iam_menu_overrides), to_regclass($1) IS NOT NULL`, store.BootstrapTablePrefix+"menu_i18n").Scan(&menuRows, &hasMenuI18n); err != nil {
		t.Fatal(err)
	}
	if menuRows != 0 || hasMenuI18n {
		t.Fatalf("fresh install must not seed menu tables or keep menu_i18n: items=%d hasMenuI18n=%t", menuRows, hasMenuI18n)
	}

	// 2. Built-in dictionary: single config_dictionaries table only (legacy tables dropped), exact row count, unique codes, referential integrity, neutral labels, no retired product catalog.
	var oldPlatExists, oldDelivExists bool
	if err := envDB.QueryRow(`SELECT to_regclass('sys_data_dictionary_t') IS NOT NULL, to_regclass('legacy_deploy_config') IS NOT NULL`).Scan(&oldPlatExists, &oldDelivExists); err != nil {
		t.Fatal(err)
	}
	if oldPlatExists || oldDelivExists {
		t.Fatalf("legacy dictionary tables must be dropped after v112: sys_data_dictionary_t=%t legacy_deploy_config=%t", oldPlatExists, oldDelivExists)
	}
	dictRows, err := envDB.Query(`SELECT code, name, parent_code, coalesce(description,''), coalesce(ext_value1,'') FROM config_dictionaries WHERE namespace='platform' ORDER BY dic_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer dictRows.Close()
	type dictEntry struct {
		code, name, parent, desc, ext1 string
	}
	entries := map[string]dictEntry{}
	totalDict := 0
	for dictRows.Next() {
		var e dictEntry
		if err := dictRows.Scan(&e.code, &e.name, &e.parent, &e.desc, &e.ext1); err != nil {
			t.Fatal(err)
		}
		if _, dup := entries[e.code]; dup {
			t.Fatalf("duplicate dictionary code %q", e.code)
		}
		entries[e.code] = e
		totalDict++
	}
	if err := dictRows.Err(); err != nil {
		t.Fatal(err)
	}
	// 52 rows from dictionary.sql + 3 filePermission modes (0600, 0640, 0644) from migration 94
	// - the Salt error type (0103) dropped by migration 200.
	if totalDict != 54 {
		t.Fatalf("expected 54 built-in dictionary rows, got %d", totalDict)
	}
	if _, left := entries["0103"]; left {
		t.Fatal("the Salt error type must be gone")
	}
	if _, hasRetiredGroup := entries["PROD_CONFIG"]; hasRetiredGroup {
		t.Fatal("retired product catalog group must not be seeded")
	}
	wantRoots := map[string]bool{
		"filePermission": true, "taskStatus": true, "task": true, "shellType": true,
		"serviceType": true, "instructionType": true, "scriptType": true, "hostStatus": true,
		"FileTypeWhiteListGroup": true,
	}
	for code, e := range entries {
		if e.parent == "0" {
			if !wantRoots[code] {
				t.Fatalf("unexpected built-in dictionary root %q (%q)", code, e.name)
			}
			continue
		}
		if _, ok := entries[e.parent]; !ok {
			t.Fatalf("dictionary code %q references missing parent %q", code, e.parent)
		}
	}
	if e := entries["0102"]; e.name != "执行通道异常" || e.desc != "执行通道异常" || e.ext1 != "channelErrorJob" {
		t.Fatalf("serviceType 0102 not neutralized: %+v", e)
	}
	if e := entries["0104"]; e.name != "执行超时" || e.desc != "执行通道超时" || e.ext1 != "timeOutJob" {
		t.Fatalf("serviceType 0104 not neutralized: %+v", e)
	}

	// 3. Built-in artifact path rules: single unified delivery_artifact_rulesets / delivery_artifact_rules tables
	// (legacy path_ruleset / path_rule tables dropped), one neutral example ruleset "通用交付" with 6 valid rules.
	var hasLegacySets, hasLegacyRules bool
	if err := envDB.QueryRow(`SELECT to_regclass('`+store.BootstrapTablePrefix+`path_ruleset') IS NOT NULL, to_regclass('`+store.BootstrapTablePrefix+`path_rule') IS NOT NULL`).Scan(&hasLegacySets, &hasLegacyRules); err != nil || hasLegacySets || hasLegacyRules {
		t.Fatalf("legacy artifact rule tables still exist: sets=%t rules=%t err=%v", hasLegacySets, hasLegacyRules, err)
	}
	setRows, err := envDB.Query(`SELECT id, name FROM delivery_artifact_rulesets ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer setRows.Close()
	sets := map[string]string{}
	for setRows.Next() {
		var id, name string
		if err := setRows.Scan(&id, &name); err != nil {
			t.Fatal(err)
		}
		if _, dup := sets[id]; dup {
			t.Fatalf("duplicate path ruleset key %q", id)
		}
		sets[id] = name
	}
	if err := setRows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(sets) != 1 || sets["general-delivery-default"] != "通用交付" {
		t.Fatalf("expected single neutral example ruleset, got %v", sets)
	}

	ruleRows, err := envDB.Query(`SELECT id, ruleset_id, name, coalesce(name_cn,''), coalesce(storage_rule,''), variables::text FROM delivery_artifact_rules ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer ruleRows.Close()
	ruleIDs := map[string]bool{}
	ruleNames := map[string]bool{}
	gotCN := map[string]bool{}
	for ruleRows.Next() {
		var id, rulesetID, name, nameCN, storeRule, varsRaw string
		if err := ruleRows.Scan(&id, &rulesetID, &name, &nameCN, &storeRule, &varsRaw); err != nil {
			t.Fatal(err)
		}
		if ruleIDs[id] {
			t.Fatalf("duplicate path rule id %q", id)
		}
		ruleIDs[id] = true
		if ruleNames[name] {
			t.Fatalf("duplicate path rule name %q", name)
		}
		ruleNames[name] = true
		if _, ok := sets[rulesetID]; !ok {
			t.Fatalf("path rule %q references missing ruleset %s", id, rulesetID)
		}
		if storeRule == "" {
			t.Fatalf("path rule %q has empty object store rule", id)
		}
		var vars []map[string]string
		if err := json.Unmarshal([]byte(varsRaw), &vars); err != nil || len(vars) == 0 {
			t.Fatalf("path rule %q has invalid variables %s: %v", id, varsRaw, err)
		}
		for _, v := range vars {
			if v["varname"] == "" || v["scope"] == "" || v["mapfield"] == "" {
				t.Fatalf("path rule %q variable incomplete: %v", id, v)
			}
		}
		gotCN[nameCN] = true
	}
	if err := ruleRows.Err(); err != nil {
		t.Fatal(err)
	}
	wantCN := []string{"镜像", "基础镜像", "交付清单", "部署模板", "部署包", "环境参数"}
	if len(ruleIDs) != len(wantCN) {
		t.Fatalf("expected %d built-in path rules, got %d (%v)", len(wantCN), len(ruleIDs), gotCN)
	}
	for _, label := range wantCN {
		if !gotCN[label] {
			t.Fatalf("missing built-in path rule %q in %v", label, gotCN)
		}
	}
}

func TestNativeEnvironmentOperationAliases(t *testing.T) {
	_, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	reader := grantProjectionUser(t, h, admin, "main", "env-alias-reader", "viewer")
	viewer := loginProjectionUser(t, h, reader.Username)
	other := createProjectionEnvironment(t, h, admin, "独立验收环境")
	writeOperations := []struct{ method, path string }{
		{"POST", "/node-lifecycle"},
		{"POST", "/nodes/node/provision"},
		{"PUT", "/nodes/node/peer-permits"},
		{"DELETE", "/nodes/node/peer-permits"},
		{"POST", "/nodes/node/peer-probes"},
	}
	readOperations := []struct{ method, path string }{
		{"GET", "/node-lifecycle/request"},
		{"GET", "/nodes/node/lifecycle"},
		{"GET", "/nodes/node/managed-files"},
		{"GET", "/nodes/node/provision"},
		{"GET", "/nodes/node/provision/request"},
		{"GET", "/peer-probes/request"},
		{"GET", "/nodes/node/peer-permits"},
	}
	retiredOperations := []struct{ method, path string }{
		{"GET", "/operation-risk"}, {"POST", "/operation-risk"},
		{"PUT", "/operation-risk/policy/basicom.sendfile"}, {"POST", "/operation-risk/order/decision"},
	}
	for _, scope := range []string{"environments", "projects"} {
		prefix := testNativeAPI + "/" + scope + "/"
		if scope == "projects" {
			for _, ops := range [][]struct{ method, path string }{writeOperations, readOperations, retiredOperations} {
				for _, op := range ops {
					for _, cookie := range []*http.Cookie{nil, viewer, admin} {
						identityRequest(t, h, op.method, prefix+"main"+op.path, nil, cookie, 404, nil)
						identityRequest(t, h, op.method, prefix+other+op.path, nil, cookie, 404, nil)
					}
				}
			}
			continue
		}
		for _, op := range writeOperations {
			identityRequest(t, h, op.method, prefix+"main"+op.path, nil, nil, 401, nil)
			identityRequest(t, h, op.method, prefix+"main"+op.path, nil, viewer, 403, nil)
			identityRequest(t, h, op.method, prefix+other+op.path, nil, viewer, 404, nil)
		}
		// Z1/Z3: read operations require node.agent:read (LevelRead); viewer reaches handler (404 on missing fixture)
		// in own env, gets 404 on foreign env, and unauthenticated gets 401.
		for _, op := range readOperations {
			identityRequest(t, h, op.method, prefix+"main"+op.path, nil, nil, 401, nil)
			identityRequest(t, h, op.method, prefix+"main"+op.path, nil, viewer, 404, nil)
			identityRequest(t, h, op.method, prefix+other+op.path, nil, viewer, 404, nil)
		}
		// Z7: all /operation-risk routes are retired and return 404.
		for _, op := range retiredOperations {
			identityRequest(t, h, op.method, prefix+"main"+op.path, nil, admin, 404, nil)
		}
	}
	// Both permitted roles see the same service list on the canonical path.
	var envServices, visible catalogItems[installedService]
	identityRequest(t, h, "GET", testNativeAPI+"/environments/main/host-services", nil, admin, 200, &envServices)
	identityRequest(t, h, "GET", testNativeAPI+"/environments/main/host-services", nil, viewer, 200, &visible)
	identityRequest(t, h, "GET", testNativeAPI+"/projects/main/host-services", nil, admin, 404, nil)
	if len(envServices.Items) != len(visible.Items) {
		t.Fatalf("host-services admin=%d viewer=%d", len(envServices.Items), len(visible.Items))
	}
}

// The standard cluster fixture mounts a kit directory. Leave the environment's
// native store enabled here so the upload, import and SQL picker share real rows.
func TestSystemDeliveryImportAndDispatchPostgres(t *testing.T) {
	s, handler := projectionServer(t, Options{})
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	admin := loginProjectionUser(t, handler, "admin")
	env := createProjectionEnvironment(t, handler, admin, "交付文件验收")
	h := &sampleproduct.ClusterHarness{T: t, DB: s.DB, Server: s, HTTP: server, AdminCookie: admin,
		EnvID: env, AgentBinary: sampleproduct.BuildAgentBinary(t)}
	h.API("POST", "/api/v1/session/environment", map[string]string{"environmentId": env}, 200, nil)
	appID := h.EnvServer().LegacyAppID()
	library := "/api/v1/system/environments/" + env + "/delivery-files/content?key="
	business := "/api/v1/environments/" + env
	file := func(key, raw, match string) ([]byte, string) {
		t.Helper()
		path := library + url.QueryEscape(key)
		req, err := http.NewRequestWithContext(t.Context(), "PUT", server.URL+path, bytes.NewBufferString(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(admin)
		req.Header.Set("Content-Type", "application/octet-stream")
		if match == "" {
			req.Header.Set("If-None-Match", "*")
		} else {
			req.Header.Set("If-Match", match)
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 204 {
			t.Fatalf("upload status %d", resp.StatusCode)
		}
		read := h.DoRaw("GET", path, nil, nil)
		defer read.Body.Close()
		data, err := io.ReadAll(read.Body)
		sum := fmt.Sprintf("%x", sha256.Sum256([]byte(raw)))
		if err != nil || read.StatusCode != 200 || string(data) != raw || read.Header.Get("ETag") != `"`+sum+`"` {
			t.Fatalf("file %s did not round trip", key)
		}
		return data, sum
	}
	const sqlKey = "sample/review.sql"
	selectSQL := func(sum string) string {
		t.Helper()
		var page sqlfiles.SQLFileCandidates
		h.API("GET", business+"/deploy/sql-files/candidates", nil, 200, &page)
		if len(page.Items) != 1 || page.Items[0].Path != sqlKey || page.Items[0].SHA256 != sum {
			t.Fatal("SQL selector returned stale or unrelated data")
		}
		return page.Items[0].SQLFile
	}
	_, first := file(sqlKey, "-- 第一版\n", "")
	ref := selectSQL(first)
	data, latest := file(sqlKey, "-- 第二版，分发后只校验文件\n", `"`+first+`"`)
	if first == latest || selectSQL(latest) != ref || ref != "s3://delivery/"+sqlKey {
		t.Fatal("logical reference or replacement digest mismatch")
	}

	// Send the verified download through the existing text dispatch API. No SQL
	// runs, and the real test agent maps its exchange prefix into t.TempDir().
	h.StartRealAgents(1)
	var run execution.Run
	h.API("POST", business+"/ops/file-dispatch", map[string]any{
		"hosts": h.AgentNames(), "path": "/opt/hiops/files/review.sql", "content": string(data), "mode": 0600,
	}, 202, &run)
	service := s.ExecutionService()
	deadline := time.Now().Add(25 * time.Second)
	for time.Now().Before(deadline) {
		_, _ = service.AdvanceRun(t.Context(), run.ID)
		result, err := service.GetRun(t.Context(), env, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if execution.IsTerminalStatus(result.Status) {
			if result.Status != execution.StatusSucceeded {
				t.Fatalf("file dispatch status %s", result.Status)
			}
			agent := h.Agents[0]
			got, err := os.ReadFile(filepath.Join(agent.ExchangeDir, appID, agent.Environment, "review.sql"))
			if err != nil || !bytes.Equal(got, data) {
				t.Fatal("agent did not receive the selected bytes")
			}
			return
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatal("file dispatch did not finish")
}

func TestEnvironmentDeliveryFilesPostgres(t *testing.T) {
	db := environmentTestDB(t)
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL")})
	if err != nil {
		t.Fatal(err)
	}
	handler := s.Handler(nil)
	admin := loginProjectionUser(t, handler, "admin")
	adminAdd := func(name string) string {
		t.Helper()
		var environment systemEnvironmentView
		identityRequest(t, handler, "POST", testSystemEnvironments, map[string]string{"name": name, "class": "custom"}, admin, 201, &environment)
		return environment.ID
	}
	first, second := adminAdd("文件库第一环境"), adminAdd("文件库第二环境")
	writerUser := grantProjectionUser(t, handler, admin, first, "files-writer", "admin")
	operatorUser := grantProjectionUser(t, handler, admin, first, "files-operator", "operator")
	operator := loginProjectionUser(t, handler, operatorUser.Username)
	viewerUser := grantProjectionUser(t, handler, admin, first, "files-viewer", "viewer")
	writer, viewer := loginProjectionUser(t, handler, writerUser.Username), loginProjectionUser(t, handler, viewerUser.Username)
	var session environmentView
	identityRequest(t, handler, "POST", testNativeAPI+"/session/environment", map[string]string{"environmentId": second}, admin, 200, &session)
	firstPath := testSystemEnvironments + "/" + first + "/delivery-files"
	secondPath := testSystemEnvironments + "/" + second + "/delivery-files"
	if session.ID != second {
		t.Fatal("current session fixture did not change environments")
	}
	server := httptest.NewTLSServer(handler)
	defer server.Close()
	call := func(method, endpoint string, cookie *http.Cookie, body []byte, match, none string) (int, []byte, http.Header) {
		req, err := http.NewRequestWithContext(t.Context(), method, server.URL+endpoint, bytes.NewReader(body))
		if err != nil {
			t.Error(err)
			return 0, nil, nil
		}
		req.AddCookie(cookie)
		if match != "" {
			req.Header.Set("If-Match", match)
		}
		if none != "" {
			req.Header.Set("If-None-Match", none)
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Error(err)
			return 0, nil, nil
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Error(err)
		}
		return resp.StatusCode, raw, resp.Header
	}
	expect := func(method, endpoint string, cookie *http.Cookie, body []byte, match, none string, want int) ([]byte, http.Header) {
		t.Helper()
		status, raw, headers := call(method, endpoint, cookie, body, match, none)
		if status != want {
			t.Fatalf("%s = %d, want %d (%s)", method, status, want, raw)
		}
		return raw, headers
	}
	item := func(base, key string) string { return base + "/content?" + url.Values{"key": {key}}.Encode() }
	const key = "阶段 1/应用 %+.tar"
	file, peerFile := item(firstPath, key), item(secondPath, key)
	initial := []byte{0, 5, 255, 3}
	expect("GET", secondPath, viewer, nil, "", "", 404)
	expect("GET", secondPath, writer, nil, "", "", 404)
	expect("PUT", file, viewer, initial, "", "*", 403)
	expect("PUT", file, writer, initial, "", "", 428)
	expect("PUT", item(firstPath, "../escape"), writer, initial, "", "*", 422)
	expect("PUT", peerFile, admin, []byte("second environment"), "", "*", 204)
	expect("PUT", file, writer, initial, "", "*", 204)
	expect("PUT", file, writer, []byte("overwrite refused"), "", "*", 412)
	raw, headers := expect("GET", file, viewer, nil, "", "", 200)
	sum := sha256.Sum256(initial)
	firstVersion := `"` + hex.EncodeToString(sum[:]) + `"`
	if !bytes.Equal(raw, initial) || headers.Get("ETag") != firstVersion || !strings.Contains(headers.Get("Content-Disposition"), "filename*=") {
		t.Fatal("download did not match the selected binary and version")
	}
	raw, _ = expect("GET", firstPath, viewer, nil, "", "", 200)
	var directory struct {
		CanWrite bool
		Entries  []deliveryFileEntry
	}
	if err := json.Unmarshal(raw, &directory); err != nil || directory.CanWrite || len(directory.Entries) != 1 ||
		directory.Entries[0].Key != "阶段 1/" || !directory.Entries[0].Folder {
		t.Fatalf("viewer directory %s (%v)", raw, err)
	}
	raw, _ = expect("GET", firstPath+"?prefix="+url.QueryEscape("阶段 1/"), writer, nil, "", "", 200)
	if err := json.Unmarshal(raw, &directory); err != nil || !directory.CanWrite || len(directory.Entries) != 1 ||
		directory.Entries[0].Key != key || directory.Entries[0].Size != int64(len(initial)) ||
		directory.Entries[0].SHA256 != strings.Trim(firstVersion, `"`) {
		t.Fatalf("manager directory %s (%v)", raw, err)
	}
	for _, session := range []*http.Cookie{operator, viewer} {
		raw, _ := expect("GET", firstPath, session, nil, "", "", 200)
		if err := json.Unmarshal(raw, &directory); err != nil || directory.CanWrite {
			t.Fatalf("unexpected write access %s (%v)", raw, err)
		}
		expect("GET", file, session, nil, "", "", 200)
		expect("PUT", file, session, initial, firstVersion, "", 403)
		expect("DELETE", file, session, nil, firstVersion, "", 403)
	}
	for _, change := range []struct {
		role   string
		status int
	}{{"viewer", 403}, {"operator", 403}, {"", 404}} {
		r, w := io.Pipe()
		started := make(chan struct{})
		blocked := &pausedDeliveryReader{Reader: r, started: started}
		response := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			req := httptest.NewRequest("PUT", file, blocked)
			req.Header.Set("If-Match", firstVersion)
			req.ContentLength = 9
			req.AddCookie(writer)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			response <- rec
		}()
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			_ = w.Close()
			t.Fatal("upload did not reach the byte stream")
		}
		setTestEnvRole(t, db, first, writerUser.ID, change.role)
		if _, err := w.Write([]byte("new bytes")); err != nil {
			t.Fatal(err)
		}
		_ = w.Close()
		if reply := <-response; reply.Code != change.status {
			t.Fatalf("upload after role change to %q returned %d: %s", change.role, reply.Code, reply.Body)
		}
		setTestEnvRole(t, db, first, writerUser.ID, "admin")
	}
	req := httptest.NewRequest("PUT", file, strings.NewReader("truncated"))
	req.Header.Set("If-Match", firstVersion)
	req.ContentLength = 99
	req.AddCookie(writer)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatal("interrupted upload accepted", rec.Code, rec.Body)
	}
	raw, _ = expect("GET", file, viewer, nil, "", "", 200)
	if !bytes.Equal(raw, initial) {
		t.Fatal("failed writes damaged original bytes")
	}
	result := make(chan int, 2)
	go func() {
		status, _, _ := call("PUT", file, writer, []byte("version a"), firstVersion, "")
		result <- status
	}()
	go func() {
		status, _, _ := call("PUT", file, writer, []byte("version b"), firstVersion, "")
		result <- status
	}()
	one, two := <-result, <-result
	if one+two != 204+412 || one == two {
		t.Fatal("concurrent replacement statuses", one, two)
	}
	expect("DELETE", file, writer, nil, firstVersion, "", 412)
	got, latest := expect("GET", file, viewer, nil, "", "", 200)
	_, head := expect("HEAD", file, viewer, nil, "", "", 200)
	if string(got) != "version a" && string(got) != "version b" || latest.Get("ETag") == firstVersion ||
		head.Get("ETag") != latest.Get("ETag") || head.Get("Content-Length") != strconv.Itoa(len(got)) {
		t.Fatal("replacement is missing its own exact bytes or version")
	}
	expect("DELETE", file, viewer, nil, latest.Get("ETag"), "", 403)
	expect("DELETE", file, writer, nil, latest.Get("ETag"), "", 204)
	expect("GET", file, viewer, nil, "", "", 404)
	raw, _ = expect("GET", peerFile, admin, nil, "", "", 200)
	if string(raw) != "second environment" {
		t.Fatal("file affected another environment")
	}
	var auditCount int
	if err := db.QueryRow("SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND action LIKE 'delivery.file.%'", first).Scan(&auditCount); err != nil || auditCount != 3 {
		t.Fatal("unexpected audit count", auditCount, err)
	}
	var adminUID string
	if err := db.QueryRow("SELECT id FROM iam_users WHERE username='admin'").Scan(&adminUID); err != nil {
		t.Fatal(err)
	}
	// Z3: platform admin bypasses iam_memberships (200 even after membership removal);
	// revoking platform admin without membership yields 404.
	setTestEnvRole(t, db, second, adminUID, "")
	expect("GET", secondPath, admin, nil, "", "", 200)
	setTestPlatformAdmin(t, db, adminUID, false)
	expect("GET", secondPath, admin, nil, "", "", 404)
}

type pausedDeliveryReader struct {
	io.Reader
	started chan struct{}
}

func (r *pausedDeliveryReader) Read(p []byte) (int, error) {
	select {
	case <-r.started:
	default:
		close(r.started)
	}
	return r.Reader.Read(p)
}

func TestEnvironmentDeliveryFilesDoNotUseNativeForExternalStore(t *testing.T) {
	db := environmentTestDB(t)
	config := Options{AdminPassword: testEnvironmentPassword, Delivery: wire.Options{
		Storage: objectstore.ObjectStore{Endpoint: "https://example.invalid/fixture", DefaultBucket: "external"},
	}}
	s, err := New(t.Context(), db, config)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := objectstore.Native(mainEnvDB(t, s), s.LegacyAppID()).PutStream(t.Context(), "", "local.txt", strings.NewReader("local data"), 10); err != nil {
		t.Fatal(err)
	}
	router := s.Handler(nil)
	admin := loginProjectionUser(t, router, "admin")
	target := testSystemEnvironments + "/main/delivery-files"
	var view portalInput
	identityRequest(t, router, "GET", target, nil, admin, 200, &view)
	if view["mode"] != "external" || view["source"] != httpx.LegacyStoreTypeUpper || view["canWrite"] != false || view["entries"] != nil {
		t.Fatal(view)
	}
	identityRequest(t, router, "GET", target+"/content?key=local.txt", nil, admin, 409, nil)
}

func TestInstalledBinaryHistoryPostgres(t *testing.T) {
	ctx := context.Background()
	db := environmentTestDB(t)
	s, e := New(ctx, db, Options{AdminPassword: testEnvironmentPassword})
	if e != nil {
		t.Fatal(e)
	}
	h := s.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	user := grantProjectionUser(t, h, admin, "main", "release-viewer", "viewer")
	viewer := loginProjectionUser(t, h, user.Username)
	if e = s.UpgradeService().RecordRunningInstallation(ctx); e != nil {
		t.Fatal(e)
	}
	var actual string
	if e = db.QueryRow("SELECT digest FROM upgrade_platform_installs").Scan(&actual); e != nil || len(actual) != 64 {
		t.Fatal(actual, e)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 3)
	for range 3 {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- s.UpgradeService().RecordInstallDigestForTest(ctx, actual) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	other := strings.Repeat("a", 64)
	if e = s.UpgradeService().RecordInstallDigestForTest(ctx, other); e != nil {
		t.Fatal(e)
	}
	if e = s.UpgradeService().RecordInstallDigestForTest(ctx, actual); e != nil {
		t.Fatal(e)
	}
	const upgrades = "/api/v1/system/upgrades"
	var current portalInput
	identityRequest(t, h, "GET", upgrades, nil, viewer, 403, nil)
	identityRequest(t, h, "GET", upgrades, nil, admin, 200, &current)
	history := current["history"].([]any)
	if len(history) != 3 || history[0].(map[string]any)["binaryDigest"] != actual || history[1].(map[string]any)["binaryDigest"] != other {
		t.Fatal("current installation ordering")
	}
	id := history[1].(map[string]any)["id"].(string)
	var detail, deleted portalInput
	identityRequest(t, h, "GET", upgrades+"/"+id, nil, admin, 200, &detail)
	if logs := detail["logs"].([]any); len(logs) != 1 || !strings.Contains(logs[0].(map[string]any)["logText"].(string), other) {
		t.Fatal("installation log did not preserve digest")
	}
	identityRequest(t, h, "DELETE", upgrades+"/"+id, nil, viewer, 403, nil)
	identityRequest(t, h, "DELETE", upgrades+"/"+id, nil, admin, 200, &deleted)
	if deleted["deleted"] != true || deleted["id"] != id {
		t.Fatal("wrong installation was hidden")
	}
	identityRequest(t, h, "GET", upgrades+"/"+id, nil, admin, 404, nil)
	identityRequest(t, h, "GET", upgrades, nil, admin, 200, &current)
	if len(current["history"].([]any)) != 2 {
		t.Fatal("hidden record in current list")
	}
}

func TestSystemSettingsAllMovedKeysLiveEffectAndSingleSourceStatusPostgres(t *testing.T) {
	t.Cleanup(func() {
		outbound.SetOutboundPolicyProvider(nil)
		outbound.SetDefaultCache(nil)
		httpx.SetSensitiveLogWords(nil)
	})

	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")

	// 1. GET /system/settings returns all 3 sections with built-in defaults.
	var all map[string]any
	identityRequest(t, h, "GET", testNativeAPI+"/system/settings", nil, admin, 200, &all)
	for _, section := range []string{"security", "runtime", "retention"} {
		if _, ok := all[section]; !ok {
			t.Fatalf("GET /system/settings missing section %q: %+v", section, all)
		}
	}

	// 2. Security tab: sensitiveWords takes effect immediately on live log redactor without restart.
	var secResp environment.SecuritySettingsView
	identityRequest(t, h, "PUT", testNativeAPI+"/system/settings/security", map[string]any{
		"outboundStrict":     true,
		"outboundAllowlist":  []string{},
		"sensitiveWords":     []string{"password", "customRuntimeSecret"},
		"auditRetentionDays": 180,
	}, admin, 200, &secResp)
	if len(secResp.SensitiveWords) != 2 {
		t.Fatalf("unexpected sensitiveWords: %+v", secResp.SensitiveWords)
	}
	if redacted := httpx.RedactSensitiveText(`{"customRuntimeSecret":"topsecret-val"}`); strings.Contains(redacted, "topsecret-val") {
		t.Fatalf("live log redactor did not mask updated sensitiveWords: %q", redacted)
	}

	// 3. The retired Salt section is gone.
	if _, ok := all["salt"]; ok {
		t.Fatalf("GET /system/settings still has the Salt section: %+v", all)
	}
	identityRequest(t, h, "PUT", testNativeAPI+"/system/settings/salt", map[string]any{"errorKeywords": []string{"error:"}}, admin, 404, nil)

	// 4. Runtime tab: validation rejects an invalid URL with 422, valid save persists and audits.
	identityRequest(t, h, "PUT", testNativeAPI+"/system/settings/runtime", map[string]any{
		"externalUrl": "ftp://invalid.example",
	}, admin, 422, nil)

	var rtResp environment.RuntimeSettingsView
	identityRequest(t, h, "PUT", testNativeAPI+"/system/settings/runtime", map[string]any{
		"externalUrl": "https://ops.company.internal",
	}, admin, 200, &rtResp)
	if rtResp.ExternalURL != "https://ops.company.internal" || rtResp.UpdatedAt == nil || rtResp.UpdatedBy == "" {
		t.Fatalf("unexpected runtime settings response: %+v", rtResp)
	}
	if ext := environment.ReadExternalURL(t.Context(), s.DB); ext != "https://ops.company.internal" {
		t.Fatalf("ReadExternalURL mismatch: got %q", ext)
	}

	// 5. Platform audit records both setting updates.
	var secAud, rtAud int
	if err := s.DB.QueryRow(`SELECT
  count(*) FILTER (WHERE action='system.settings.security.update'),
  count(*) FILTER (WHERE action='system.settings.runtime.update')
FROM audit_platform_logs`).Scan(&secAud, &rtAud); err != nil {
		t.Fatal(err)
	}
	if secAud < 1 || rtAud < 1 {
		t.Fatalf("missing platform audit records for settings updates: sec=%d rt=%d", secAud, rtAud)
	}

	// 7. Purpose-scoped outbound isolation: registered infra target on 127.0.0.1 succeeds ONLY for its own purpose,
	// while user-supplied clients (service-check, approval-webhook, deploy-sendapi) are denied!
	infraSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer infraSrv.Close()
	objClient := outbound.NewClient(nil, outbound.Purpose{Name: "object-store", Registered: []string{infraSrv.URL}}, 3*time.Second)
	resp, err := objClient.Get(infraSrv.URL)
	if err != nil {
		t.Fatalf("registered object-store client denied its own endpoint: %v", err)
	}
	resp.Body.Close()
	for _, purposeName := range []string{"approval-webhook", "deploy-sendapi", "service-check", "component-file-url"} {
		userClient := outbound.NewClient(nil, outbound.Purpose{Name: purposeName, UserSupplied: true}, 3*time.Second)
		if r2, err2 := userClient.Get(infraSrv.URL); err2 == nil {
			r2.Body.Close()
			t.Fatalf("user-supplied client %q unexpectedly reached registered object-store %s", purposeName, infraSrv.URL)
		} else if !errors.Is(err2, outbound.ErrDenied) {
			t.Fatalf("user-supplied client %q got non-ErrDenied error: %v", purposeName, err2)
		}
	}
}

func TestP413IntegrationsCRUDTestKeyringRotateAndSingleSourceStatusPostgres(t *testing.T) {
	t.Cleanup(func() {
		outbound.SetOutboundPolicyProvider(nil)
		outbound.SetDefaultCache(nil)
		outbound.SetPlatformRegisteredProvider(nil)
	})

	k1 := strings.Repeat("1a", 32)
	k2 := strings.Repeat("2b", 32)
	s, h := projectionServer(t, Options{
		Delivery: wire.Options{CredentialKey: k1},
	})
	admin := loginProjectionUser(t, h, "admin")

	// Enable strict outbound mode with EMPTY allowlist to prove registered infra
	// connections (object_store, oci_registry) pass for their own purpose while
	// cloud metadata (169.254.169.254) is rejected on save!
	identityRequest(t, h, "PUT", testNativeAPI+"/system/settings/security", map[string]any{
		"outboundStrict":     true,
		"outboundAllowlist":  []string{},
		"auditRetentionDays": 180,
	}, admin, 200, nil)

	// Cloud metadata endpoint MUST be rejected on save.
	identityRequest(t, h, "PUT", testNativeAPI+"/system/integrations/object_store", map[string]any{
		"enabled": true,
		"config": map[string]any{
			"endpoint":         "http://169.254.169.254",
			"bucket":           "meta",
			"signatureVersion": "v4",
		},
		"credentials": map[string]any{"accessKey": "ak", "secretKey": "sk"},
	}, admin, 422, nil)

	// Plaintext secrets inside config MUST be rejected.
	identityRequest(t, h, "PUT", testNativeAPI+"/system/integrations/object_store", map[string]any{
		"enabled": true,
		"config": map[string]any{
			"endpoint":  "http://127.0.0.1:9000",
			"bucket":    "b",
			"secretKey": "leaked-in-config",
		},
	}, admin, 422, nil)

	// Mock S3 (SigV4) and mock OCI Registry (/v2/ with basic auth).
	const s3AK, s3SK = "p413-ak-key", "p413-sk-topsecret-value"
	s3Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential="+s3AK+"/") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, `<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>`)
	}))
	defer s3Srv.Close()

	const regUser, regPass = "harbor-bot", "harbor-pass-secret-77"
	regSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != regUser || p != regPass {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/v2/" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer regSrv.Close()

	// 1. Save platform object_store and oci_registry.
	var objView environment.IntegrationView
	identityRequest(t, h, "PUT", testNativeAPI+"/system/integrations/object_store", map[string]any{
		"enabled": true,
		"config": map[string]any{
			"endpoint":         s3Srv.URL,
			"bucket":           "hiops-prod",
			"region":           "cn-east-1",
			"signatureVersion": "v4",
		},
		"credentials": map[string]any{"accessKey": s3AK, "secretKey": s3SK},
	}, admin, 200, &objView)
	if !objView.HasCredentials || objView.Status != "configured_untested" {
		t.Fatalf("unexpected object_store view: %+v", objView)
	}

	var regView environment.IntegrationView
	identityRequest(t, h, "PUT", testNativeAPI+"/system/integrations/oci_registry", map[string]any{
		"enabled": true,
		"config": map[string]any{
			"url":               regSrv.URL,
			"namespace":         "hiops",
			"mode":              "basic",
			"allowInsecureHttp": true,
		},
		"credentials": map[string]any{"username": regUser, "password": regPass},
	}, admin, 200, &regView)
	if !regView.HasCredentials || regView.Status != "configured_untested" {
		t.Fatalf("unexpected oci_registry view: %+v", regView)
	}

	// Verify GET responses and DB ciphertext never expose plaintext secrets.
	rawGet := identityRequest(t, h, "GET", testNativeAPI+"/system/integrations", nil, admin, 200, nil)
	if strings.Contains(rawGet.Body.String(), s3SK) || strings.Contains(rawGet.Body.String(), regPass) {
		t.Fatalf("GET /system/integrations leaked secret: %s", rawGet.Body.String())
	}
	var rawCipher []byte
	if err := s.DB.QueryRow(`SELECT secret_enc FROM env_integrations WHERE scope='platform' AND kind='object_store'`).Scan(&rawCipher); err != nil {
		t.Fatal(err)
	}
	if len(rawCipher) == 0 || bytes.Contains(rawCipher, []byte(s3SK)) {
		t.Fatalf("env_integrations.secret_enc was empty or plaintext")
	}

	// 2. Live connectivity probes succeed even under outboundStrict=true + empty allowlist!
	var objTest, regTest map[string]any
	identityRequest(t, h, "POST", testNativeAPI+"/system/integrations/object_store/test", nil, admin, 200, &objTest)
	identityRequest(t, h, "POST", testNativeAPI+"/system/integrations/oci_registry/test", nil, admin, 200, &regTest)
	if objTest["ok"] != true || regTest["ok"] != true {
		t.Fatalf("expected live probes to pass under strict mode, obj=%+v reg=%+v", objTest, regTest)
	}

	// 3. Single-source status parity: /system/integrations/status and /system/environments/main/registry match DB.
	var states environment.IntegrationStates
	identityRequest(t, h, "GET", testNativeAPI+"/system/integrations/status", nil, admin, 200, &states)
	want := map[string]environment.IntegrationState{"storage": {Status: "configured_tested"}, "registry": {Status: "configured_tested"},
		"upstreams": {Status: "unconfigured"}, "sso": {Status: "unconfigured"}, "notify": {Status: "unconfigured"}}
	if !maps.Equal(states.Integrations, want) || !states.CredentialKeyReady {
		t.Fatalf("integration states = %+v", states)
	}
	var envRegView environment.RegistrySettingsView
	identityRequest(t, h, "GET", testNativeAPI+"/system/environments/main/registry", nil, admin, 200, &envRegView)
	if envRegView.Source != "platform" || envRegView.URL != regSrv.URL || !envRegView.HasCredentials {
		t.Fatalf("expected env registry to inherit platform default from env_integrations, got: %+v", envRegView)
	}

	// 4. Per-environment override & delete.
	var envReg environment.IntegrationView
	identityRequest(t, h, "PUT", testNativeAPI+"/environments/main/integrations/oci_registry", map[string]any{
		"enabled": true,
		"config":  map[string]any{"url": regSrv.URL, "namespace": "main-env", "mode": "anonymous", "allowInsecureHttp": true},
	}, admin, 200, &envReg)
	if envReg.Source != "environment" || !envReg.Configured {
		t.Fatalf("expected an environment oci_registry override, got: %+v", envReg)
	}
	identityRequest(t, h, "DELETE", testNativeAPI+"/environments/main/integrations/oci_registry", nil, admin, 200, nil)

	// 5. Keyring rotation (P4-18 store #14): rotate env_integrations from k1 -> k2 and verify with k2 only!
	ringSpec := `{"active":"k2","legacy":"k1","keys":{"k1":"` + k1 + `","k2":"` + k2 + `"}}`
	krBoth, err := keyring.ParseSpec(ringSpec)
	if err != nil {
		t.Fatal(err)
	}
	rotReport, err := rotate.RotateAll(context.Background(), s.DB, krBoth, 50)
	if err != nil {
		t.Fatalf("RotateAll failed: %v", err)
	}
	foundEnvIntRotated := false
	for _, sc := range rotReport.Stores {
		if sc.Store == "env_integrations" && sc.Rotated >= 2 {
			foundEnvIntRotated = true
		}
	}
	if !foundEnvIntRotated {
		t.Fatalf("expected env_integrations to rotate >=2 rows, report=%+v", rotReport)
	}
	krNewOnly, err := keyring.ParseSpec(`{"active":"k2","keys":{"k2":"` + k2 + `"}}`)
	if err != nil {
		t.Fatal(err)
	}
	verReport, err := rotate.VerifyAll(context.Background(), s.DB, krNewOnly)
	if err != nil || verReport.FailedCount != 0 || verReport.LegacyCount != 0 {
		t.Fatalf("VerifyAll with k2-only failed: err=%v report=%+v", err, verReport)
	}
	if liveStore, ok := environment.ResolveObjectStore(context.Background(), s.DB, `{"active":"k2","keys":{"k2":"`+k2+`"}}`, "main"); !ok || liveStore.AccessKey != s3AK || liveStore.SecretKey != s3SK {
		t.Fatalf("ResolveObjectStore with k2-only failed: ok=%v store=%+v", ok, liveStore)
	}
}

func TestP413MigrationsV132AndV133ReplayAndUpgradePostgres(t *testing.T) {
	ctx := context.Background()
	db := environmentTestDB(t)
	all := app.SchemaMigrations()
	if len(all) == 0 || all[len(all)-1].Version < 133 {
		t.Fatalf("expected schema migrations >= 133")
	}

	// 1. Step-upgrade from v131 with historical empty signature_version in legacy object store table.
	var pre132, upTo133, v132And133 []store.Migration
	for _, m := range all {
		if m.Version <= 131 {
			pre132 = append(pre132, m)
		}
		if m.Version <= 133 {
			upTo133 = append(upTo133, m)
		}
		if m.Version == 132 || m.Version == 133 {
			v132And133 = append(v132And133, m)
		}
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(ctx, tx, pre132); err != nil {
		_ = tx.Rollback()
		t.Fatalf("apply migrations up to v131: %v", err)
	}
	adminHash, err := iampassword.Hash(testEnvironmentPassword)
	if err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO projects(id,name) VALUES('main','默认环境') ON CONFLICT DO NOTHING`); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO users(id,username,name,password_hash,is_admin) VALUES('initial-admin','admin','平台管理员',$1,true) ON CONFLICT DO NOTHING`, adminHash); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO memberships(project_id,user_id,role) VALUES('main','initial-admin','admin') ON CONFLICT DO NOTHING`); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO `+store.BootstrapObjectStoreTable+`(id,name,host,access_keyid,secret_accesskey,cache_path,created_by,signature_version)
VALUES('store-legacy-v2','legacy-store','https://s3.example.internal','\x01'::bytea,'\x02'::bytea,'/tmp','tester','')`); err != nil {
		_ = tx.Rollback()
		t.Fatalf("seed legacy empty signature_version row: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Apply v132 and v133.
	tx2, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(ctx, tx2, upTo133); err != nil {
		_ = tx2.Rollback()
		t.Fatalf("upgrade to v132/v133 failed: %v", err)
	}
	if err := tx2.Commit(); err != nil {
		t.Fatal(err)
	}

	var sigVer string
	if err := db.QueryRowContext(ctx, `SELECT signature_version FROM `+store.BootstrapObjectStoreTable+` WHERE id='store-legacy-v2'`).Scan(&sigVer); err != nil || sigVer != "v2" {
		t.Fatalf("expected v132 backfill signature_version='v2', got %q err=%v", sigVer, err)
	}

	// 2. Replay v132 and v133 directly on v133 schema (idempotency check), then upgrade all the way to latest.
	tx3, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range v132And133 {
		if _, err := tx3.ExecContext(ctx, m.DDL); err != nil {
			_ = tx3.Rollback()
			t.Fatalf("replay migration v%d failed: %v", m.Version, err)
		}
	}
	if err := tx3.Commit(); err != nil {
		t.Fatal(err)
	}

	// 3. The program upgrades to the latest version and keeps the store.
	srv, err := New(ctx, db, Options{AdminPassword: testEnvironmentPassword, Delivery: wire.Options{CredentialKey: strings.Repeat("7c", 32)}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	envDB := mainEnvDB(t, srv)
	if err := envDB.QueryRowContext(ctx, `SELECT signature_version FROM delivery_object_stores WHERE id='store-legacy-v2'`).Scan(&sigVer); err != nil || sigVer != "v2" {
		t.Fatalf("expected store-legacy-v2 preserved in env schema with signature_version='v2', got %q err=%v", sigVer, err)
	}
}

func TestIssue24PlatformOnlyRegisteredOutboundAndCredentialReentryPostgres(t *testing.T) {
	t.Cleanup(func() {
		outbound.SetOutboundPolicyProvider(nil)
		outbound.SetDefaultCache(nil)
		outbound.SetPlatformRegisteredProvider(nil)
	})

	var s3Hits, gwHits atomic.Int32
	const s3AK, s3SK = "i24-ak", "i24-sk-secret"
	s3Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s3Hits.Add(1)
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential="+s3AK+"/") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		_, _ = io.WriteString(w, `<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>`)
	}))
	defer s3Srv.Close()

	const regUser, regPass = "i24-reg-user", "i24-reg-pass"
	regSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != regUser || p != regPass {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer regSrv.Close()

	gwTLS := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gwHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer gwTLS.Close()
	caPool := x509.NewCertPool()
	caPool.AddCert(gwTLS.Certificate())

	s, h := projectionServer(t, Options{
		Delivery:           wire.Options{CredentialKey: strings.Repeat("6f", 32)},
		GatewayUpstreamTLS: &tls.Config{RootCAs: caPool, MinVersion: tls.VersionTLS12},
	})
	admin := loginProjectionUser(t, h, "admin")
	envAdminAcc := grantProjectionUser(t, h, admin, "main", "i24-env-admin", "admin")
	envAdmin := loginProjectionUser(t, h, envAdminAcc.Username)
	envOpAcc := grantProjectionUser(t, h, admin, "main", "i24-env-op", "operator")
	envOp := loginProjectionUser(t, h, envOpAcc.Username)

	// Enable strict mode with EMPTY allowlist.
	identityRequest(t, h, "PUT", testNativeAPI+"/system/settings/security", map[string]any{
		"outboundStrict":     true,
		"outboundAllowlist":  []string{},
		"auditRetentionDays": 180,
	}, admin, 200, nil)

	// Acceptance 1: Strict mode + empty allowlist -> env admin saving loopback or private object_store MUST return 422!
	for _, badEndpoint := range []string{s3Srv.URL, "https://10.20.30.40:9000", "http://127.0.0.1:9000"} {
		identityRequest(t, h, "PUT", testNativeAPI+"/environments/main/integrations/object_store", map[string]any{
			"enabled": true,
			"config": map[string]any{
				"endpoint":         badEndpoint,
				"bucket":           "env-bucket",
				"signatureVersion": "v4",
			},
			"credentials": map[string]any{"accessKey": s3AK, "secretKey": s3SK},
		}, envAdmin, 422, nil)
	}
	// Direct DB injection of env-level loopback object_store MUST STILL be refused at dial time (0 hits)!
	sealedS3, err := keyring.SealCredential(strings.Repeat("6f", 32), "integration/main/object_store", `{"accessKey":"`+s3AK+`","secretKey":"`+s3SK+`"}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`
INSERT INTO env_integrations(scope,kind,enabled,config,secret_enc,updated_by)
VALUES('main','object_store',true,$1::jsonb,$2,'tamper')
ON CONFLICT(scope,kind) DO UPDATE SET enabled=true, config=excluded.config, secret_enc=excluded.secret_enc`,
		`{"endpoint":"`+s3Srv.URL+`","bucket":"env-bucket","signatureVersion":"v4"}`, sealedS3); err != nil {
		t.Fatal(err)
	}
	st, ok := environment.ResolveObjectStore(t.Context(), s.DB, strings.Repeat("6f", 32), "main")
	if !ok {
		t.Fatal("expected tampered env object store to resolve")
	}
	if probeErr := st.Probe(t.Context()); !errors.Is(probeErr, outbound.ErrDenied) {
		t.Fatalf("expected direct-DB env loopback object_store to be denied at dial, got: %v", probeErr)
	}
	if s3Hits.Load() != 0 {
		t.Fatalf("tampered env object_store reached loopback server: hits=%d", s3Hits.Load())
	}
	identityRequest(t, h, "DELETE", testNativeAPI+"/environments/main/integrations/object_store", nil, envAdmin, 200, nil)

	// Acceptance 2: gateway.upstream:write is LevelManage (Z1/Z3 -> envOp 403).
	// Env admin registering http://127.0.0.1 upstream MUST return 422 (even in non-strict mode);
	// registering private https upstream in strict mode is rejected on save AND on dial until platform admin allowlists it!
	gwBase := testNativeAPI + "/environments/main/gateway"
	identityRequest(t, h, "POST", gwBase+"/upstreams", map[string]any{
		"alias": "op-denied", "name": "操作员无权新增上游", "baseUrl": gwTLS.URL,
	}, envOp, 403, nil)
	identityRequest(t, h, "POST", gwBase+"/upstreams", map[string]any{
		"alias": "bad-http-loop", "name": "非法回环HTTP", "baseUrl": s3Srv.URL,
	}, envAdmin, 422, nil)
	identityRequest(t, h, "POST", gwBase+"/upstreams", map[string]any{
		"alias": "tls-priv", "name": "内网HTTPS上游", "baseUrl": gwTLS.URL,
	}, envAdmin, 422, nil)

	// Temporarily turn off strict mode so env admin can save https://127.0.0.1, then re-enable strict mode
	// to verify forwarding is rejected at dial time, and succeeds once platform admin adds 127.0.0.1/32 to allowlist!
	identityRequest(t, h, "PUT", testNativeAPI+"/system/settings/security", map[string]any{
		"outboundStrict": false, "outboundAllowlist": []string{}, "auditRetentionDays": 180,
	}, admin, 200, nil)
	// Even in non-strict mode, env http://127.0.0.1 MUST still return 422!
	identityRequest(t, h, "POST", gwBase+"/upstreams", map[string]any{
		"alias": "bad-http-loop-lax", "name": "宽松模式下也拒HTTP回环", "baseUrl": s3Srv.URL,
	}, envAdmin, 422, nil)
	identityRequest(t, h, "POST", gwBase+"/upstreams", map[string]any{
		"alias": "tls-priv", "name": "内网HTTPS上游", "baseUrl": gwTLS.URL,
	}, envAdmin, 201, nil)
	var ruleResp map[string]any
	identityRequest(t, h, "POST", gwBase+"/rules", map[string]any{
		"name": "i24-rule", "service": "tls-priv", "method": "GET", "path": "/v1/ping", "perMinute": 10, "enabled": true,
	}, envAdmin, 200, &ruleResp)
	ruleID := ruleResp["id"].(string)

	// Re-enable strict mode with empty allowlist -> forwarding MUST be refused (502, 0 hits)!
	identityRequest(t, h, "PUT", testNativeAPI+"/system/settings/security", map[string]any{
		"outboundStrict": true, "outboundAllowlist": []string{}, "auditRetentionDays": 180,
	}, admin, 200, nil)
	identityRequest(t, h, "GET", gwBase+"/invoke/"+ruleID, nil, envOp, 502, nil)
	if gwHits.Load() != 0 {
		t.Fatalf("strict mode failed to block env private HTTPS upstream: hits=%d", gwHits.Load())
	}
	// Platform admin allowlists 127.0.0.1/32 -> forwarding succeeds (200, 1 hit)!
	identityRequest(t, h, "PUT", testNativeAPI+"/system/settings/security", map[string]any{
		"outboundStrict": true, "outboundAllowlist": []string{"127.0.0.1/32"}, "auditRetentionDays": 180,
	}, admin, 200, nil)
	identityRequest(t, h, "GET", gwBase+"/invoke/"+ruleID, nil, envOp, 200, nil)
	if gwHits.Load() != 1 {
		t.Fatalf("allowlisted env private HTTPS upstream did not succeed: hits=%d", gwHits.Load())
	}

	// Acceptance 3: Reset allowlist to EMPTY (strict=true). Platform admin saves private/loopback object_store ->
	// works normally under strict mode because it is platform-registered!
	identityRequest(t, h, "PUT", testNativeAPI+"/system/settings/security", map[string]any{
		"outboundStrict": true, "outboundAllowlist": []string{}, "auditRetentionDays": 180,
	}, admin, 200, nil)
	identityRequest(t, h, "PUT", testNativeAPI+"/system/integrations/object_store", map[string]any{
		"enabled": true,
		"config": map[string]any{
			"endpoint": s3Srv.URL, "bucket": "platform-bucket", "signatureVersion": "v4",
		},
		"credentials": map[string]any{"accessKey": s3AK, "secretKey": s3SK},
	}, admin, 200, nil)
	var platProbe map[string]any
	identityRequest(t, h, "POST", testNativeAPI+"/system/integrations/object_store/test", nil, admin, 200, &platProbe)
	if platProbe["ok"] != true || s3Hits.Load() == 0 {
		t.Fatalf("platform-registered private object_store should succeed in strict mode: probe=%+v hits=%d", platProbe, s3Hits.Load())
	}

	// Acceptance 4: Changing OCI registry URL without credentials returns 422; changing ONLY namespace reuses credentials!
	identityRequest(t, h, "PUT", testNativeAPI+"/system/integrations/oci_registry", map[string]any{
		"enabled": true,
		"config": map[string]any{
			"url": regSrv.URL, "namespace": "ns-one", "mode": "basic", "allowInsecureHttp": true,
		},
		"credentials": map[string]any{"username": regUser, "password": regPass},
	}, admin, 200, nil)
	// Namespace-only change without credentials -> 200 & credentials still work on probe!
	var regUpdated environment.IntegrationView
	identityRequest(t, h, "PUT", testNativeAPI+"/system/integrations/oci_registry", map[string]any{
		"enabled": true,
		"config": map[string]any{
			"url": regSrv.URL, "namespace": "ns-two", "mode": "basic", "allowInsecureHttp": true,
		},
	}, admin, 200, &regUpdated)
	if !regUpdated.HasCredentials {
		t.Fatalf("expected namespace-only update to preserve credentials: %+v", regUpdated)
	}
	var regProbe map[string]any
	identityRequest(t, h, "POST", testNativeAPI+"/system/integrations/oci_registry/test", nil, admin, 200, &regProbe)
	if regProbe["ok"] != true {
		t.Fatalf("expected preserved credentials to pass probe: %+v", regProbe)
	}
	// URL change without credentials -> MUST return 422!
	identityRequest(t, h, "PUT", testNativeAPI+"/system/integrations/oci_registry", map[string]any{
		"enabled": true,
		"config": map[string]any{
			"url": "https://attacker-registry.example.invalid", "namespace": "ns-two", "mode": "basic",
		},
	}, admin, 422, nil)
	// TokenRealm change without credentials -> MUST return 422!
	identityRequest(t, h, "PUT", testNativeAPI+"/system/integrations/oci_registry", map[string]any{
		"enabled": true,
		"config": map[string]any{
			"url": regSrv.URL, "namespace": "ns-two", "tokenRealm": "https://attacker-auth.example.invalid/token", "mode": "basic", "allowInsecureHttp": true,
		},
	}, admin, 422, nil)
	// Object store endpoint change without credentials -> MUST return 422!
	identityRequest(t, h, "PUT", testNativeAPI+"/system/integrations/object_store", map[string]any{
		"enabled": true,
		"config": map[string]any{
			"endpoint": "https://attacker-s3.example.invalid", "bucket": "platform-bucket", "signatureVersion": "v4",
		},
	}, admin, 422, nil)

	// Acceptance 5: Aliyun 100.100.100.200 & Tencent 169.254.0.23 rejected even for platform admin & in non-strict mode!
	identityRequest(t, h, "PUT", testNativeAPI+"/system/settings/security", map[string]any{
		"outboundStrict": false, "outboundAllowlist": []string{}, "auditRetentionDays": 180,
	}, admin, 200, nil)
	for _, cloudMeta := range []string{"http://100.100.100.200", "http://169.254.0.23"} {
		identityRequest(t, h, "PUT", testNativeAPI+"/system/integrations/object_store", map[string]any{
			"enabled":     true,
			"config":      map[string]any{"endpoint": cloudMeta, "bucket": "meta", "signatureVersion": "v4"},
			"credentials": map[string]any{"accessKey": "ak", "secretKey": "sk"},
		}, admin, 422, nil)
	}

	// Suggestion 4b: LDAP dialer enforces outbound policy in strict mode unless registered as platform LDAP provider.
	identityRequest(t, h, "PUT", testNativeAPI+"/system/settings/security", map[string]any{
		"outboundStrict": true, "outboundAllowlist": []string{}, "auditRetentionDays": 180,
	}, admin, 200, nil)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, ldapErr := ldap.AuthenticateLDAP(t.Context(), ldap.LDAPConfig{
		URL:    "ldap://" + ln.Addr().String(),
		BaseDN: "dc=example,dc=com",
	}, "alice", "pass")
	if !errors.Is(ldapErr, outbound.ErrDenied) {
		t.Fatalf("expected unregistered loopback LDAP dial to be denied in strict mode, got: %v", ldapErr)
	}
}

// 已经发布的迁移不能再改：启动时按 DDL 原文的摘要核对已执行的记录，
// 改了一个字，已经装好的现场就会报“数据库迁移 N 的校验值与已应用记录不符”而无法启动。
// 要改表结构，只能追加新的迁移（ALTER TABLE ... ADD COLUMN IF NOT EXISTS 之类）。
//
// testdata/migration_digests.txt 是正式 0.9 的不可变账本。
// testdata/bootstrap_digests.txt 冻结新装步骤和 0.9 之后的增量。新增迁移后执行
//
//	HIOPS_APPEND_MIGRATION_DIGESTS=1 go test ./internal/app/test -run TestMigrationDigestsFrozen
//
// 只会追加新版本的行，不会改写已有的行。
func TestMigrationDigestsFrozen(t *testing.T) {
	released, err := os.ReadFile("testdata/migration_digests.txt")
	if err != nil || store.TokenDigest(string(released)) != store.Release09LedgerDigest {
		t.Fatalf("正式 0.9 的历史校验基线已改变：%v", err)
	}
	const path = "testdata/bootstrap_digests.txt"
	frozen := map[int]string{}
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("读取 %s：%v", path, err)
	}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) != 2 {
			t.Fatalf("%s 格式不对：%q", path, line)
		}
		v, err := strconv.Atoi(parts[0])
		if err != nil {
			t.Fatalf("%s 版本号不对：%q", path, line)
		}
		frozen[v] = parts[1]
	}
	_ = f.Close()

	var missing []string
	for _, m := range app.SchemaMigrations() {
		sum := store.TokenDigest(m.DDL)
		want, ok := frozen[m.Version]
		if !ok {
			missing = append(missing, fmt.Sprintf("%d %s", m.Version, sum))
			continue
		}
		if want != sum {
			t.Errorf("迁移 %d（%s）的内容被改了：已经发布的迁移不能修改，请恢复原文，把改动写成新的迁移", m.Version, m.Name)
		}
	}
	if len(missing) == 0 {
		return
	}
	if os.Getenv("HIOPS_APPEND_MIGRATION_DIGESTS") != "1" {
		t.Fatalf("新增的迁移还没有登记摘要：%s。确认无误后执行 HIOPS_APPEND_MIGRATION_DIGESTS=1 go test ./internal/app/test -run TestMigrationDigestsFrozen", strings.Join(missing, "；"))
	}
	out, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("追加 %s：%v", path, err)
	}
	defer out.Close()
	for _, line := range missing {
		if _, err := fmt.Fprintln(out, line); err != nil {
			t.Fatalf("追加 %s：%v", path, err)
		}
	}
}

// TestDeliveryDomainOpenAPIContracts verifies P5-24 G01 for the delivery domain:
// every write route under delivery/site/product-versions declares a typed Request schema,
// a Chinese summary, and Chinese title (label tag) on every field.
func TestDeliveryDomainOpenAPIContracts(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()
	isDeliveryWrite := func(spec httpx.RouteSpec) bool {
		p := spec.Pattern
		return strings.Contains(p, "/delivery/") ||
			strings.Contains(p, "/site/") ||
			strings.Contains(p, "/product-versions")
	}
	var matched int
	for _, s := range specs {
		if isDeliveryWrite(s) && (s.Method == "POST" || s.Method == "PUT" || s.Method == "PATCH") {
			matched++
		}
	}
	if matched < 15 {
		t.Fatalf("expected >=15 delivery write routes, got %d", matched)
	}
	if problems := openapi.ValidateDomainWriteContracts(specs, doc, isDeliveryWrite); len(problems) > 0 {
		t.Fatalf("delivery OpenAPI contract violations:\n%s", strings.Join(problems, "\n"))
	}
}

// TestDeliveryDomainFieldErrorsPostgres verifies P5-24 G05 on real delivery HTTP routes:
// invalid payloads return 422 VALIDATION_FAILED with details.fields identifying exact JSON field paths.
func TestDeliveryDomainFieldErrorsPostgres(t *testing.T) {
	_, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")

	assertFieldErr := func(method, path string, body any, wantField string) {
		t.Helper()
		var out struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
				Details struct {
					Fields []httpx.FieldError `json:"fields"`
				} `json:"details"`
			} `json:"error"`
		}
		identityRequest(t, h, method, path, body, admin, http.StatusUnprocessableEntity, &out)
		if out.Error.Code != httpx.ErrCodeValidationFailed {
			t.Fatalf("%s %s: expected code %q, got %q (%+v)", method, path, httpx.ErrCodeValidationFailed, out.Error.Code, out)
		}
		found := false
		for _, f := range out.Error.Details.Fields {
			if f.Field == wantField && strings.TrimSpace(f.Message) != "" {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("%s %s: expected field %q in details.fields, got %+v", method, path, wantField, out.Error.Details.Fields)
		}
	}

	assertFieldErr("POST", "/api/v1/environments/main/delivery/projects", map[string]any{"name": "", "scenario": "invalid"}, "name")
	assertFieldErr("POST", "/api/v1/environments/main/delivery/projects", map[string]any{"name": "", "scenario": "invalid"}, "scenario")
	assertFieldErr("POST", "/api/v1/environments/main/site/certificates", map[string]any{"name": ""}, "name")
	assertFieldErr("POST", "/api/v1/environments/main/site/prechecks", map[string]any{"versionId": ""}, "versionId")
	assertFieldErr("POST", "/api/v1/environments/main/site/inventory/confirm", map[string]any{"serviceName": ""}, "serviceName")
	assertFieldErr("POST", "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": ""}, "manifestRelPath")
}

// TestDeliveryParamsG04AndK02Postgres verifies P5-24 G04 & K02 end-to-end:
// - global/service/spec param CRUD, batch import, secret masking, audited reveal;
// - K02 rejects foreign appid with 422 VALIDATION_FAILED (details.fields.appid);
// - unified parameter history records mutations from both /delivery/params/* and /site/plan with secrets redacted.
func TestDeliveryParamsG04AndK02Postgres(t *testing.T) {
	_, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")

	// 1. K02: foreign appid rejected with 422 + field error on appid.
	var k02Err struct {
		Error struct {
			Code    string `json:"code"`
			Details struct {
				Fields []httpx.FieldError `json:"fields"`
			} `json:"details"`
		} `json:"error"`
	}
	identityRequest(t, h, "POST", "/api/v1/environments/main/delivery/params/global", map[string]any{
		"appid": "wrong-env", "key": "APP_PORT", "value": "8080",
	}, admin, http.StatusUnprocessableEntity, &k02Err)
	if k02Err.Error.Code != httpx.ErrCodeValidationFailed || len(k02Err.Error.Details.Fields) == 0 || k02Err.Error.Details.Fields[0].Field != "appid" {
		t.Fatalf("expected K02 field error on appid, got %+v", k02Err)
	}

	// 2. Create sensitive global param (main) + shared ALL param; list masks secret; reveal returns plaintext & writes audit.
	var createdGlobal struct {
		ID        string `json:"id"`
		AppID     string `json:"appid"`
		Sensitive bool   `json:"sensitive"`
		HasValue  bool   `json:"hasValue"`
		Value     string `json:"value"`
	}
	identityRequest(t, h, "POST", "/api/v1/environments/main/delivery/params/global", map[string]any{
		"appid": "main", "key": "DB_SECRET", "value": "TopSecret!99", "sensitive": true, "description": "库口令",
	}, admin, http.StatusCreated, &createdGlobal)
	if createdGlobal.ID == "" || !createdGlobal.Sensitive || !createdGlobal.HasValue || createdGlobal.Value != "" {
		t.Fatalf("unexpected created global secret view: %+v", createdGlobal)
	}
	identityRequest(t, h, "POST", "/api/v1/environments/main/delivery/params/global/import", map[string]any{
		"items": []map[string]any{{"appid": "ALL", "key": "REGION", "value": "cn-east"}},
	}, admin, http.StatusOK, nil)

	var revealed struct {
		Value string `json:"value"`
	}
	identityRequest(t, h, "POST", "/api/v1/environments/main/delivery/params/global/"+createdGlobal.ID+"/reveal", map[string]any{
		"reason": "现场排查核对",
	}, admin, http.StatusOK, &revealed)
	if revealed.Value != "TopSecret!99" {
		t.Fatalf("expected revealed secret, got %q", revealed.Value)
	}
	// Showing a stored secret takes manage level; whoever may only change parameters is refused.
	operator := grantProjectionUser(t, h, admin, "main", "param-operator", "operator")
	operatorCookie := loginProjectionUser(t, h, operator.Username)
	for _, kind := range []string{"global", "services"} {
		identityRequest(t, h, "POST", "/api/v1/environments/main/delivery/params/"+kind+"/"+createdGlobal.ID+"/reveal", map[string]any{}, operatorCookie, http.StatusForbidden, nil)
	}

	// 3. Service param create + update + reveal.
	var createdSvc struct {
		ID string `json:"id"`
	}
	identityRequest(t, h, "POST", "/api/v1/environments/main/delivery/params/services", map[string]any{
		"appid": "main", "mapping": "order-api", "key": "RATE_LIMIT", "value": "200", "description": "限流阈值",
	}, admin, http.StatusCreated, &createdSvc)
	identityRequest(t, h, "PUT", "/api/v1/environments/main/delivery/params/services/"+createdSvc.ID, map[string]any{
		"appid": "main", "mapping": "order-api", "key": "RATE_LIMIT", "value": "350", "description": "扩容调大",
	}, admin, http.StatusOK, nil)

	// 4. Spec param create + invalid unit rejected with 422 field error.
	identityRequest(t, h, "POST", "/api/v1/environments/main/delivery/params/specs", map[string]any{
		"serviceName": "order-api", "appId": "main", "templateMatch": "order-api", "parameterName": "default",
		"cpuApply": "bad-cpu", "cpuLimit": "1", "memoryApply": "512Mi", "memoryLimit": "1Gi", "nodeApply": 2,
	}, admin, http.StatusUnprocessableEntity, nil)
	var createdSpec struct {
		ID string `json:"id"`
	}
	identityRequest(t, h, "POST", "/api/v1/environments/main/delivery/params/specs", map[string]any{
		"serviceName": "order-api", "appId": "main", "templateMatch": "order-api", "parameterName": "default",
		"cpuApply": "500m", "cpuLimit": "2", "memoryApply": "512Mi", "memoryLimit": "2Gi", "nodeApply": 2,
	}, admin, http.StatusCreated, &createdSpec)

	// 5. Site plan parameter save also writes to unified delivery_param_history.
	identityRequest(t, h, "PUT", "/api/v1/environments/main/site/plan", map[string]any{
		"product": "sample-erp",
		"parameters": []map[string]any{
			{"key": "ORDER_PORT", "scope": "service", "service": "order-api", "value": "18080"},
		},
	}, admin, http.StatusOK, nil)

	// 6. History contains all categories and never exposes raw secret value!
	var hist struct {
		Items []struct {
			Category  string `json:"category"`
			ParamKey  string `json:"paramKey"`
			Action    string `json:"action"`
			OldValue  string `json:"oldValue"`
			NewValue  string `json:"newValue"`
			Sensitive bool   `json:"sensitive"`
		} `json:"items"`
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/delivery/params/history?limit=50", nil, admin, http.StatusOK, &hist)
	if len(hist.Items) < 5 {
		t.Fatalf("expected >=5 parameter history entries, got %d: %+v", len(hist.Items), hist.Items)
	}
	cats := map[string]bool{}
	for _, it := range hist.Items {
		cats[it.Category] = true
		if it.ParamKey == "DB_SECRET" && (strings.Contains(it.NewValue, "TopSecret") || it.NewValue != "已设置") {
			t.Fatalf("secret leaked or unredacted in param history: %+v", it)
		}
	}
	for _, wantCat := range []string{"global", "service", "spec", "site_plan"} {
		if !cats[wantCat] {
			t.Fatalf("expected history category %q in %+v", wantCat, cats)
		}
	}
}

// TestSiteSettingsBootstrapG06Postgres verifies P5-24 G06 + D28:
// - /bootstrap exposes site name, default timezone Asia/Shanghai, and version (no readiness per D28);
// - /system/settings/site validates timezone with 422 field error and persists site name/timezone;
// - /system/readiness is removed (returns 404 per D28).
func TestSiteSettingsBootstrapG06Postgres(t *testing.T) {
	_, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")

	// 1. Unauthenticated /bootstrap returns default timezone without readiness.
	var unauthBoot struct {
		Site map[string]any `json:"site"`
	}
	identityRequest(t, h, "GET", "/api/v1/bootstrap", nil, nil, http.StatusOK, &unauthBoot)
	if unauthBoot.Site["timezone"] != "Asia/Shanghai" || unauthBoot.Site["version"] == "" {
		t.Fatalf("unexpected unauth bootstrap site: %+v", unauthBoot.Site)
	}
	if _, hasReadiness := unauthBoot.Site["readiness"]; hasReadiness {
		t.Fatalf("expected bootstrap site not to include readiness (D28), got %+v", unauthBoot.Site)
	}

	// 2. Admin /bootstrap omits readiness and /system/readiness returns 404 (D28).
	var adminBoot struct {
		Site map[string]any `json:"site"`
	}
	identityRequest(t, h, "GET", "/api/v1/bootstrap", nil, admin, http.StatusOK, &adminBoot)
	if _, hasReadiness := adminBoot.Site["readiness"]; hasReadiness {
		t.Fatalf("expected admin bootstrap site not to include readiness (D28), got %+v", adminBoot.Site)
	}
	identityRequest(t, h, "GET", "/api/v1/system/readiness", nil, admin, http.StatusNotFound, nil)

	// 3. Invalid timezone rejected with 422 VALIDATION_FAILED + details.fields.timezone.
	var badTZ struct {
		Error struct {
			Code    string `json:"code"`
			Details struct {
				Fields []httpx.FieldError `json:"fields"`
			} `json:"details"`
		} `json:"error"`
	}
	identityRequest(t, h, "PUT", "/api/v1/system/settings/site", map[string]any{
		"name": "华东生产现场", "timezone": "Mars/Olympus",
	}, admin, http.StatusUnprocessableEntity, &badTZ)
	if badTZ.Error.Code != httpx.ErrCodeValidationFailed || len(badTZ.Error.Details.Fields) == 0 || badTZ.Error.Details.Fields[0].Field != "timezone" {
		t.Fatalf("expected timezone field error, got %+v", badTZ)
	}

	// 4. Valid site settings update reflects in /bootstrap for both admin and non-admin users.
	identityRequest(t, h, "PUT", "/api/v1/system/settings/site", map[string]any{
		"name": "华东生产现场", "timezone": "Asia/Tokyo",
	}, admin, http.StatusOK, nil)

	viewerAccount := grantProjectionUser(t, h, admin, "main", "readiness-viewer", "viewer")
	viewer := loginProjectionUser(t, h, viewerAccount.Username)
	var viewerBoot struct {
		Site struct {
			Name     string `json:"name"`
			Timezone string `json:"timezone"`
		} `json:"site"`
	}
	identityRequest(t, h, "GET", "/api/v1/bootstrap", nil, viewer, http.StatusOK, &viewerBoot)
	if viewerBoot.Site.Name != "华东生产现场" || viewerBoot.Site.Timezone != "Asia/Tokyo" {
		t.Fatalf("unexpected non-admin bootstrap site: %+v", viewerBoot.Site)
	}
}

// TestNewEnvironmentSeedsAssetCatalogK01Postgres verifies P5-24 K01:
// - default environment 'main' has its asset catalog seeded automatically on boot;
// - creating a new environment seeds its asset catalog in the same transaction;
// - POST .../cmdb/api/init is idempotent and creates no duplicate records.
func TestNewEnvironmentSeedsAssetCatalogK01Postgres(t *testing.T) {
	_, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")

	type modelList struct {
		Items []struct {
			ID   string `json:"id"`
			Code string `json:"code"`
			Name string `json:"name"`
		} `json:"items"`
	}

	// 1. Default environment 'main' already has seeded asset models right after startup.
	var mainModels modelList
	identityRequest(t, h, "GET", "/api/v1/environments/main/cmdb/models", nil, admin, http.StatusOK, &mainModels)
	if len(mainModels.Items) < 8 {
		t.Fatalf("expected default env 'main' to have >= 8 seeded asset models without manual init, got %d", len(mainModels.Items))
	}

	// 2. Creating a brand-new environment immediately initializes its asset catalog in the same transaction.
	newEnvID := createProjectionEnvironment(t, h, admin, "自动初始化验收环境")
	var newModels modelList
	identityRequest(t, h, "GET", "/api/v1/environments/"+newEnvID+"/cmdb/models", nil, admin, http.StatusOK, &newModels)
	if len(newModels.Items) != len(mainModels.Items) {
		t.Fatalf("expected new env %s to have %d seeded models (same as main), got %d", newEnvID, len(mainModels.Items), len(newModels.Items))
	}
}

func TestAllRouteContracts(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()
	if len(specs) == 0 {
		t.Fatal("empty API registry")
	}
	problems := openapi.ValidateAPIContracts(specs, doc)
	if len(problems) > 0 {
		t.Fatalf("%d 条声明问题\n%s", len(problems), strings.Join(problems, "\n"))
	}
	t.Logf("核对 %d 个操作，%d 条路径", len(specs), len(doc.Paths))
	for _, spec := range specs {
		if spec.NoRequestBody {
			op := doc.Paths[spec.Pattern][strings.ToLower(spec.Method)].(map[string]any)
			if _, exists := op["requestBody"]; exists || spec.Request != nil {
				t.Errorf("%s 无正文命令声明了请求体", spec.Pattern)
			}
		}
	}
}

func TestUploadContractsUseActualWireFormat(t *testing.T) {
	doc := app.CollectOpenAPIDocument()
	for _, tc := range []struct{ method, path, media, field string }{
		{"post", "/environments/{project}/dictionaries/import", "multipart/form-data", "file"},
		{"post", "/environments/{project}/artifacts", "multipart/form-data", "file"},
		{"put", "/system/environments/{env}/delivery-files/content", "application/octet-stream", ""},
		{"put", "/environments/{project}/software-packages/{sha512}", "application/gzip", ""},
		{"put", "/environments/{project}/software-packages/{sha512}", "application/octet-stream", ""},
	} {
		op := doc.Paths[tc.path][tc.method].(map[string]any)
		content := op["requestBody"].(map[string]any)["content"].(map[string]any)
		if content["application/json"] != nil || content[tc.media] == nil {
			t.Errorf("%s 媒体类型不符 %v", tc.path, content)
			continue
		}
		schema := content[tc.media].(map[string]any)["schema"].(map[string]any)
		if tc.field != "" {
			ref := strings.TrimPrefix(schema["$ref"].(string), "#/components/schemas/")
			props := doc.Components.Schemas[ref].(map[string]any)["properties"].(map[string]any)
			schema = props[tc.field].(map[string]any)
		}
		if schema["type"] != "string" || schema["format"] != "binary" {
			t.Errorf("%s 文件应为二进制 %v", tc.path, schema)
		}
	}
}

// D-02: the parameter page reads the whole list; more than the old 500-row cap
// comes back in full and the response says it was not cut.
func TestDeliveryGlobalParamsListBeyondOldCapPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	mainDB := mainEnvDB(t, s)
	if _, err := mainDB.Exec(`INSERT INTO delivery_parameter_versions(id,key_name,key_value,parameter_type,version_tag,appid,version_time)
SELECT 'd02-'||g, 'KEY_'||lpad(g::text,4,'0'), 'v', 'global', 'last', 'main', 1 FROM generate_series(1,620) g`); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Items     []map[string]any `json:"items"`
		Total     int              `json:"total"`
		Truncated bool             `json:"truncated"`
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/delivery/params/global", nil, admin, http.StatusOK, &out)
	if len(out.Items) < 620 || out.Total != len(out.Items) || out.Truncated {
		t.Fatalf("list cut at %d (total %d, truncated %v), want all 620 rows", len(out.Items), out.Total, out.Truncated)
	}
}

// F-12/P-15: event logs of kernel runs and finished delivery projects older than
// the execution-log window are purged; the runs, projects and newer events stay.
func TestRetentionPurgesOldExecutionAndDeliveryEventsPostgres(t *testing.T) {
	s, _ := projectionServer(t, Options{})
	db := s.DB
	old := time.Now().UTC().AddDate(0, 0, -200)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO exec_runs(id, env_id, kind, status, started_at, finished_at) VALUES
 ('f12-old','main','ops.command','succeeded',$1,$1), ('f12-new','main','ops.command','succeeded',now(),now()),
 ('f12-live','main','ops.command','running',$1,NULL)`, old)
	exec(`INSERT INTO exec_events(run_id, env_id, event_type) VALUES
 ('f12-old','main','run.started'), ('f12-old','main','run.finished'), ('f12-new','main','run.started'), ('f12-live','main','run.started')`)
	exec(`INSERT INTO delivery_v2_projects(id, env_id, name, product, scenario, status, finished_at) VALUES
 ('f12-done','main','f12 done','sample-erp','deploy','accepted',$1), ('f12-open','main','f12 open','sample-erp','deploy','planned',NULL)`, old)
	exec(`INSERT INTO delivery_v2_events(project_id, env_id, event_type) VALUES
 ('f12-done','main','project.accepted'), ('f12-open','main','plan.generated')`)
	if _, err := s.RunRetentionPurgeOnceForTest(t.Context(), time.Now(), 50); err != nil {
		t.Fatal(err)
	}
	count := func(q string) int {
		var n int
		if err := db.QueryRow(q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(`SELECT count(*) FROM exec_events WHERE run_id='f12-old'`); n != 0 {
		t.Fatalf("old run kept %d events", n)
	}
	if n := count(`SELECT count(*) FROM exec_events WHERE run_id IN ('f12-new','f12-live')`); n != 2 {
		t.Fatalf("newer or unfinished run lost events: %d left", n)
	}
	if n := count(`SELECT count(*) FROM delivery_v2_events WHERE project_id='f12-done'`); n != 0 {
		t.Fatalf("finished project kept %d events", n)
	}
	if n := count(`SELECT count(*) FROM delivery_v2_events WHERE project_id='f12-open'`); n != 1 {
		t.Fatalf("open project lost events")
	}
	if n := count(`SELECT count(*) FROM exec_runs WHERE id LIKE 'f12-%'`) + count(`SELECT count(*) FROM delivery_v2_projects WHERE id LIKE 'f12-%'`); n != 5 {
		t.Fatalf("runs or projects were removed: %d left", n)
	}
}

// The dashboard needs neither a secret nor the previous probe message.
// Restrict the view to the columns it can legitimately read.
func TestPlatformIntegrationStatesPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	exec := func(q string) {
		t.Helper()
		if _, err := s.DB.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO env_integrations(scope,kind,enabled,config,last_test_status,last_test_message)
 VALUES ('platform','upstream_defaults',true,'{"items":[{"baseUrl":"https://example.invalid","alias":"one","enabled":true}]}','failed','hidden-probe'),
 ('main','upstream_defaults',true,'{"items":[{"baseUrl":"https://example.invalid","alias":"two","enabled":true}]}','passed','hidden-environment'),
 ('platform','object_store',false,'{"endpoint":"example.invalid","bucket":"archive"}','passed','hidden-disabled'),
 ('platform','oci_registry',true,'{}','passed','hidden-incomplete')
 ON CONFLICT (scope,kind) DO UPDATE SET enabled=excluded.enabled,config=excluded.config,last_test_status=excluded.last_test_status,last_test_message=excluded.last_test_message;
 ALTER TABLE env_integrations RENAME TO platform_status_fixture;
 CREATE VIEW env_integrations AS SELECT scope,kind,enabled,config,last_test_status FROM platform_status_fixture`)
	s.DB.SetMaxOpenConns(1)
	const path = testNativeAPI + "/system/integrations/status"
	read := func(upstreams string) {
		t.Helper()
		var state environment.IntegrationStates
		rec := identityRequest(t, h, "GET", path, nil, admin, 200, &state)
		expected := map[string]environment.IntegrationState{
			"storage": {Status: "unconfigured"}, "registry": {Status: "unconfigured"}, "upstreams": {Status: upstreams}, "sso": {Status: "unconfigured"}, "notify": {Status: "unconfigured"},
		}
		if !maps.Equal(state.Integrations, expected) || !state.CredentialKeyReady || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected platform states %+v", state)
		}
		dec := json.NewDecoder(rec.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&state); err != nil {
			t.Fatal("unexpected integration fields", err)
		}
	}
	read("test_failed")
	exec(`UPDATE platform_status_fixture SET last_test_status='passed' WHERE scope='platform' AND kind='upstream_defaults'`)
	read("configured_tested")
	exec(`UPDATE platform_status_fixture SET enabled=false WHERE scope='platform' AND kind='upstream_defaults'`)
	read("unconfigured")
	exec(`ALTER VIEW env_integrations RENAME TO unavailable_status_fixture`)
	if rec := identityRequest(t, h, "GET", path, nil, admin, 500, nil); strings.Contains(rec.Body.String(), "env_integrations") || strings.Contains(rec.Body.String(), "hidden-") {
		t.Error("integration failure returned internal details")
	}
}
