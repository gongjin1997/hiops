package cli_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lib/pq"

	"hiops/internal/app"
	"hiops/internal/conf"

	"hiops/internal/testkit"
)

func openIsolatedTestDB(t *testing.T) (*sql.DB, string) {
	t.Helper()
	rawDSN := strings.TrimSpace(os.Getenv("HIOPS_TEST_DATABASE_URL"))
	if rawDSN == "" {
		t.Skip("HIOPS_TEST_DATABASE_URL is not set")
	}
	adminDB, err := sql.Open("postgres", rawDSN)
	if err != nil {
		t.Fatal(err)
	}
	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	schema := "cfg_" + hex.EncodeToString(rnd[:])
	if _, err := adminDB.Exec("CREATE SCHEMA " + pq.QuoteIdentifier(schema)); err != nil {
		adminDB.Close()
		t.Fatal(err)
	}
	u, err := url.Parse(rawDSN)
	if err != nil {
		adminDB.Close()
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	scopedDSN := u.String()
	db, err := sql.Open("postgres", scopedDSN)
	if err != nil {
		adminDB.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Close()
		_ = testkit.DropEnvironmentSchemas(adminDB, schema)
		_, _ = adminDB.Exec("DROP SCHEMA IF EXISTS " + pq.QuoteIdentifier(schema) + " CASCADE")
		adminDB.Close()
	})
	return db, scopedDSN
}

func bootFromConfigYAML(t *testing.T, db *sql.DB, scopedDSN, extraYAML string) (*app.Server, *httptest.Server, *http.Client) {
	t.Helper()
	dir := t.TempDir()
	dbURLFile := writeTempSecret(t, "db.url", scopedDSN)
	adminPassFile := writeTempSecret(t, "admin.pass", "TransitionAdmin!2026")
	credKeyFile := writeTempSecret(t, "cred.key", strings.Repeat("5a", 32))
	yamlPath := filepath.Join(dir, "hiops.yaml")
	body := fmt.Sprintf(`database:
  url_file: %q
security:
  initial_admin_password_file: %q
  credential_key_file: %q
%s`, dbURLFile, adminPassFile, credKeyFile, extraYAML)
	if err := os.WriteFile(yamlPath, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, sec, err := conf.Load(yamlPath, nil)
	if err != nil {
		t.Fatalf("conf.Load failed: %v", err)
	}
	if err := conf.ValidateRequiredForRun(sec); err != nil {
		t.Fatalf("ValidateRequiredForRun failed: %v", err)
	}
	opts, err := configuredPlatform(cfg, sec)
	if err != nil {
		t.Fatalf("configuredPlatform failed: %v", err)
	}
	srv, err := app.New(context.Background(), db, opts)
	if err != nil {
		t.Fatalf("app.New failed: %v", err)
	}
	t.Cleanup(func() { _ = srv.Envs.Close() })
	httpSrv := httptest.NewServer(srv.Handler(nil))
	t.Cleanup(httpSrv.Close)

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	loginBody := `{"username":"admin","password":"TransitionAdmin!2026"}`
	resp, err := client.Post(httpSrv.URL+"/api/v1/login", "application/json", strings.NewReader(loginBody))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("admin login failed status=%d body=%s", resp.StatusCode, raw)
	}
	return srv, httpSrv, client
}

func doJSON(t *testing.T, client *http.Client, method, endpoint string, body any, wantStatus int) map[string]any {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, endpoint, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if client != nil && client.Jar != nil && req.URL != nil {
		for _, c := range client.Jar.Cookies(req.URL) {
			if c.Name == "hiops_csrf" && c.Value != "" {
				req.Header.Set("X-CSRF-Token", c.Value)
				break
			}
		}
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != wantStatus {
		t.Fatalf("%s %s status=%d want=%d body=%s", method, endpoint, resp.StatusCode, wantStatus, raw)
	}
	var out map[string]any
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("%s %s invalid json: %v body=%s", method, endpoint, err, raw)
		}
	}
	return out
}

