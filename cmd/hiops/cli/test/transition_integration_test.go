package cli_test

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/lib/pq"

	"hiops/internal/app"
	"hiops/internal/conf"

	"hiops/internal/deploy/apicall"
	"hiops/internal/deploy/contract"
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
	if err := conf.ValidateRequiredForRun(cfg, sec); err != nil {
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
	t.Cleanup(func() { _ = srv.Close() })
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

func TestDBIntegrationObjectStoreLiveWithoutYAMLTransition(t *testing.T) {
	db, scopedDSN := openIsolatedTestDB(t)
	const payload = "db-integration-s3-fixture-content"
	sum := md5.Sum([]byte(payload))
	md5Hex := hex.EncodeToString(sum[:])

	var mu sync.Mutex
	var gotRequests []string
	var putKeys []string
	var failProbe atomic.Bool
	s3Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotRequests = append(gotRequests, r.Method+" "+r.URL.Path)
		mu.Unlock()
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS test-ak:") {
			http.Error(w, "missing signature", http.StatusForbidden)
			return
		}
		if failProbe.Load() {
			http.Error(w, "s3 down", http.StatusServiceUnavailable)
			return
		}
		switch r.Method {
		case http.MethodGet:
			if r.URL.Path == "/deploy-bucket/" {
				w.Header().Set("Content-Type", "application/xml")
				_, _ = io.WriteString(w, `<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>`)
				return
			}
			if r.URL.Path == "/deploy-bucket/main/files/sample.txt" {
				_, _ = io.WriteString(w, payload)
				return
			}
			http.NotFound(w, r)
		case http.MethodPut:
			_, _ = io.ReadAll(r.Body)
			mu.Lock()
			putKeys = append(putKeys, r.URL.Path)
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer s3Srv.Close()

	// Boot with clean minimal hiops.yaml (ZERO transition.object_store_* keys).
	_, httpSrv, client := bootFromConfigYAML(t, db, scopedDSN, "")

	// 1. Before DB configuration, integration status MUST show unconfigured.
	status0 := doJSON(t, client, http.MethodGet, httpSrv.URL+"/api/v1/system/integrations/status", nil, http.StatusOK)
	ints0 := status0["integrations"].(map[string]any)
	if ints0["storage"].(map[string]any)["status"] != "unconfigured" {
		t.Fatalf("expected unconfigured storage initially, got: %+v", ints0["storage"])
	}

	// 2. Configure object_store via DB API (no restart); verify secret never leaks in response.
	const akVal, skVal = "test-ak", "test-sk-super-secret-99"
	putOut := doJSON(t, client, http.MethodPut, httpSrv.URL+"/api/v1/system/integrations/object_store", map[string]any{
		"enabled": true,
		"config": map[string]any{
			"endpoint":         s3Srv.URL,
			"bucket":           "deploy-bucket",
			"signatureVersion": "v2",
		},
		"credentials": map[string]any{
			"accessKey": akVal,
			"secretKey": skVal,
		},
	}, http.StatusOK)
	if putOut["hasCredentials"] != true || putOut["status"] != "configured_untested" || strings.Contains(fmt.Sprint(putOut), skVal) {
		t.Fatalf("unexpected PUT object_store response: %+v", putOut)
	}
	status1 := doJSON(t, client, http.MethodGet, httpSrv.URL+"/api/v1/system/integrations/status", nil, http.StatusOK)
	if status1["integrations"].(map[string]any)["storage"].(map[string]any)["status"] != "configured_untested" {
		t.Fatalf("expected configured_untested after PUT, got: %+v", status1["integrations"].(map[string]any)["storage"])
	}

	// 3. Live connectivity test -> configured_tested in /system/integrations/status.
	testOut := doJSON(t, client, http.MethodPost, httpSrv.URL+"/api/v1/system/integrations/object_store/test", nil, http.StatusOK)
	if testOut["ok"] != true || testOut["status"] != "configured_tested" {
		t.Fatalf("expected live object_store test to pass, got: %+v", testOut)
	}
	status2 := doJSON(t, client, http.MethodGet, httpSrv.URL+"/api/v1/system/integrations/status", nil, http.StatusOK)
	if status2["integrations"].(map[string]any)["storage"].(map[string]any)["status"] != "configured_tested" {
		t.Fatalf("expected configured_tested after test pass, got: %+v", status2["integrations"].(map[string]any)["storage"])
	}

	// 4. Immediately download attachment & push template WITHOUT restarting server -> hits live S3!
	sourceSpec := fmt.Sprintf("%d:%s:S3File:main/files/sample.txt", len(payload), md5Hex)
	dlOut := doJSON(t, client, http.MethodPost, httpSrv.URL+contract.FilePrefix+"/downLoadOpsManFiles", map[string]any{
		"sourceFilePath": sourceSpec,
	}, http.StatusOK)
	if dlOut["code"] != "200" {
		t.Fatalf("downLoadOpsManFiles failed: %+v", dlOut)
	}
	targetRef, _ := dlOut["targetPath"].(string)
	if targetRef == "" {
		t.Fatalf("expected stored attachment ref, got: %+v", dlOut)
	}
	saveOut := doJSON(t, client, http.MethodPost, httpSrv.URL+contract.Prefix+"/save", map[string]any{
		"amName":    "DBLiveS3Model",
		"amVersion": "1.0",
		"amType":    "app",
		"share":     "N",
		"steps": []map[string]any{
			{"stepType": "sendFile", "stepName": "upload-fixture", "filePath": targetRef},
		},
	}, http.StatusOK)
	if saveOut["code"] != "200" {
		t.Fatalf("save template failed: %+v", saveOut)
	}
	modelID, _ := saveOut["data"].(string)
	pushOut := doJSON(t, client, http.MethodPost, httpSrv.URL+contract.SyncPrefix+"/pushModels", map[string]any{
		"ids":     []string{modelID},
		"version": "1.0.0",
	}, http.StatusOK)
	if pushOut["code"] != "200" {
		t.Fatalf("pushModels failed: %+v", pushOut)
	}

	mu.Lock()
	gotPuts := len(putKeys)
	reqs := append([]string(nil), gotRequests...)
	mu.Unlock()
	if gotPuts == 0 {
		t.Fatalf("expected live S3 PUT uploads from pushModels, requests=%v", reqs)
	}

	// 5. Simulate S3 outage -> connectivity test fails and status immediately flips to test_failed.
	failProbe.Store(true)
	failOut := doJSON(t, client, http.MethodPost, httpSrv.URL+"/api/v1/system/integrations/object_store/test", nil, http.StatusOK)
	if failOut["ok"] != false || failOut["status"] != "test_failed" {
		t.Fatalf("expected failed test result on S3 outage, got: %+v", failOut)
	}
	status3 := doJSON(t, client, http.MethodGet, httpSrv.URL+"/api/v1/system/integrations/status", nil, http.StatusOK)
	if status3["integrations"].(map[string]any)["storage"].(map[string]any)["status"] != "test_failed" {
		t.Fatalf("expected test_failed in status overview, got: %+v", status3["integrations"].(map[string]any)["storage"])
	}
}

func isolateHTTPSChild(t *testing.T, testName string) bool {
	t.Helper()
	const flagEnv = "HIOPS_TEST_SALT_OPS_CHILD"
	if os.Getenv(flagEnv) == "1" {
		return false
	}
	if strings.TrimSpace(os.Getenv("HIOPS_TEST_DATABASE_URL")) == "" {
		t.Skip("HIOPS_TEST_DATABASE_URL is not set")
	}
	srv := httptest.NewTLSServer(nil)
	cert := srv.Certificate().Raw
	srv.Close()
	caPath := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}), 0600); err != nil {
		t.Fatal(err)
	}
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), bin, "-test.run=^"+testName+"$")
	cmd.Env = append(os.Environ(), flagEnv+"=1", "SSL_CERT_FILE="+caPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("isolated TLS child (%s) failed: %v\n%s", testName, err, out)
	}
	return true
}

