package app

import (
	"database/sql"
	"errors"
	"net/http/httptest"
	"net/url"

	"testing"

	"hiops/internal/delivery/wire"
	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/web"
)

func TestPublishedPageEnvironmentRemainsAuthorized(t *testing.T) {
	server, _ := projectionServer(t, Options{})
	handler := server.Handler(web.Handler())
	admin := loginProjectionUser(t, handler, "admin")
	alpha := createProjectionEnvironment(t, handler, admin, "原页甲")
	beta := createProjectionEnvironment(t, handler, admin, "原页乙")
	reader := grantProjectionUser(t, handler, admin, alpha, "scope-reader", "viewer")
	identityRequest(t, handler, "PUT", testSystemEnvironments+"/"+beta+"/members/"+reader.ID, httpx.PortalInput{"role": "operator"}, admin, 200, nil)
	session := loginProjectionUser(t, handler, reader.Username)
	identityRequest(t, handler, "POST", testNativeAPI+"/session/environment", httpx.PortalInput{"environmentId": beta}, session, 200, nil)

	const origin = "https:/" + httpx.LegacyPrefix + ".invalid"
	ref := origin + httpx.LegacyPrefix + "/cmdb/?viewEnvironment=" + url.QueryEscape(alpha)
	// Preserve historical selector parsing without reconstructing a portal login response.
	scope := func(path, referrer, header string) (string, error) {
		r := httptest.NewRequest("GET", origin+path, nil)
		r.AddCookie(session)
		if referrer != "" {
			r.Header.Set("Referer", referrer)
		}
		if header != "" {
			r.Header.Set(httpx.CanonicalEnvHeader, header)
		}
		selected, err := server.EnvironmentService().BusinessEnvironment(r, reader.ID)
		return selected.ID, err
	}
	profile := originalSystem + "/login"
	identityRequest(t, handler, "GET", profile, nil, session, 404, nil)
	identityRequest(t, handler, "GET", testNativeAPI+"/environments/"+alpha+"/hosts", nil, nil, 401, nil)
	for _, tc := range []struct{ label, path, referrer, header, want string }{
		{"session default", profile, "", "", beta},
		{"AJAX without referrer", profile, "", alpha, alpha},
		{"direct download", profile, ref, "", alpha},
		{"explicit link", profile + "?viewEnvironment=" + alpha, "", "", alpha},
		{"a management target is independent", profile, origin + httpx.LegacyPrefix + "/systemcfg/?environment=" + alpha, "", beta},
		{"unrelated referrer", profile, "https://other.invalid" + httpx.LegacyPrefix + "/cmdb/?viewEnvironment=" + alpha, "", beta},
	} {
		t.Run(tc.label, func(t *testing.T) {
			selected, err := scope(tc.path, tc.referrer, tc.header)
			if err != nil || selected != tc.want {
				t.Fatalf("scope %q want %q: %v", selected, tc.want, err)
			}
			identityRequest(t, handler, "GET", testNativeAPI+"/environments/"+selected+"/hosts", nil, session, 200, nil)
		})
	}
	invalid := func(path, referrer, header string) {
		t.Helper()
		if _, err := scope(path, referrer, header); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("unexpectedly resolved scope %q: %v", path, err)
		}
	}
	invalid(profile+"?viewEnvironment="+beta, "", alpha)
	for _, tail := range []string{"&viewEnvironment=" + beta, "", "%zz", "%00", "%ff"} {
		invalid(profile+"?viewEnvironment="+tail, "", "")
	}
	// The other tab's operator role cannot authorize this tab's viewer.
	history := historicalHandler(t, server)
	input := httpx.PortalInput{"name": "scoped-environment", "version": "1.0", "type": "deploy"}
	identityRequest(t, history, "POST", wire.Prefix+"?viewEnvironment="+alpha, input, session, 403, nil)
	var saved struct{ Code string }
	identityRequest(t, history, "POST", wire.Prefix+"?viewEnvironment="+beta, input, session, 200, &saved)
	if saved.Code != "200" {
		t.Fatal("authorized environment could not create the project", saved.Code)
	}
	identityRequest(t, handler, "DELETE", testSystemEnvironments+"/"+alpha+"/members/"+reader.ID, nil, admin, 200, nil)
	invalid(profile, ref, "")
	invalid(profile, "", alpha)
	identityRequest(t, handler, "GET", testNativeAPI+"/environments/"+alpha+"/hosts", nil, session, 404, nil)
	identityRequest(t, handler, "GET", httpx.LegacyPrefix+"/cmdb/?viewEnvironment="+alpha, nil, session, 404, nil)
	// The console remains available for recovery, without falling back to a different environment.
	identityRequest(t, handler, "GET", "/console", nil, session, 200, nil)
	if selected, err := scope(profile, "", ""); err != nil || selected != beta {
		t.Fatalf("session environment changed after revocation: %s, %v", selected, err)
	}
	identityRequest(t, handler, "GET", testNativeAPI+"/environments/"+beta+"/hosts", nil, session, 200, nil)
}

func TestPageSelectorPreservesOriginalQuery(t *testing.T) {
	r := httptest.NewRequest("GET", httpx.LegacyPrefix+"/cmdb/api/log?q=a+b&q=a%20c&view%45nvironment=alpha&x=%2f&flag", nil)
	environment.RemovePageSelector(r)
	if r.URL.RawQuery != "q=a+b&q=a%20c&x=%2f&flag" || r.RequestURI != r.URL.RequestURI() {
		t.Fatal("business query changed", r.RequestURI)
	}
}