func TestDBIntegrationUpstreamsGatewayForwardLiveWithoutFileSettings(t *testing.T) {
	db, scopedDSN := openIsolatedTestDB(t)

	var hitsA, hitsB atomic.Int32
	upstreamA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		hitsA.Add(1)
		if r.URL.Path != "/ping" || r.URL.Query().Get("env") != "prod" {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"upstream":"platform-default"}`)
	}))
	defer upstreamA.Close()

	upstreamB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitsB.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"upstream":"env-override"}`)
	}))
	defer upstreamB.Close()

	// Boot with clean minimal hiops.yaml.
	_, httpSrv, client := bootFromConfigYAML(t, db, scopedDSN, "")

	// 1. Register platform default upstream via /api/v1/system/integrations/upstream_defaults & probe it.
	doJSON(t, client, http.MethodPut, httpSrv.URL+"/api/v1/system/integrations/upstream_defaults", map[string]any{
		"enabled": true,
		"config": map[string]any{
			"items": []map[string]any{
				{
					"alias":           "backend",
					"name":            "平台默认后端",
					"baseUrl":         upstreamA.URL,
					"timeoutMs":       5000,
					"healthCheckPath": "/healthz",
					"enabled":         true,
				},
			},
		},
	}, http.StatusOK)
	probeOut := doJSON(t, client, http.MethodPost, httpSrv.URL+"/api/v1/system/integrations/upstream_defaults/test", nil, http.StatusOK)
	if probeOut["ok"] != true || probeOut["status"] != "configured_tested" {
		t.Fatalf("expected upstream_defaults test pass, got: %+v", probeOut)
	}
	statusOut := doJSON(t, client, http.MethodGet, httpSrv.URL+"/api/v1/system/integrations/status", nil, http.StatusOK)
	if statusOut["integrations"].(map[string]any)["upstreams"].(map[string]any)["status"] != "configured_tested" {
		t.Fatalf("expected upstreams status configured_tested, got: %+v", statusOut["integrations"].(map[string]any)["upstreams"])
	}

	// 2. Create gateway rule referencing platform default alias and invoke WITHOUT restarting server.
	ruleOut := doJSON(t, client, http.MethodPost, httpSrv.URL+"/api/v1/environments/main/gateway/rules", map[string]any{
		"name":      "ping-check",
		"service":   "backend",
		"method":    "GET",
		"path":      "/ping",
		"queryKeys": []string{"env"},
		"perMinute": 10,
		"enabled":   true,
		"default":   true,
	}, http.StatusOK)
	if ruleOut["id"] == "" {
		t.Fatalf("expected gateway rule id, got: %+v", ruleOut)
	}
	invOut := doJSON(t, client, http.MethodGet, httpSrv.URL+"/api/v1/environments/main/gateway/invoke/default?env=prod", nil, http.StatusOK)
	if hitsA.Load() != 1 || invOut["upstream"] != "platform-default" {
		t.Fatalf("expected 1 hit on platform default upstream, hits=%d resp=%+v", hitsA.Load(), invOut)
	}

	// 3. Environment-level gateway_upstreams strictly requires HTTPS (rejects loopback HTTP with 422, 问题 24c),
	// while updating platform-level upstream_defaults takes effect immediately without restart.
	doJSON(t, client, http.MethodPost, httpSrv.URL+"/api/v1/environments/main/gateway/upstreams", map[string]any{
		"alias":     "backend",
		"name":      "非法HTTP回环覆写",
		"baseUrl":   upstreamB.URL,
		"timeoutMs": 5000,
		"enabled":   true,
	}, http.StatusUnprocessableEntity)
	doJSON(t, client, http.MethodPut, httpSrv.URL+"/api/v1/system/integrations/upstream_defaults", map[string]any{
		"enabled": true,
		"config": map[string]any{
			"items": []map[string]any{
				{
					"alias":           "backend",
					"name":            "平台更新后端",
					"baseUrl":         upstreamB.URL,
					"timeoutMs":       5000,
					"healthCheckPath": "/healthz",
					"enabled":         true,
				},
			},
		},
	}, http.StatusOK)
	invOut2 := doJSON(t, client, http.MethodGet, httpSrv.URL+"/api/v1/environments/main/gateway/invoke/default?env=prod", nil, http.StatusOK)
	if hitsB.Load() != 1 || invOut2["upstream"] != "env-override" {
		t.Fatalf("expected updated platform upstream hit, hitsB=%d resp=%+v", hitsB.Load(), invOut2)
	}
}