func TestDBAPICallRulesSendAPIThroughYAML(t *testing.T) {
	if isolateHTTPSChild(t, t.Name()) {
		return
	}
	db, scopedDSN := openIsolatedTestDB(t)

	var hits atomic.Int32
	var lastBody, lastSig, lastDate string
	var mu sync.Mutex
	apiSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		hits.Add(1)
		mu.Lock()
		lastBody = string(body)
		lastSig = r.Header.Get(apicall.HiopsSignatureHeader)
		lastDate = r.Header.Get(apicall.HiopsDateHeader)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"code":"200","msg":"db-rule-sendapi-ok"}`)
	}))
	defer apiSrv.Close()

	extraYAML := `transition:
  installed_app_id: "main"
`
	srv, httpSrv, client := bootFromConfigYAML(t, db, scopedDSN, extraYAML)

	// 1. Saving a sendAPI template before configuring a matching DB rule must fail immediately.
	unmatchedOut := doJSON(t, client, http.MethodPost, httpSrv.URL+contract.Prefix+"/save", map[string]any{
		"amName":    "UnmatchedSendAPI",
		"amVersion": "1.0",
		"amType":    "app",
		"share":     "N",
		"steps": []map[string]any{
			{
				"stepName":    "call-endpoint",
				"stepType":    "sendAPI",
				"execMachine": "local",
				"apiType":     "POST",
				"apiUrl":      apiSrv.URL + "/v1/notify",
				"body":        `{"ok":true}`,
				"successCode": "200",
				"outParam":    "OUT_MSG::msg",
			},
		},
	}, http.StatusOK)
	if unmatchedOut["code"] == "200" {
		t.Fatalf("expected save rejection when URL does not match any API call rule: %+v", unmatchedOut)
	}

	// 2. Allowlist local test fixture IP (user-supplied sendAPI targets are always strict per P4-15)
	//    and register a DB-backed HMAC-SHA256 API call rule via /api/v1 (secret encrypted at rest).
	doJSON(t, client, http.MethodPut, httpSrv.URL+"/api/v1/system/settings/security", map[string]any{
		"outboundStrict":    true,
		"outboundAllowlist": []string{"127.0.0.1"},
	}, http.StatusOK)
	const hmacSecret = "hiops-db-rule-super-secret"
	createdRule := doJSON(t, client, http.MethodPost, httpSrv.URL+"/api/v1/environments/main/api-call-rules", map[string]any{
		"name":        "deploy-notify",
		"httpsPrefix": apiSrv.URL + "/v1/",
		"authType":    apicall.AuthTypeHMACSHA256,
		"credentials": map[string]any{"secret": hmacSecret},
	}, http.StatusCreated)
	if createdRule["hasCredentials"] != true || strings.Contains(fmt.Sprint(createdRule), hmacSecret) {
		t.Fatalf("rule response leaked secret or missing hasCredentials: %+v", createdRule)
	}

	// 3. Save template with a platform-side sendAPI step matching the DB rule.
	saveOut := doJSON(t, client, http.MethodPost, httpSrv.URL+contract.Prefix+"/save", map[string]any{
		"amName":    "DBRuleSendAPI",
		"amVersion": "1.0",
		"amType":    "app",
		"share":     "N",
		"steps": []map[string]any{
			{
				"stepName":     "call-endpoint",
				"stepType":     "sendAPI",
				"execMachine":  "local",
				"apiType":      "POST",
				"apiUrl":       apiSrv.URL + "/v1/notify",
				"body":         `{"ok":true}`,
				"successCode":  "200",
				"successTexts": []string{"db-rule-sendapi-ok"},
				"outParam":     "OUT_MSG::msg",
			},
		},
	}, http.StatusOK)
	if saveOut["code"] != "200" {
		t.Fatalf("save sendAPI template failed: %+v", saveOut)
	}
	modelID, _ := saveOut["data"].(string)

	deployOut := doJSON(t, client, http.MethodPost, httpSrv.URL+contract.DeployPrefix+"/deployApp", map[string]any{
		"jobName": "db-rule-sendapi-job",
		"amId":    modelID,
		"regions": "global",
		"timeOut": "300",
	}, http.StatusOK)
	if deployOut["code"] != "200" {
		t.Fatalf("deployApp failed: %+v", deployOut)
	}
	jobID, _ := deployOut["jobId"].(string)
	for range 4 {
		if err := srv.ReconcileLegacyAppDeploy(context.Background()); err != nil {
			t.Fatal(err)
		}
	}

	detailOut := doJSON(t, client, http.MethodPost, httpSrv.URL+contract.DeployPrefix+"/queryLogs", map[string]any{
		"jobId": jobID,
	}, http.StatusOK)
	entries, _ := detailOut["data"].([]any)
	if len(entries) != 1 {
		t.Fatalf("expected 1 job log entry, got detail=%+v", detailOut)
	}
	entryObj, _ := entries[0].(map[string]any)
	status, _ := entryObj["status"].(string)
	if status != "success" {
		t.Fatalf("expected sendAPI stack success, got entry=%+v", entryObj)
	}
	if strings.Contains(fmt.Sprint(detailOut), hmacSecret) {
		t.Fatalf("credential leaked into job logs: %+v", detailOut)
	}
	mu.Lock()
	gotBody, gotSig, gotDate := lastBody, lastSig, lastDate
	mu.Unlock()
	if hits.Load() != 1 || gotBody != `{"ok":true}` || len(gotSig) != 64 || gotDate == "" {
		t.Fatalf("unexpected sendAPI delivery hits=%d body=%q sig=%q date=%q", hits.Load(), gotBody, gotSig, gotDate)
	}
}

func TestDBIntegrationUpstreamsGatewayForwardLiveWithoutYAMLTransition(t *testing.T) {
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

	// Boot with clean minimal hiops.yaml (ZERO transition.upstreams).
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

func TestTransitionConfigInstalledEnvironmentAndAppIDThroughYAML(t *testing.T) {
	db, scopedDSN := openIsolatedTestDB(t)

	extraYAML := `transition:
  installed_environment: "custom-prod"
  installed_app_id: "custom-app-42"
