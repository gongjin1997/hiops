package legacyagent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestHeartbeatReportProviderTLS(t *testing.T) {
	host := heartbeatHost{Name: "synthetic-agent", IP: "192.0.2.15"}
	const accepted = `{"status":200,"ret":0,"msg":"success","data":[{"appid":"app","host_name":"synthetic-agent","host_innerip":"192.0.2.15","created_by":"fixture-user","last_updated_by":"fixture-user"}],"total":1}`
	const saved = `{"status":200,"ret":0,"msg":"success","data":{"id":"49759467-aba6-4648-9061-9ce3408a62ef","appid":"app","host_name":"synthetic-agent","host_innerip":"192.0.2.15"}}`
	cases := []struct {
		name   string
		status int
		body   string
		want   HeartbeatReportReceipt
	}{
		{"cmdb", 200, accepted, HeartbeatReportReceipt{HeartbeatReportAccepted, 200}},
		{"single-host-save", 200, saved, HeartbeatReportReceipt{HeartbeatReportAccepted, 200}},
		{"single-host-without-record-id", 200, strings.Replace(saved, `"id":"49759467-aba6-4648-9061-9ce3408a62ef",`, "", 1), HeartbeatReportReceipt{HeartbeatReportAcknowledged, 200}},
		{"single-host-wrong-owner", 200, strings.Replace(saved, `"appid":"app"`, `"appid":"other"`, 1), HeartbeatReportReceipt{HeartbeatReportUnknown, 200}},
		{"single-host-validation", 200, `{"status":400,"ret":-1,"data":null}`, HeartbeatReportReceipt{HeartbeatReportRejected, 200}},
		{"gateway-ack", 200, `{"code":200}`, HeartbeatReportReceipt{HeartbeatReportAcknowledged, 200}},
		{"empty-receipt-data", 200, `{"status":200,"ret":0,"data":[]}`, HeartbeatReportReceipt{HeartbeatReportAcknowledged, 200}},
		{"no-ownership", 200, strings.Replace(accepted, `"appid":"app",`, "", 1), HeartbeatReportReceipt{HeartbeatReportAcknowledged, 200}},
		{"business-rejection", 200, `{"status":-1,"ret":-1,"data":[]}`, HeartbeatReportReceipt{HeartbeatReportRejected, 200}},
		{"wrong-app", 200, strings.Replace(accepted, `"appid":"app"`, `"appid":"other"`, 1), HeartbeatReportReceipt{HeartbeatReportUnknown, 200}},
		{"wrong-ip", 200, strings.Replace(accepted, `"192.0.2.15"`, `"192.0.2.99"`, 1), HeartbeatReportReceipt{HeartbeatReportUnknown, 200}},
		{"duplicate-key", 200, strings.Replace(accepted, `"ret":0`, `"ret":0,"ret":0`, 1), HeartbeatReportReceipt{HeartbeatReportUnknown, 200}},
		{"contradictory", 200, strings.Replace(accepted, `"ret":0`, `"ret":-1`, 1), HeartbeatReportReceipt{HeartbeatReportUnknown, 200}},
		{"gateway-conflict", 200, strings.Replace(accepted, `"ret":0`, `"ret":0,"code":201`, 1), HeartbeatReportReceipt{HeartbeatReportUnknown, 200}},
		{"malformed", 200, `{"status":200`, HeartbeatReportReceipt{HeartbeatReportUnknown, 200}},
		{"oversized", 200, strings.Repeat("x", 65<<10), HeartbeatReportReceipt{HeartbeatReportUnknown, 200}},
		{"unauthorized", 401, "", HeartbeatReportReceipt{HeartbeatReportRejected, 401}},
		{"forbidden", 403, "", HeartbeatReportReceipt{HeartbeatReportRejected, 403}},
		{"timeout", 504, "", HeartbeatReportReceipt{HeartbeatReportUnknown, 504}},
		{"redirect", 307, "", HeartbeatReportReceipt{HeartbeatReportUnknown, 307}},
		{"dropped-after-receiving", 0, "", HeartbeatReportReceipt{HeartbeatReportUnknown, 0}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var body map[string]string
				if r.Method != http.MethodPost || r.URL.Path != "/managed" || r.URL.RawQuery != "" ||
					r.Header.Get("appKey") != "isolated-report-key" || r.Header.Get("appid") != "app" || r.Header.Get("userid") != "fixture-user" ||
					r.Header.Get("Content-Type") != "application/json" || r.Header.Get("X-Auth-Token") != "" || r.Header.Get("Authorization") != "" ||
					r.Header.Get("Idempotency-Key") != "" || json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 2 ||
					body["host_name"] != host.Name || body["host_innerip"] != host.IP {
					t.Error("changed fixed report route, independent authentication, or two-field payload")
				}
				if c.status == 0 {
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error("could not interrupt fixture TLS connection")
						return
					}
					_ = conn.Close()
					return
				}
				if c.status == 307 {
					w.Header().Set("Location", "/other")
				}
				w.WriteHeader(c.status)
				_, _ = fmt.Fprint(w, c.body)
			}))
			defer server.Close()
			p, err := NewHeartbeatProvider(HeartbeatProviderConfig{Project: "project", AppID: "app", URL: server.URL + "/managed", AgentKey: "observe", Token: "observe-token", LoginKey: "observe-login", LoginAuth: "observe-password", ReportKey: "isolated-report-key"})
			if err != nil {
				t.Fatal(err)
			}
			p.client.Transport = server.Client().Transport
			binding, ok := p.AgentReportBinding("project", "app")
			if !ok {
				t.Fatal("report registration was not found")
			}
			got := p.reportNewAgent(t.Context(), "project", "app", binding, "fixture-user", host)
			if got != c.want || calls.Load() != 1 {
				t.Fatalf("receipt %v, expected %v, calls %d", got, c.want, calls.Load())
			}
		})
	}
}

