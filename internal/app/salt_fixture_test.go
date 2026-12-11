package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

type lifecycleDBFixture struct {
	t       *testing.T
	server  *Server
	handler http.Handler
	cookie  *http.Cookie
	actor   string
}

func newLifecycleDBFixture(t *testing.T) *lifecycleDBFixture {
	t.Helper()
	s, h := projectionServer(t, Options{LegacyAppID: "salt-fixture-app"})
	f := &lifecycleDBFixture{t: t, server: s, handler: h, cookie: loginProjectionUser(t, h, "admin")}
	identity, err := s.IAMService().SessionActor(f.browser())
	if err != nil {
		t.Fatal(err)
	}
	f.actor = identity.ID
	return f
}

func (f *lifecycleDBFixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := mainEnvDB(f.t, f.server).ExecContext(f.t.Context(), query, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *lifecycleDBFixture) envServer() *Server {
	f.t.Helper()
	scope, err := f.server.legacyEnvironment(f.t.Context(), f.server.LegacyProject())
	if err != nil {
		f.t.Fatal(err)
	}
	return scope.server
}

func (f *lifecycleDBFixture) browser() *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/salt-request", nil).WithContext(f.t.Context())
	r.AddCookie(f.cookie)
	r.SetPathValue("project", "main")
	r.Header.Set("ops-appid", f.server.LegacyAppID())
	r.Header.Set("userid", f.actor)
	r.Header.Set("Prefer", "respond-async")
	return r
}
