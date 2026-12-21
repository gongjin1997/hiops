package environment_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/app"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/outbound"
	"hiops/internal/software"
	"hiops/internal/testkit"
	"hiops/internal/testkit/previoushttp"
)

type objStoreEnvTestClient struct {
	t      *testing.T
	http   *httptest.Server
	cookie *http.Cookie
	csrf   *http.Cookie
}

func newObjStoreAppInstance(t *testing.T, stageDir string) (*app.Server, *objStoreEnvTestClient) {
	t.Helper()
	dsn := testkit.PostgresDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	srv, err := app.New(context.Background(), db, app.Options{
		AdminPassword:    "ObjStoreTest!2026",
		EnvironmentDSN:   dsn,
		SoftwareStageDir: stageDir,
		Delivery: wire.Options{
			CredentialKey:        strings.Repeat("5e", 32),
			ObjectStoreCacheRoot: wire.ObjectStoreCacheRootFromStageDir(stageDir),
		},
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	t.Cleanup(func() { srv.Close() })
	t.Cleanup(func() {
		software.SetStagingDirectory("")
		outbound.SetDefaultCache(nil)
		outbound.SetOutboundPolicyProvider(nil)
		outbound.SetPlatformRegisteredProvider(nil)
	})

	// Only pre-upgrade stores expose cachePath. Compare the on-disk layout
	// with the current integration API, which must reject user-provided cache paths.
	ts := httptest.NewServer(previoushttp.Handler(t, srv, nil, func(*app.Server) previoushttp.Options { return previoushttp.Options{} }))
	t.Cleanup(ts.Close)

	c := &objStoreEnvTestClient{t: t, http: ts}
	raw, _ := json.Marshal(map[string]string{"username": "admin", "password": "ObjStoreTest!2026"})
	resp, err := ts.Client().Post(ts.URL+"/api/v1/login", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("login failed: %d %s", resp.StatusCode, body)
	}
	for _, ck := range resp.Cookies() {
		switch ck.Name {
		case httpx.SessionCookieName:
			c.cookie = ck
		case httpx.CSRFCookieName:
			c.csrf = ck
		}
	}
	return srv, c
}

func (c *objStoreEnvTestClient) req(method, path string, body any, wantStatus int, out any) {
	c.t.Helper()
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			c.t.Fatal(err)
		}
		r = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.http.URL+path, r)
	if err != nil {
		c.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.cookie != nil {
		req.AddCookie(c.cookie)
	}
	if c.csrf != nil {
		req.AddCookie(c.csrf)
		if method != http.MethodGet && method != http.MethodHead {
			req.Header.Set("X-CSRF-Token", c.csrf.Value)
		}
	}
	resp, err := c.http.Client().Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if wantStatus > 0 && resp.StatusCode != wantStatus {
		c.t.Fatalf("%s %s: HTTP %d (want %d): %s", method, path, resp.StatusCode, wantStatus, raw)
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			c.t.Fatalf("decode %s %s: %v (%s)", method, path, err, raw)
		}
	}
}