func TestHeartbeatReportBindingRejectsUnownedWork(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer server.Close()
	reg := HeartbeatProviderConfig{Project: "project", AppID: "app", URL: server.URL, AgentKey: "observe", RouterKey: "router", Token: "observe-token", ReportKey: "isolated-report-key"}
	p, err := NewHeartbeatProvider(reg)
	if err != nil {
		t.Fatal(err)
	}
	p.client.Transport = server.Client().Transport
	binding, _ := p.AgentReportBinding("project", "app")
	replaced := reg
	replaced.ReportKey = "rotated-report-key"
	q, err := NewHeartbeatProvider(replaced)
	if err != nil {
		t.Fatal(err)
	}
	q.client.Transport = server.Client().Transport
	valid := heartbeatHost{Name: "synthetic-agent", IP: "192.0.2.15"}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	for _, got := range []HeartbeatReportReceipt{
		p.reportNewAgent(t.Context(), "other", "app", binding, "user", valid),
		p.reportNewAgent(t.Context(), "project", "other", binding, "user", valid),
		p.reportNewAgent(t.Context(), "project", "app", binding, "user\ninvalid", valid),
		p.reportNewAgent(t.Context(), "project", "app", binding, "user", heartbeatHost{Name: valid.Name, IP: "https://invalid.invalid"}),
		q.reportNewAgent(t.Context(), "project", "app", binding, "user", valid),
		p.reportNewAgent(canceled, "project", "app", binding, "user", valid),
	} {
		if got != (HeartbeatReportReceipt{Outcome: HeartbeatReportNotSent}) {
			t.Fatalf("unowned work returned %v", got)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("unowned work attempted TLS dispatch")
	}
	for _, key := range []string{reg.AgentKey, reg.RouterKey, reg.Token, "invalid\nkey"} {
		bad := reg
		bad.ReportKey = key
		if _, err := NewHeartbeatProvider(bad); err == nil {
			t.Fatal("invalid or colliding report key was accepted")
		}
	}
	reg.Token = "rotated-reader-token"
	reg.AgentKey = "rotated-reader-key"
	q, err = NewHeartbeatProvider(reg)
	if err != nil {
		t.Fatal(err)
	}
	if actual, _ := q.AgentReportBinding("project", "app"); actual != binding {
		t.Fatal("read-only credential rotation altered pending report binding")
	}
}
