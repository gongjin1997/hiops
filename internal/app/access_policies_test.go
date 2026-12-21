package app

import (
	"context"
	"net/http"
	"os"
	"testing"

	"hiops/internal/configcenter"
	"hiops/internal/httpx"
)

// TestEnvironmentBusinessAccessPolicies verifies Z3/Z7: legacy business access policy
// endpoints are retired (404), and environment member levels govern read/write access directly.
func TestEnvironmentBusinessAccessPolicies(t *testing.T) {
	db := environmentTestDB(t)
	s, err := New(context.Background(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeProjectionScopes(s) })
	h := historicalHandler(t, s, nil)
	login := func(name string) *http.Cookie {
		return identityRequest(t, h, "POST", testNativeAPI+"/login", httpx.PortalInput{"username": name, "password": testEnvironmentPassword}, nil, 200, nil).Result().Cookies()[0]
	}
	admin := login("admin")
	account := grantProjectionUser(t, h, admin, "main", "rule-reader", "viewer")
	viewer := login(account.Username)

	const base = originalSystem + "/"
	const pinned = testSystemEnvironments + "/main/policies/"
	for _, retired := range []struct{ method, path string }{
		{"POST", base + "rolesmanager"},
		{"GET", base + "rolesmanager"},
		{"POST", base + "permmanager"},
		{"POST", base + "authManager/add"},
		{"GET", pinned + "rolesmanager"},
		{"POST", pinned + "rolesmanager"},
		{"POST", pinned + "authManager/add"},
		{"POST", pinned + "projectAuth"},
	} {
		identityRequest(t, h, retired.method, retired.path, httpx.PortalInput{}, admin, 404, nil)
	}

	// Environment viewer reads dictionary (200) and cannot write it (403).
	uri := configcenter.DictionaryPath
	identityRequest(t, h, "GET", uri, nil, viewer, 200, nil)
	identityRequest(t, h, "POST", uri, httpx.PortalInput{"dicCode": "bad", "dicName": "bad"}, viewer, 403, nil)
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/runtime/routerManage/list", httpx.PortalInput{}, viewer, 200, nil)
}