func TestObjectStoreCacheRootPropagationAndIntegrationGuardPostgres(t *testing.T) {
	stageA := filepath.Join(t.TempDir(), "data-inst-a")
	stageB := filepath.Join(t.TempDir(), "data-inst-b")
	unrelatedStage := filepath.Join(t.TempDir(), "unrelated-global-stage")

	_, clientA := newObjStoreAppInstance(t, stageA)
	clientA.req(http.MethodPut, "/api/v1/system/settings/security", map[string]any{
		"outboundStrict":    true,
		"outboundAllowlist": []string{"192.168.10.20"},
	}, http.StatusOK, nil)

	// Mutating the process-global staging directory must not hijack Instance A's injected ObjectStoreCacheRoot.
	software.SetStagingDirectory(unrelatedStage)

	// 1. Default environment (main) on Instance A derives under stageA/object-store-cache/main/<id>.
	var saveMainA map[string]any
	clientA.req(http.MethodPost, wire.FoundationAPI+"obsconfig/save", map[string]any{
		"name":             "主环境存储A",
		"host":             "http://192.168.10.20:9000",
		"signatureVersion": "v4",
		"region":           "us-east-1",
		"accessKeyId":      "ak-main-a",
		"secretAccesskey":  "sk-main-a",
	}, http.StatusOK, &saveMainA)
	if saveMainA["code"] != "200" {
		t.Fatalf("save main A failed: %#v", saveMainA)
	}
	dataMainA := saveMainA["data"].(map[string]any)
	wantMainA := filepath.Join(stageA, wire.ObjectStoreCacheSubdir, "main", dataMainA["id"].(string))
	if dataMainA["cachePath"] != wantMainA {
		t.Fatalf("main A cachePath=%q, want %q", dataMainA["cachePath"], wantMainA)
	}

	// 2. Child environment on Instance A inherits RootDeliveryOptions().ObjectStoreCacheRoot
	//    and isolates under stageA/object-store-cache/<childEnvID>/<id>.
	var childEnv struct {
		ID string `json:"id"`
	}
	clientA.req(http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name":      "对象存储子环境",
		"class":     "staging",
		"stageRoot": filepath.Join(t.TempDir(), "child-stage-root"),
	}, http.StatusCreated, &childEnv)
	clientA.req(http.MethodPost, "/api/v1/session/environment", map[string]any{
		"environmentId": childEnv.ID,
	}, http.StatusOK, nil)

	var saveChildA map[string]any
	clientA.req(http.MethodPost, wire.FoundationAPI+"obsconfig/save", map[string]any{
		"name":             "子环境存储A",
		"host":             "http://192.168.10.20:9000",
		"signatureVersion": "v4",
		"region":           "us-east-1",
		"accessKeyId":      "ak-child-a",
		"secretAccesskey":  "sk-child-a",
	}, http.StatusOK, &saveChildA)
	if saveChildA["code"] != "200" {
		t.Fatalf("save child A failed: %#v", saveChildA)
	}
	dataChildA := saveChildA["data"].(map[string]any)
	wantChildA := filepath.Join(stageA, wire.ObjectStoreCacheSubdir, childEnv.ID, dataChildA["id"].(string))
	if dataChildA["cachePath"] != wantChildA {
		t.Fatalf("child A cachePath=%q, want %q", dataChildA["cachePath"], wantChildA)
	}

	// 3. Canonical v1 integrations/object_store rejects caller-specified cachePath/cacheDir with 422,
	//    while normal save without cachePath succeeds.
	for _, key := range []string{"cachePath", "cache_path", "cacheDir", "cache_dir"} {
		clientA.req(http.MethodPut, "/api/v1/environments/"+childEnv.ID+"/integrations/object_store", map[string]any{
			"enabled": true,
			"config": map[string]any{
				"endpoint":         "http://192.168.10.20:9000",
				"bucket":           "env-bucket",
				"signatureVersion": "v4",
				key:                "/tmp/forbidden-cache",
			},
			"credentials": map[string]any{"accessKey": "ak", "secretKey": "sk"},
		}, http.StatusUnprocessableEntity, nil)
	}
	clientA.req(http.MethodPut, "/api/v1/environments/"+childEnv.ID+"/integrations/object_store", map[string]any{
		"enabled": true,
		"config": map[string]any{
			"endpoint":         "http://192.168.10.20:9000",
			"bucket":           "env-bucket",
			"signatureVersion": "v4",
		},
		"credentials": map[string]any{"accessKey": "ak", "secretKey": "sk"},
	}, http.StatusOK, nil)

	// 4. Independent Instance B (with different stageB data dir) derives strictly under stageB/object-store-cache/main/<id>.
	_, clientB := newObjStoreAppInstance(t, stageB)
	clientB.req(http.MethodPut, "/api/v1/system/settings/security", map[string]any{
		"outboundStrict":    true,
		"outboundAllowlist": []string{"192.168.10.20"},
	}, http.StatusOK, nil)

	var saveMainB map[string]any
	clientB.req(http.MethodPost, wire.FoundationAPI+"obsconfig/save", map[string]any{
		"name":             "主环境存储B",
		"host":             "http://192.168.10.20:9000",
		"signatureVersion": "v4",
		"region":           "us-east-1",
		"accessKeyId":      "ak-main-b",
		"secretAccesskey":  "sk-main-b",
	}, http.StatusOK, &saveMainB)
	if saveMainB["code"] != "200" {
		t.Fatalf("save main B failed: %#v", saveMainB)
	}
	dataMainB := saveMainB["data"].(map[string]any)
	wantMainB := filepath.Join(stageB, wire.ObjectStoreCacheSubdir, "main", dataMainB["id"].(string))
	if dataMainB["cachePath"] != wantMainB {
		t.Fatalf("main B cachePath=%q, want %q", dataMainB["cachePath"], wantMainB)
	}
}
