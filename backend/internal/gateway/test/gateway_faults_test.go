package gateway_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"unicode"

	"hiops/internal/gateway"
	"hiops/internal/httpx"
	"hiops/internal/testkit"
)

// Use only process-local handlers and a fake RoundTripper. These tests do
// not require the platform's outbound policy to allow a loopback upstream.
type gatewayFixture struct {
	db       *sql.DB
	mux      *http.ServeMux
	attempts int
}

const gatewayPrivateFault = "pq: SELECT private_marker FROM /private/fixture.sql"

func (f *gatewayFixture) RoundTrip(*http.Request) (*http.Response, error) {
	f.attempts++
	return nil, errors.New(gatewayPrivateFault)
}

func newGatewayFixture(t *testing.T) *gatewayFixture {
	t.Helper()
	f := &gatewayFixture{db: testkit.Environment(t), mux: http.NewServeMux()}
	testkit.AddAdmin(t, f.db, "admin")
	svc := gateway.NativeService{
		DB: f.db, Client: &http.Client{Transport: f},
		DefaultUpstreams: func(context.Context, string) map[string]*url.URL {
			return map[string]*url.URL{"demo68": {Scheme: "https", Host: "fixture.invalid"}}
		},
		ProjectAuth: func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool) {
			return httpx.Actor{ID: "admin", IsAdmin: true}, true
		},
	}
	svc.RegisterNativeRoutes(f.mux)
	return f
}

func (f *gatewayFixture) send(method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	return w
}

func TestGatewaySafeErrorsPostgres(t *testing.T) {
	h := newGatewayFixture(t)
	const root = "/api/v1/environments/main/gateway/"
	check := func(method, path, body string, want int) {
		t.Helper()
		w := h.send(method, root+path, body)
		var env struct {
			Error struct {
				Message string
				Details struct{ RequestID string }
			}
		}
		if want == 201 && w.Code == want {
			return
		}
		if w.Code != want || json.Unmarshal(w.Body.Bytes(), &env) != nil || !strings.ContainsFunc(env.Error.Message, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
			t.Errorf("%s status %d want %d or missing message", path, w.Code, want)
		}
		for _, x := range []string{"private_marker", "pq:", "SELECT", "/private/", "fixture.sql"} {
			if strings.Contains(w.Body.String(), x) {
				t.Errorf("%d leaked fault detail", want)
			}
		}
		if want == 500 && (env.Error.Details.RequestID == "" || env.Error.Details.RequestID != w.Header().Get(httpx.RequestIDHeader)) {
			t.Error("missing internal error request ID")
		}
		if want == 422 {
			assertG05Fields(t, w.Code, w.Body.Bytes(), nil, "body")
		}
	}
	exec := func(query string) {
		t.Helper()
		if _, err := h.db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	const router = `{"name":"router","urlType":"https","domainName":"example.invalid","isDefault":false}`
	check("POST", "routers", router, 201)
	check("POST", "routers", router, 409)
	exec(`ALTER TABLE gateway_rules RENAME TO private_marker`)
	check("POST", "routers", `{"name":"second","urlType":"https","domainName":"example.invalid","isDefault":false}`, 500)
	check("GET", "rules/not-present/monitor", "", 500)
	exec(`ALTER TABLE private_marker RENAME TO gateway_rules`)
	exec(`INSERT INTO gateway_rules(id,environment_id,rule_kind,name,upstream_alias,method,fixed_path)
 VALUES('fault','main','api','故障样例','demo68','GET','/sample')`)
	check("GET", "invoke/fault", "", 502)
	if h.attempts != 1 {
		t.Fatal("expected only synthetic transport")
	}
}
