package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/node/salt"
)

func TestRegisteredMasterSearchCredentialsAndStatus(t *testing.T) {
	db := environmentTestDB(t)
	srv, e := New(context.Background(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL"), Delivery: wire.Options{CredentialKey: strings.Repeat("24", 32)}})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { closeProjectionScopes(srv) })
	h := historicalHandler(t, srv, nil)
	admin := loginProjectionUser(t, h, "admin")
	user := grantProjectionUser(t, h, admin, "main", "ordinary-reader", "viewer")
	viewer := loginProjectionUser(t, h, user.Username)
	var attempts, redirects atomic.Int32
	var deny atomic.Bool
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { redirects.Add(1); w.WriteHeader(200) }))
	defer foreign.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		var body map[string]string
		if r.Method != "POST" || r.URL.Path != "/login" || r.Header.Get("requstIp") != "127.0.0.1" || json.NewDecoder(r.Body).Decode(&body) != nil || body["eauth"] != "pam" || body["username"] != "salt_api" || body["password"] != "fixture-master-password" {
			w.WriteHeader(401)
			return
		}
		if deny.Load() {
			http.Redirect(w, r, foreign.URL, http.StatusTemporaryRedirect)
			return
		}
		w.WriteHeader(200)
	}))
	defer server.Close()
	const prefix = salt.MasterConfigPath
	hit := func(method, path string, body any, cookie *http.Cookie, want int) map[string]any {
		t.Helper()
		var result map[string]any
		if want == 403 {
			identityRequest(t, h, method, prefix+path, body, cookie, want, nil)
			return nil
		}
		w := identityRequest(t, h, method, prefix+path, body, cookie, want, &result)
		if bytes.Contains(w.Body.Bytes(), []byte("fixture-master-password")) {
			t.Fatal("credential returned")
		}
		return result
	}
	newID := hit("POST", "/saveSaltMaster", httpx.PortalInput{"masterIp": "127.0.0.1", "masterApi": server.URL, "password": "fixture-master-password", "securityArea": "internal"}, admin, 200)
	if newID["code"] != "200" {
		t.Fatal(newID)
	}
	row := newID["data"].(map[string]any)
	id := row["id"]
	if row["password"] != "********" || row["status"] != "fail" {
		t.Fatal(row)
	}
	if denied := hit("POST", "/saveSaltMaster", httpx.PortalInput{"masterIp": "127.0.0.1", "masterApi": server.URL, "password": "fixture-master-password"}, admin, 200); denied["code"] == "200" {
		t.Fatal("duplicate")
	}
	hit("POST", "/scanMaster", httpx.PortalInput{"ids": []any{id}}, viewer, 403)
	page := hit("POST", "/search", httpx.PortalInput{"withoutScan": 1, "pageSize": 3, "securityArea": "internal"}, admin, 200)
	if page["total"] != float64(1) || attempts.Load() != 0 {
		t.Fatal(page)
	}
	page = hit("POST", "/search", httpx.PortalInput{"ids": []any{id}, "masterIp": "127.0.0.1"}, admin, 200)
	if page["list"].([]any)[0].(map[string]any)["runningStatus"] != "ok" || attempts.Load() != 1 {
		t.Fatal(page)
	}
	deny.Store(true)
	hit("POST", "/scanMaster", httpx.PortalInput{"ids": []any{id}}, admin, 200)
	if redirects.Load() != 0 {
		t.Fatal("registered credential forwarded from fixed endpoint")
	}
	if page := hit("POST", "/search", httpx.PortalInput{"withoutScan": 1, "status": "fail"}, admin, 200); page["total"] != float64(1) {
		t.Fatal(page)
	}
	if result := hit("PUT", "/edit", httpx.PortalInput{"id": id, "masterApi": foreign.URL, "password": "********"}, admin, 200); result["status"] == "0000" {
		t.Fatal("preserved secret rebound")
	}
	if result := hit("PUT", "/edit", httpx.PortalInput{"id": id, "description": "updated", "password": "********"}, admin, 200); result["code"] != "200" {
		t.Fatal(result)
	}
	var encrypted []byte
	if e := mainEnvDB(t, srv).QueryRow("SELECT secret FROM node_salt_masters WHERE id=$1", id).Scan(&encrypted); e != nil || len(encrypted) == 0 || bytes.Contains(encrypted, []byte("fixture-master-password")) {
		t.Fatal("credential stored incorrectly", e)
	}
	other := createProjectionEnvironment(t, h, admin, "独立主节点环境")
	identityRequest(t, h, "POST", testNativeAPI+"/session/environment", httpx.PortalInput{"environmentId": other}, admin, 200, nil)
	if page := hit("POST", "/search", httpx.PortalInput{}, admin, 200); page["total"] != float64(0) || attempts.Load() != 2 {
		t.Fatal("cross-environment master", page)
	}
	defer srv.scopes[other].db.Close()
	identityRequest(t, h, "POST", testNativeAPI+"/session/environment", httpx.PortalInput{"environmentId": "main"}, admin, 200, nil)
	if out := hit("DELETE", "", httpx.PortalInput{"id": id}, admin, 200); out["code"] != "200" {
		t.Fatal(out)
	}
	if page := hit("POST", "/search", httpx.PortalInput{"withoutScan": 1}, admin, 200); page["total"] != float64(0) {
		t.Fatal(page)
	}
}