`
	_, httpSrv, client := bootFromConfigYAML(t, db, scopedDSN, extraYAML)

	// Register the non-default installed environment and grant admin membership.
	if _, err := db.Exec(`INSERT INTO env_environments(id,name) VALUES('custom-prod','定制生产环境')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO iam_bindings(id,subject_type,subject_id,role_id,scope_type,scope_env_id,scope_id,created_by)
SELECT 'bind-custom-prod-admin','user','initial-admin',id,'environment','custom-prod','','test' FROM iam_roles WHERE code='env_admin'`); err != nil {
		t.Fatal(err)
	}
	// Select custom-prod as active environment.
	doJSON(t, client, http.MethodPost, httpSrv.URL+"/api/v1/session/environment", map[string]any{
		"environmentId": "custom-prod",
	}, http.StatusOK)

	// Verify /api/v1/ui/header/apps maps custom-prod to installed_app_id=custom-app-42 (not main).
	resp, err := client.Get(httpSrv.URL + "/api/v1/ui/header/apps")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("header apps status=%d", resp.StatusCode)
	}
	var apps []struct {
		ID   string `json:"appId"`
		Name string `json:"appName"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&apps); err != nil {
		t.Fatal(err)
	}
	foundCustom := false
	for _, a := range apps {
		if a.Name == "定制生产环境" && a.ID == "custom-app-42" {
			foundCustom = true
		}
		if a.Name == "默认环境" && a.ID == "custom-app-42" {
			t.Fatalf("default main environment unexpectedly received custom app id: %+v", apps)
		}
	}
	if !foundCustom {
		t.Fatalf("expected custom-prod to map to custom-app-42, got: %+v", apps)
	}

	// Verify write lands under installed_app_id="custom-app-42" in the installed environment and query returns it.
	saveOut := doJSON(t, client, http.MethodPost, httpSrv.URL+contract.Prefix+"/save", map[string]any{
		"amName":    "CustomInstalledEnvModel",
		"amVersion": "1.0",
		"amType":    "app",
		"share":     "N",
		"steps":     []map[string]any{{"stepType": "startStep", "stepName": "start"}},
	}, http.StatusOK)
	if saveOut["code"] != "200" {
		t.Fatalf("save template under custom installed env failed: %+v", saveOut)
	}
	modelID, _ := saveOut["data"].(string)
	queryOut := doJSON(t, client, http.MethodPost, httpSrv.URL+contract.Prefix+"/query", map[string]any{
		"amName": "CustomInstalledEnvModel",
	}, http.StatusOK)
	rows, _ := queryOut["data"].([]any)
	if len(rows) != 1 {
		t.Fatalf("expected 1 template under custom-prod, got: %+v", queryOut)
	}
	rowObj, _ := rows[0].(map[string]any)
	if rowObj["amId"] != modelID || rowObj["appId"] != "custom-app-42" {
		t.Fatalf("expected template id=%s appId=custom-app-42, got: %+v", modelID, rowObj)
	}

	// Switch to default "main" environment (not the configured installed environment) and verify it does not see custom-app-42's template.
	doJSON(t, client, http.MethodPost, httpSrv.URL+"/api/v1/session/environment", map[string]any{
		"environmentId": "main",
	}, http.StatusOK)
	mainQuery := doJSON(t, client, http.MethodPost, httpSrv.URL+contract.Prefix+"/query", map[string]any{
		"amName": "CustomInstalledEnvModel",
	}, http.StatusOK)
	mainRows, _ := mainQuery["data"].([]any)
	if len(mainRows) != 0 {
		t.Fatalf("main environment unexpectedly saw custom-prod template: %+v", mainQuery)
	}
}
