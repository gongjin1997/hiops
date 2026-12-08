package app

import (
	"hiops/internal/httpx"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/delivery"
)

func TestEnvironmentRegistrySettingsPostgres(t *testing.T) {
	db := environmentTestDB(t)
	const key = "1616161616161616161616161616161616161616161616161616161616161616"
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, Delivery: delivery.Options{CredentialKey: key, KittingRegistryURL: "https://installation.invalid", KittingRegistryNamespace: "legacy", KittingRegistryAuth: "{}"}})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)
	login := identityRequest(t, h, "POST", testNativeAPI+"/login", map[string]string{"username": "admin", "password": testEnvironmentPassword}, nil, 200, nil).Result().Cookies()[0]
	create := func(name string) string {
		t.Helper()
		var v systemEnvironmentView
		identityRequest(t, h, "POST", testSystemEnvironments, map[string]any{"name": name}, login, 201, &v)
		return v.ID
	}
	a, b := create("仓库独立 A"), create("仓库独立 B")
	path := func(env string) string { return testSystemEnvironments + "/" + env + "/registry" }
	var view registrySettingsView
	identityRequest(t, h, "GET", path("main"), nil, login, 200, &view)
	if view.Source != "installation" {
		t.Fatal("installation configuration not preserved")
	}
	identityRequest(t, h, "GET", path(a), nil, login, 200, &view)
	if view.Source != "unset" {
		t.Fatal("new environment reused installation configuration")
	}
	target := map[string]any{"url": "https://registry.invalid", "namespace": "release", "mode": "basic", "revision": 0, "credentials": map[string]string{"username": "fixture-one", "password": "registry-fixture-secret"}}
	put := func(env string, status int) {
		t.Helper()
		w := identityRequest(t, h, "PUT", path(env), target, login, status, &view)
		if strings.Contains(w.Body.String(), "registry-fixture-secret") || strings.Contains(w.Body.String(), "fixture-one") {
			t.Fatal("credentials returned from settings API")
		}
	}
	put(a, 200)
	if view.Revision != 1 || !view.HasCredentials {
		t.Fatal(view)
	}
	put(a, 409)
	target["revision"] = 1
	delete(target, "credentials")
	target["namespace"] = "other"
	put(a, 422)
	target["namespace"] = "release"
	target["tokenRealm"] = "https://token.invalid/exchange"
	put(a, 422)
	target["tokenRealm"] = ""
	target["url"] = "https://different.invalid"
	put(a, 422)
	target["url"] = "https://registry.invalid"
	put(a, 200)
	if view.Revision != 2 {
		t.Fatal(view)
	}
	identityRequest(t, h, "GET", path(a), nil, nil, 401, nil)
	runtime := func(env string, credentialKey string) delivery.EnvironmentRegistry {
		t.Helper()
		child := &Server{legacyRoot: s, options: Options{LegacyProject: env, Delivery: delivery.Options{CredentialKey: credentialKey}}}
		tx, err := db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		result, err := child.registryDeliveryOptions().ResolveRegistry(t.Context(), tx)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	first := runtime(a, key)
	secret, err := first.Credentials(first.Target)
	if err != nil || !strings.Contains(secret, "registry-fixture-secret") {
		t.Fatal("same scope lookup failed", err)
	}
	wrong := first.Target
	wrong.Namespace = "other"
	secret, err = first.Credentials(wrong)
	if err != nil || secret != "" {
		t.Fatal("a different namespace received a credential")
	}
	second := runtime(b, key)
	if second.Credentials != nil || second.Target.URL != "" {
		t.Fatal("new environment received other registry's configuration")
	}
	wrongKey := runtime(a, strings.Repeat("29", 32))
	if secret, err := wrongKey.Credentials(wrongKey.Target); err == nil || secret != "" {
		t.Fatal("wrong key did not fail closed")
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM audit_events WHERE project_id=$1 AND action='environment.registry.update'`, a).Scan(&n); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	target["revision"], target["mode"] = 2, "anonymous"
	put(a, 200)
	if view.HasCredentials {
		t.Fatal("anonymous mode retained credentials")
	}

	statuses := make(chan int, 2)
	for range 2 {
		go func() {
			request := httptest.NewRequest(http.MethodPut, path(b), strings.NewReader(`{"url":"https://registry.invalid","namespace":"test","mode":"anonymous","revision":0}`))
			request.Header.Set("Content-Type", "application/json")
			request.AddCookie(login)
			response := httptest.NewRecorder()
			h.ServeHTTP(response, request)
			statuses <- response.Code
		}()
	}
	firstStatus, secondStatus := <-statuses, <-statuses
	if !(firstStatus == 200 && secondStatus == 409 || firstStatus == 409 && secondStatus == 200) {
		t.Fatal("concurrent first registration did not reject the stale revision", firstStatus, secondStatus)
	}
}

func TestInstalledRegistryOmitsInvalidCredentialBearingURL(t *testing.T) {
	server := &Server{options: Options{Delivery: delivery.Options{
		KittingRegistryURL:       "https://accidental-user:fixture-secret@invalid.example",
		KittingRegistryNamespace: "legacy",
	}}}
	if got := server.installedRegistry(server.legacyProject()); got.Source != "unset" || got.URL != "" {
		t.Fatal("installation settings exposed an invalid credential-bearing URL")
	}
}

func TestRegistryCredentialsModes(t *testing.T) {
	for _, tc := range []struct {
		mode  string
		value registrySecret
	}{
		{"anonymous", registrySecret{}},
		{"basic", registrySecret{Username: "test", Password: "sample"}},
		{"bearer", registrySecret{Token: "test-token"}},
		{httpx.LegacyRegistryAuthSigned, registrySecret{RegionalProject: "test-region", AccessKey: "sample-ak", SecretKey: "sample-sk"}},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			if _, err := registryCredentialsWire(registryConfiguration{URL: "https://registry.invalid", Namespace: "release", TokenRealm: "https://auth.invalid/v2/token", Mode: tc.mode}, tc.value); err != nil {
				t.Fatal(err)
			}
		})
	}
}
