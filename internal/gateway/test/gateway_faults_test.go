package gateway_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"unicode"

	"hiops/internal/gateway"
	"hiops/internal/httpx"
	"hiops/internal/testkit"

	"github.com/lib/pq"
)

// Use only process-local handlers and a fake RoundTripper. These tests do
// not require the platform's outbound policy to allow a loopback upstream.
type gatewayFixture struct {
	db       *sql.DB
	mux      *http.ServeMux
	fault    error
	attempts int
}

const gatewayPrivateFault = "pq: SELECT private_marker FROM /private/fixture.sql"

func (f *gatewayFixture) RoundTrip(*http.Request) (*http.Response, error) {
	f.attempts++
	return nil, errors.New(gatewayPrivateFault)
}

func newGatewayFixture(t *testing.T) *gatewayFixture {
	t.Helper()
	f := &gatewayFixture{db: testkit.Postgres(t), mux: http.NewServeMux()}
	if _, err := f.db.Exec(gateway.Schema + gateway.ManageSchema + gateway.DispatchSchema + gateway.RequestInfoSchema + gateway.UnifiedGatewayEnvSchema + `CREATE TABLE env_environments(id text PRIMARY KEY);
 CREATE TABLE iam_users(id text PRIMARY KEY,is_admin boolean,account_status text);
 CREATE TABLE iam_memberships(project_id text,user_id text,role text);
 INSERT INTO env_environments VALUES ('main');
 INSERT INTO iam_users VALUES ('admin',true,'active')`); err != nil {
		t.Fatal(err)
	}
	svc := gateway.NativeService{
		DB: f.db, Client: &http.Client{Transport: f},
		DefaultUpstreams: func(context.Context, string) map[string]*url.URL {
			return map[string]*url.URL{"demo68": {Scheme: "https", Host: "fixture.invalid"}}
		},
		ProjectAuth: func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool) {
			return httpx.Actor{ID: "admin", IsAdmin: true}, true
		},
		WithEnvTx: func(_ context.Context, _ *sql.Tx, env string, _ bool, fn func(string) error) error {
			if f.fault != nil {
				return f.fault
			}
			return fn(env)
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
	for _, c := range []struct {
		err  error
		code int
	}{
		{fmt.Errorf("%s: %w", gatewayPrivateFault, gateway.ErrUpstreamInUse), 409},
		{fmt.Errorf("%s: %w", gatewayPrivateFault, gateway.ErrUpstreamInvalid), 422},
		{&pq.Error{Code: "23505", Message: gatewayPrivateFault}, 409},
		{&pq.Error{Code: "23503", Message: gatewayPrivateFault}, 422},
		{&pq.Error{Code: "23514", Message: gatewayPrivateFault}, 422},
		{errors.New(gatewayPrivateFault), 500},
	} {
		h.fault = c.err
		check("POST", "routers", `{"name":"router","urlType":"https","domainName":"example.invalid","isDefault":false}`, c.code)
	}
	check("GET", "rules/not-present/monitor", "", 500)
	h.fault = nil
	if _, err := h.db.Exec(`INSERT INTO gateway_rules(id,project_id,rule_kind,name,upstream_alias,method,fixed_path)
 VALUES('fault','main','api','故障样例','demo68','GET','/sample')`); err != nil {
		t.Fatal(err)
	}
	check("GET", "invoke/fault", "", 502)
	if h.attempts != 1 {
		t.Fatal("expected only synthetic transport")
	}
}
