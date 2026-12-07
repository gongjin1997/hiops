package legacyappmodel

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRuntimeGlobalParameterWireContract(t *testing.T) {
	var writes atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writes.Add(1)
		if r.Method != http.MethodPut || r.URL.Path != "/registered/runtime" || r.Header.Get("appKey") != "configured-op" ||
			r.Header.Get("appid") != "service-app" || r.Header.Get("userid") != "admin" ||
			r.Header.Get("Authorization") != "configured-fixture" {
			t.Error("configuration write did not use its registered request identity")
		}
		var body document
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error("invalid provider request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if body.string("appid") != "external-app" || body["description"] != "" || body["encrypt"] != false || body["value"] != "" {
			t.Error("wrong target scope or explicit empty arguments")
		}
		switch body.string("key") {
		case "positive":
			_, _ = w.Write([]byte(`{"data":"SuCcEsS"}`))
		case "denied":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"fixture-private-response"}`))
		case "business-denied":
			_, _ = w.Write([]byte(`{"data":"fail","message":"fixture-private-response"}`))
		case "accepted":
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"data":"success"}`))
		case "upstream-failed":
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"data":"success"}`))
		case "ambiguous":
			_, _ = w.Write([]byte(`{"data":{"data":"success"}}`))
		case "contradictory":
			_, _ = w.Write([]byte(`{"data":"success","success":false}`))
		case "redirect":
			w.Header().Set("Location", "/unregistered")
			w.WriteHeader(http.StatusTemporaryRedirect)
		case "duplicates":
			_, _ = w.Write([]byte(`{"data":"success","data":"fail"}`))
		case "disconnected":
			c, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error("could not close fixture connection")
				return
			}
			c.Close()
		default:
			t.Error("unexpected request to Runtime fixture")
		}
	}))
	defer upstream.Close()
	cfg := RuntimeGlobalParameterConfig{Endpoint: upstream.URL + "/registered/runtime",
		Method: http.MethodPut, LocalApp: "local-app", TargetApp: "external-app", ProviderApp: "service-app",
		SetKey: "configured-op", Authorization: "configured-fixture"}
	binding, err := NewRuntimeGlobalParameterProvider("east", cfg, upstream.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	var p *Provider
	p = p.WithRuntimeGlobalParameterProvider(binding)
	scope := p.RuntimeGlobalParameterBinding(cfg.LocalApp)
	if scope == "" || !p.RuntimeGlobalParameterTargetAllowed(cfg.LocalApp, "") ||
		!p.RuntimeGlobalParameterTargetAllowed(cfg.LocalApp, cfg.LocalApp) ||
		!p.RuntimeGlobalParameterTargetAllowed(cfg.LocalApp, cfg.TargetApp) ||
		p.RuntimeGlobalParameterTargetAllowed(cfg.LocalApp, "other") ||
		p.RuntimeGlobalParameterTargetAllowed(cfg.TargetApp, cfg.TargetApp) {
		t.Fatal("incorrect registration or alias authority")
	}
	west, err := NewRuntimeGlobalParameterProvider("west", cfg, upstream.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	if west.scope == scope {
		t.Fatal("identical target settings should still bind the environment")
	}
	for _, sameTarget := range []string{"", west.scope} {
		if got, err := p.SetRuntimeGlobalParameter(t.Context(), cfg.LocalApp, sameTarget, RuntimeGlobalParameter{Key: "positive"}); got != RuntimeWriteRejected || err == nil {
			t.Fatalf("invalid binding result %q, error %t", got, err != nil)
		}
	}
	if writes.Load() != 0 {
		t.Fatal("invalid binding reached the network")
	}
	empty, encrypt := "", false
	for _, tc := range []struct {
		key  string
		want RuntimeWriteOutcome
	}{
		{"positive", RuntimeWriteSuccess}, {"denied", RuntimeWriteRejected}, {"business-denied", RuntimeWriteRejected},
		{"accepted", RuntimeWriteUnknown}, {"upstream-failed", RuntimeWriteUnknown}, {"ambiguous", RuntimeWriteUnknown},
		{"contradictory", RuntimeWriteUnknown}, {"redirect", RuntimeWriteUnknown}, {"duplicates", RuntimeWriteUnknown},
		{"disconnected", RuntimeWriteUnknown},
	} {
		t.Run(tc.key, func(t *testing.T) {
			before := writes.Load()
			input := RuntimeGlobalParameter{Key: tc.key, Description: &empty, Encrypt: &encrypt, Value: &empty}
			got, err := p.SetRuntimeGlobalParameter(t.Context(), cfg.LocalApp, scope, input)
			if got != tc.want || (err == nil) != (got == RuntimeWriteSuccess) || writes.Load() != before+1 {
				t.Fatalf("unexpected outcome %q with error %t and request count %d", got, err != nil, writes.Load()-before)
			}
			if err != nil && strings.Contains(err.Error(), "fixture-private") {
				t.Fatal("provider response text escaped the connector")
			}
		})
	}
}

func TestRuntimeGlobalParameterIAM(t *testing.T) {
	var tokenIssued atomic.Bool
	var writes atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("appid") != "service-app" {
			t.Error("wrong gateway method or identity")
		}
		var body document
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error("invalid Runtime request")
		}
		switch r.Header.Get("appKey") {
		case "login-operation":
			fields := objectField(body, "data")
			attributes := objectField(fields, "attributes")
			if r.Header.Get("userid") != "createService" || r.Header.Get("authorization") != "" ||
				fields.string("type") != "JWT-Token" || attributes.string("method") != "CREATE" ||
				attributes.string("project") != "service-app" || attributes.string("enterprise") != "registered-enterprise" ||
				attributes.string("account") != "registered-account" || attributes.string("secret") != "registered-fixture" {
				t.Error("IAM request was not built exclusively from the registration")
			}
			if tokenIssued.Load() {
				_, _ = w.Write([]byte(`{"access_token":"issued-fixture"}`))
			}
		case "set-operation":
			writes.Add(1)
			if r.Header.Get("authorization") != "issued-fixture" || r.Header.Get("userid") != "admin" ||
				len(body) != 2 || body.string("appid") != "external-app" || body.string("key") != "host-list" {
				t.Error("wrong write token or missing null omission")
			}
			_, _ = w.Write([]byte(`{"data":"success"}`))
		default:
			t.Error("unexpected IAM or mutation operation")
		}
	}))
	defer upstream.Close()
	cfg := RuntimeGlobalParameterConfig{Endpoint: upstream.URL, LocalApp: "local-app", TargetApp: "external-app",
		ProviderApp: "service-app", SetKey: "set-operation", IAM: &RuntimeGlobalParameterIAMConfig{
			TokenKey: "login-operation", Enterprise: "registered-enterprise", Account: "registered-account", Secret: "registered-fixture",
		}}
	binding, err := NewRuntimeGlobalParameterProvider("east", cfg, upstream.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	cfg.IAM.Secret = "unregistered-after-construction"
	var p *Provider
	p = p.WithRuntimeGlobalParameterProvider(binding)
	scope := p.RuntimeGlobalParameterBinding(cfg.LocalApp)
	in := RuntimeGlobalParameter{Key: "host-list"}
	got, err := p.SetRuntimeGlobalParameter(t.Context(), cfg.LocalApp, scope, in)
	if got != RuntimeWriteRejected || err == nil || writes.Load() != 0 {
		t.Fatalf("failed IAM must reject before sending, got %q (%t)", got, err != nil)
	}
	tokenIssued.Store(true)
	got, err = p.SetRuntimeGlobalParameter(t.Context(), cfg.LocalApp, scope, in)
	if got != RuntimeWriteSuccess || err != nil || writes.Load() != 1 {
		t.Fatalf("confirmed IAM write got %q (%t)", got, err != nil)
	}
}

func TestRuntimeGlobalParameterRegistrationValidation(t *testing.T) {
	const valid = `{"main":{"endpoint":"https://runtime.example.invalid/entry","localApp":"owner","targetApp":"target","providerApp":"service","setKey":"test-op"}}`
	bindings, err := DecodeRuntimeGlobalParameterProviders(valid)
	if err != nil || len(bindings) != 1 || bindings["main"] == nil {
		t.Fatal("invalid setup for registration test")
	}
	for _, invalid := range []string{
		strings.Replace(valid, "https://", "http://", 1),
		strings.Replace(valid, "/entry", "/entry?unsafe=1", 1),
		strings.Replace(valid, `"setKey":"test-op"`, `"setKey":"test-op","setKey":"other"`, 1),
		strings.Replace(valid, `"setKey":"test-op"`, `"setKey":"test-op","unknownField":"ignored"`, 1),
		strings.Replace(valid, `"setKey":"test-op"`, `"setKey":"test-op","method":"GET"`, 1),
		strings.Replace(valid, `"setKey":"test-op"`, `"setKey":"test-op","queryKey":"test-op"`, 1),
		strings.Replace(valid, `"setKey":"test-op"`, `"setKey":"test-op","queryMethod":"GET"`, 1),
	} {
		if _, err := DecodeRuntimeGlobalParameterProviders(invalid); err == nil {
			t.Error("invalid registration was accepted")
		}
	}
}

func TestRuntimeGlobalParameterConfirmationReadOnly(t *testing.T) {
	type reply struct {
		status int
		body   string
	}
	var next atomic.Value
	var queries atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/registered/runtime" ||
			r.Header.Get("appKey") != "read-fixture-op" || r.Header.Get("appid") != "external-app" ||
			r.Header.Get("key") != "probe-key" || r.Header.Get("userid") != "admin" ||
			r.Header.Get("authorization") != "read-fixture-authorization" || r.ContentLength != 0 {
			t.Error("the confirmation changed method, target, or read identity")
		}
		result := next.Load().(reply)
		w.WriteHeader(result.status)
		_, _ = w.Write([]byte(result.body))
	}))
	defer upstream.Close()
	cfg := RuntimeGlobalParameterConfig{Endpoint: upstream.URL + "/registered/runtime",
		LocalApp: "local-app", TargetApp: "external-app", ProviderApp: "service-app",
		SetKey: "write-fixture-op", Authorization: "write-fixture-authorization"}
	makeProvider := func(config RuntimeGlobalParameterConfig) *Provider {
		t.Helper()
		value, err := NewRuntimeGlobalParameterProvider("east", config, upstream.Client().Transport)
		if err != nil {
			t.Fatal(err)
		}
		var base *Provider
		return base.WithRuntimeGlobalParameterProvider(value)
	}
	before := makeProvider(cfg)
	scope := before.RuntimeGlobalParameterBinding(cfg.LocalApp)
	description, value, encrypt := "", "", false
	params := RuntimeGlobalParameter{Key: "probe-key", Value: &value, Description: &description, Encrypt: &encrypt}
	if got, err := before.ConfirmRuntimeGlobalParameter(t.Context(), cfg.LocalApp, scope, params); got || err != nil {
		t.Fatalf("disabled confirmation returned %t and error %t", got, err != nil)
	}
	cfg.QueryKey, cfg.QueryMethod, cfg.QueryAuthorization = "read-fixture-op", "get", "read-fixture-authorization"
	bound := makeProvider(cfg)
	if bound.RuntimeGlobalParameterBinding(cfg.LocalApp) != scope {
		t.Fatal("adding read capability changed the existing write binding")
	}
	cfgChanged := cfg
	cfgChanged.TargetApp = "other-target"
	cfgEndpoint := cfg
	cfgEndpoint.Endpoint += "-other"
	cfgKey := cfg
	cfgKey.SetKey = "other-operation"
	for _, changed := range []RuntimeGlobalParameterConfig{cfgChanged, cfgEndpoint, cfgKey} {
		moved := makeProvider(changed)
		if moved.RuntimeGlobalParameterBinding(changed.LocalApp) == scope {
			t.Fatal("changing the physical write target left its old binding valid")
		}
		if got, err := moved.ConfirmRuntimeGlobalParameter(t.Context(), changed.LocalApp, scope, params); got || err == nil {
			t.Fatalf("changed target returned %t and error %t", got, err != nil)
		}
	}
	withoutValue := params
	withoutValue.Value = nil
	if got, err := bound.ConfirmRuntimeGlobalParameter(t.Context(), cfg.LocalApp, scope, withoutValue); got || err != nil {
		t.Fatalf("omitted value returned %t and error %t", got, err != nil)
	}
	if queries.Load() != 0 {
		t.Fatal("no-op and unbound checks reached the provider")
	}

	const exactRow = `{"appid":"external-app","key":"probe-key","value":"","description":"","encrypt":false}`
	const valid = `{"data":[` + exactRow + `]}`
	masked := "******"
	for _, tc := range []struct {
		name, body    string
		status        int
		expectedValue *string
		confirmed     bool
		unavailable   bool
	}{
		{name: "match explicit empty and false", status: 200, body: valid, confirmed: true},
		{name: "mask equals supplied value", status: 200, body: strings.Replace(valid, `"value":""`, `"value":"******"`, 1), expectedValue: &masked},
		{name: "redacted flag", status: 200, body: strings.Replace(valid, `"value":""`, `"value":"","redacted":true`, 1)},
		{name: "missing app", status: 200, body: strings.Replace(valid, `"appid":"external-app",`, "", 1)},
		{name: "foreign app", status: 200, body: strings.Replace(valid, "external-app", "unregistered", 1)},
		{name: "wrong key", status: 200, body: strings.Replace(valid, "probe-key", "other-key", 1)},
		{name: "key repeated", status: 200, body: `{"data":[` + exactRow + "," + exactRow + `]}`},
		{name: "missing value", status: 200, body: strings.Replace(valid, `"value":"",`, "", 1)},
		{name: "wrong value", status: 200, body: strings.Replace(valid, `"value":""`, `"value":"other"`, 1)},
		{name: "missing description", status: 200, body: strings.Replace(valid, `"description":"",`, "", 1)},
		{name: "wrong description", status: 200, body: strings.Replace(valid, `"description":""`, `"description":"other"`, 1)},
		{name: "missing encrypt", status: 200, body: strings.Replace(valid, `,"encrypt":false`, "", 1)},
		{name: "wrong encrypt", status: 200, body: strings.Replace(valid, `"encrypt":false`, `"encrypt":true`, 1)},
		{name: "nonboolean encrypt", status: 200, body: strings.Replace(valid, `"encrypt":false`, `"encrypt":"false"`, 1)},
		{name: "contradictory receipt", status: 200, body: strings.Replace(valid, `"data":`, `"success":false,"data":`, 1)},
		{name: "forbidden", status: 403, body: valid, unavailable: true},
		{name: "unavailable", status: 502, body: valid, unavailable: true},
		{name: "unparseable", status: 200, body: "fixture-private-plaintext", unavailable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next.Store(reply{tc.status, tc.body})
			beforeCount := queries.Load()
			in := params
			if tc.expectedValue != nil {
				in.Value = tc.expectedValue
			}
			got, err := bound.ConfirmRuntimeGlobalParameter(t.Context(), cfg.LocalApp, scope, in)
			if got != tc.confirmed || (err != nil) != tc.unavailable || queries.Load()-beforeCount != 1 {
				t.Fatalf("confirm=%t error=%t requests=%d", got, err != nil, queries.Load()-beforeCount)
			}
			if err != nil && strings.Contains(err.Error(), "fixture-private-plaintext") {
				t.Fatal("confirmation included provider response text")
			}
		})
	}
}

func TestRuntimeGlobalParameterPreSendGuardAfterIAM(t *testing.T) {
	iamStarted, releaseIAM := make(chan struct{}), make(chan struct{})
	var revoked atomic.Bool
	var writes atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("appKey") == "login-operation" {
			close(iamStarted)
			select {
			case <-releaseIAM:
				_, _ = w.Write([]byte(`{"access_token":"fixture-token"}`))
			case <-r.Context().Done():
			}
			return
		}
		writes.Add(1)
		_, _ = w.Write([]byte(`{"data":"success"}`))
	}))
	defer upstream.Close()
	provider, err := NewRuntimeGlobalParameterProvider("east", RuntimeGlobalParameterConfig{
		Endpoint: upstream.URL, LocalApp: "local-app", TargetApp: "external-app", ProviderApp: "service-app", SetKey: "write-operation",
		IAM: &RuntimeGlobalParameterIAMConfig{TokenKey: "login-operation", Enterprise: "fixture-enterprise", Account: "fixture-account", Secret: "fixture"},
	}, upstream.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	var p *Provider
	p = p.WithRuntimeGlobalParameterProvider(provider)
	type receipt struct {
		outcome RuntimeWriteOutcome
		err     error
	}
	results := make(chan receipt, 1)
	go func() {
		outcome, err := p.setRuntimeGlobalParameter(t.Context(), "local-app", p.RuntimeGlobalParameterBinding("local-app"),
			RuntimeGlobalParameter{Key: "fixture-key"}, func(context.Context) (bool, error) { return !revoked.Load(), nil })
		results <- receipt{outcome, err}
	}()
	select {
	case <-iamStarted:
		revoked.Store(true)
		close(releaseIAM)
	case <-time.After(5 * time.Second):
		close(releaseIAM)
		t.Fatal("the independent IAM request never started")
	}
	select {
	case result := <-results:
		if result.outcome != RuntimeWriteNotSent || result.err == nil || writes.Load() != 0 {
			t.Fatalf("revoked request outcome=%q error=%t writes=%d", result.outcome, result.err != nil, writes.Load())
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pre-send guard did not return")
	}
}
