package gateway_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode"

	"github.com/lib/pq"
	"hiops/internal/gateway"
	"hiops/internal/httpx"
)

type offlineGatewayFailure struct{}

const gatewayPrivateFault = "pq: SELECT private_marker FROM /private/fixture.sql"

func (offlineGatewayFailure) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New(gatewayPrivateFault)
}

func TestGatewaySafeErrorsPostgres(t *testing.T) {
	h := newP612Harness(t)
	var fault error
	svc := gateway.NativeService{
		DB: h.db, Client: &http.Client{Transport: offlineGatewayFailure{}},
		ProjectAuth: func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool) {
			return httpx.Actor{ID: "admin", IsAdmin: true}, true
		},
		WithEnvTx: func(_ context.Context, _ *sql.Tx, env string, _ bool, fn func(string) error) error {
			if fault != nil {
				return fault
			}
			return fn(env)
		},
	}
	mux := http.NewServeMux()
	svc.RegisterNativeRoutes(mux)
	const root = "/api/v1/environments/main/gateway/"
	check := func(method, path, body string, want int) {
		t.Helper()
		r := httptest.NewRequest(method, root+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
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
		fault = c.err
		check("POST", "routers", `{"name":"router","urlType":"https","domainName":"example.invalid","isDefault":false}`, c.code)
	}
	check("GET", "rules/not-present/monitor", "", 500)
	fault = nil
	if _, err := h.db.Exec(`INSERT INTO gateway_rules(id,project_id,rule_kind,name,upstream_alias,method,fixed_path)
 VALUES('fault','main','api','故障样例','demo68','GET','/sample')`); err != nil {
		t.Fatal(err)
	}
	check("GET", "invoke/fault", "", 502)
	if h.hitCount() != 0 {
		t.Fatal("expected only synthetic transport")
	}
}
