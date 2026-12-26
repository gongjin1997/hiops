package environment_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/app"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/outbound"
	"hiops/internal/software"
	"hiops/internal/testkit"
)

type objStoreEnvTestClient struct {
	t      *testing.T
	db     *sql.DB
	http   *httptest.Server
	cookie *http.Cookie
	csrf   *http.Cookie
}

func newObjStoreAppInstance(t *testing.T) *objStoreEnvTestClient {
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
		SoftwareStageDir: t.TempDir(),
		Delivery:         wire.Options{CredentialKey: strings.Repeat("5e", 32)},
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

	ts := httptest.NewServer(srv.Handler(nil))
	t.Cleanup(ts.Close)

	c := &objStoreEnvTestClient{t: t, db: db, http: ts}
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
	return c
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

// 对象存储的本地缓存目录由平台定，谁都不能指定：指定了就是 422。
func TestObjectStoreRefusesCacheDirectoryPostgres(t *testing.T) {
	c := newObjStoreAppInstance(t)
	c.req(http.MethodPut, "/api/v1/system/settings/security", map[string]any{
		"outboundStrict":    true,
		"outboundAllowlist": []string{"192.168.10.20"},
	}, http.StatusOK, nil)
	save := func(extra map[string]any, status int) {
		t.Helper()
		config := map[string]any{"endpoint": "http://192.168.10.20:9000", "bucket": "env-bucket", "signatureVersion": "v4"}
		for key, value := range extra {
			config[key] = value
		}
		c.req(http.MethodPut, "/api/v1/environments/main/integrations/object_store", map[string]any{
			"enabled": true, "config": config, "credentials": map[string]any{"accessKey": "ak", "secretKey": "sk"},
		}, status, nil)
	}
	for _, key := range []string{"cachePath", "cache_path", "cacheDir", "cache_dir"} {
		save(map[string]any{key: "/tmp/forbidden-cache"}, http.StatusUnprocessableEntity)
	}
	save(nil, http.StatusOK)
}
