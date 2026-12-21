package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"hiops/internal/delivery/wire"
	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/web"
)

func TestPublishedPageEnvironmentRemainsAuthorized(t *testing.T) {
	server, _ := projectionServer(t, Options{})
	handler := historicalHandler(t, server, web.Handler())
	admin := loginProjectionUser(t, handler, "admin")
	alpha := createProjectionEnvironment(t, handler, admin, "原页甲")
	beta := createProjectionEnvironment(t, handler, admin, "原页乙")
	reader := grantProjectionUser(t, handler, admin, alpha, "scope-reader", "viewer")
	identityRequest(t, handler, "PUT", testSystemEnvironments+"/"+beta+"/members/"+reader.ID, httpx.PortalInput{"role": "operator"}, admin, 200, nil)
	session := loginProjectionUser(t, handler, reader.Username)
	identityRequest(t, handler, "POST", testNativeAPI+"/session/environment", httpx.PortalInput{"environmentId": beta}, session, 200, nil)

	const origin = "https:/" + httpx.LegacyPrefix + ".invalid"
	ref := origin + httpx.LegacyPrefix + "/cmdb/?viewEnvironment=" + url.QueryEscape(alpha)
	request := func(path string, cookie *http.Cookie, referrer, id string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("GET", origin+path, nil)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		if referrer != "" {
			r.Header.Set("Referer", referrer)
		}
		if id != "" {
			r.Header.Set("X-HiOPS-Environment", id)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s HTTP %d, want %d", path, w.Code, status)
		}
		return w
	}
	profile := originalSystem + "/login"
	for _, tc := range []struct{ label, path, referrer, header, want string }{
		{"session default", profile, "", "", beta},
		{"AJAX without referrer", profile, "", alpha, alpha},
		{"direct download", profile, ref, "", alpha},
		{"explicit link", profile + "?viewEnvironment=" + alpha, "", "", alpha},
		{"a management target is independent", profile, origin + httpx.LegacyPrefix + "/systemcfg/?environment=" + alpha, "", beta},
		{"unrelated referrer", profile, "https://other.invalid" + httpx.LegacyPrefix + "/cmdb/?viewEnvironment=" + alpha, "", beta},
	} {
		t.Run(tc.label, func(t *testing.T) {
			w := request(tc.path, session, tc.referrer, tc.header, 200)
			var out struct {
				Apps map[string]any `json:"appids"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || len(out.Apps) != 1 || out.Apps[tc.want] == nil {
				t.Fatalf("expected only %s, got %v (%v)", tc.want, out.Apps, err)
			}
		})
	}
	request(profile, nil, ref, alpha, 401)
	request(profile+"?viewEnvironment="+beta, session, "", alpha, 403)
	request(profile+"?viewEnvironment=&viewEnvironment="+beta, session, "", "", 403)
	request(profile+"?viewEnvironment=", session, "", "", 403)
	request(profile+"?viewEnvironment=%zz", session, "", "", 403)
	request(profile+"?viewEnvironment=%00", session, "", "", 403)
	request(profile+"?viewEnvironment=%ff", session, "", "", 403)
	// The other tab's operator role cannot authorize this tab's viewer.
	input := httpx.PortalInput{"name": "scoped-environment", "version": "1.0", "type": "deploy"}
	identityRequest(t, handler, "POST", wire.Prefix+"?viewEnvironment="+alpha, input, session, 403, nil)
	var saved struct{ Code string }
	identityRequest(t, handler, "POST", wire.Prefix+"?viewEnvironment="+beta, input, session, 200, &saved)
	if saved.Code != "200" {
		t.Fatal("authorized environment could not create the project", saved.Code)
	}
	identityRequest(t, handler, "DELETE", testSystemEnvironments+"/"+alpha+"/members/"+reader.ID, nil, admin, 200, nil)
	request(profile, session, ref, "", 403)
	request(profile, session, "", alpha, 403)
	unavailable := request(httpx.LegacyPrefix+"/cmdb/?viewEnvironment="+alpha, session, "", "", 403)
	if !strings.Contains(unavailable.Body.String(), "返回运维门户") {
		t.Fatal("missing recovery navigation for a revoked bookmark")
	}
	request(profile, session, "", "", 200)
}

func TestPageSelectorPreservesOriginalQuery(t *testing.T) {
	r := httptest.NewRequest("GET", httpx.LegacyPrefix+"/cmdb/api/log?q=a+b&q=a%20c&view%45nvironment=alpha&x=%2f&flag", nil)
	environment.RemovePageSelector(r)
	if r.URL.RawQuery != "q=a+b&q=a%20c&x=%2f&flag" || r.RequestURI != r.URL.RequestURI() {
		t.Fatal("business query changed", r.RequestURI)
	}
}
