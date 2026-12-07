package legacyappmodel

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

func TestMasterReportProviderTLS(t *testing.T) {
	const actor, app, project = "original-local-actor", "owned-app", "environment-one"
	const enterprise = "12345678901234567890123456789012"
	const fixtureScript = "approved inert fixture metadata"
	local := MasterReportInput{MasterIP: "192.0.2.14", E4XIP: "192.0.2.14", Enterprise: enterprise, Script: fixtureScript}
	remote := MasterReportInput{MasterIP: "192.0.2.15", E4XIP: "192.0.2.18", Enterprise: enterprise, Script: fixtureScript}
	var writes, reads atomic.Int32
	var mode atomic.Value
	mode.Store("normal")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body document
		if r.Method != http.MethodPost || r.URL.Path != "/managed/runtime" || r.URL.RawQuery != "" || r.Header.Get("appid") != app ||
			r.Header.Get("userid") != actor || r.Header.Get("Authorization") != "" || r.Header.Get("Idempotency-Key") != "" ||
			r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Error("the request left its bound management route or original headers")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		selected := mode.Load().(string)
		switch r.Header.Get("appKey") {
		case "save-master":
			writes.Add(1)
			if body.string("userid") != actor || body.string("status") != "ok" || body.string("enterprise") != enterprise || body.string("minionScript") != fixtureScript {
				t.Error("the provider did not use its administrator-approved report data")
			}
			switch body.string("masterIp") {
			case local.MasterIP:
				if len(body) != 7 || body.string("masterApi") != "http://192.0.2.14:8000" ||
					body.string("sendFileUrl") != "http://192.0.2.14:10064/liveops/opsFile/api/fileManager/upLoadFile" {
					t.Error("same-host legacy metadata shape changed")
				}
			case remote.MasterIP:
				if len(body) != 6 || body.string("masterApi") != "https://192.0.2.18:8443/salt" || body["sendFileUrl"] != nil {
					t.Error("separate E4X legacy metadata shape changed")
				}
			default:
				t.Error("sent an unregistered master")
			}
			switch selected {
			case "drop":
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error("could not interrupt the TLS reply")
					return
				}
				_ = conn.Close()
			case "reject":
				_, _ = w.Write([]byte(`{"code":"201","message":"private fixture response"}`))
			case "redirect":
				http.Redirect(w, r, "/outside", http.StatusTemporaryRedirect)
			default:
				_, _ = w.Write([]byte(`{"code":200,"data":null}`))
			}
		case "query-master":
			reads.Add(1)
			if len(body) != 1 || body.string("masterIp") != remote.MasterIP {
				t.Error("query included fields besides the original masterIp")
			}
			switch selected {
			case "ok", "success", "source", "fail":
				_, _ = fmt.Fprintf(w, `{"status":"0000","list":[{"masterIp":%q,"status":%q,"runningStatus":" o k ","enterprise":%q,"masterApi":"https://192.0.2.18:8443/salt","minionScript":%q,"sendFileUrl":"https://192.0.2.18:8443/salt/liveops/opsFile/api/fileManager/upLoadFile"}]}`, remote.MasterIP, selected, enterprise, fixtureScript)
			case "null-row-status":
				_, _ = fmt.Fprintf(w, `{"masterIp":%q,"runningStatus":"ok","status":null}`, remote.MasterIP)
			case "duplicates":
				_, _ = fmt.Fprintf(w, `{"list":[{"masterIp":%q,"runningStatus":"ok"},{"masterIp":%q,"runningStatus":"ok"}]}`, remote.MasterIP, remote.MasterIP)
			case "different-app":
				_, _ = fmt.Fprintf(w, `{"masterIp":%q,"runningStatus":"ok","appid":"foreign"}`, remote.MasterIP)
			case "waiting":
				_, _ = fmt.Fprintf(w, `{"masterIp":%q,"runningStatus":"fail","status":"fail"}`, remote.MasterIP)
			default:
				_, _ = fmt.Fprintf(w, `{"masterIp":%q,"runningStatus":" o k "}`, remote.MasterIP)
			}
		default:
			t.Error("an unregistered operation reached the gateway")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	config := MasterReportProviderConfig{Endpoint: server.URL + "/managed/runtime", LocalApp: app, SaveKey: "save-master", QueryKey: "query-master",
		MasterAPIPattern: "https://e4xip:8443/salt", Targets: []MasterReportInput{local, remote}}
	registered, err := NewMasterReportProvider(project, config, server.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	p := (*Provider)(nil).WithMasterReportProvider(registered)
	binding := p.MasterReportBinding(app)
	allowed := func(context.Context) (bool, error) { return true, nil }
	denied := func(context.Context) (bool, error) { return false, nil }
	assert := func(got, expect MasterReportOutcome, err error) {
		t.Helper()
		if err != nil || got != expect {
			t.Fatalf("outcome %q, want %q, error %v", got, expect, err)
		}
	}
	got, err := p.SaveMasterReport(t.Context(), app, binding, actor, local, allowed)
	assert(got, MasterReportSaved, err)
	got, err = p.SaveMasterReport(t.Context(), app, binding, actor, remote, denied)
	assert(got, MasterReportNotSent, err)
	for _, test := range []struct {
		mode    string
		outcome MasterReportOutcome
	}{
		{"reject", MasterReportRejected}, {"drop", MasterReportUnknown}, {"redirect", MasterReportUnknown}, {"normal", MasterReportSaved},
	} {
		mode.Store(test.mode)
		got, err := p.SaveMasterReport(t.Context(), app, binding, actor, remote, allowed)
		assert(got, test.outcome, err)
	}
	if writes.Load() != 5 {
		t.Fatal("transport replayed a write or followed a redirect")
	}
	for _, test := range []struct {
		mode         string
		acknowledged bool
		outcome      MasterReportOutcome
	}{
		{"normal", false, MasterReportUnknown}, {"normal", true, MasterReportReady},
		{"ok", false, MasterReportReady}, {"success", false, MasterReportReady},
		{"source", false, MasterReportUnknown}, {"fail", false, MasterReportUnknown},
		{"source", true, MasterReportUnknown}, {"fail", true, MasterReportUnknown}, {"null-row-status", true, MasterReportUnknown},
		{"duplicates", true, MasterReportUnknown}, {"different-app", true, MasterReportUnknown}, {"waiting", true, MasterReportWaiting},
	} {
		mode.Store(test.mode)
		got, err := p.CheckMasterReport(t.Context(), app, binding, actor, remote, test.acknowledged)
		assert(got, test.outcome, err)
	}
	if reads.Load() != 12 || writes.Load() != 5 {
		t.Fatal("readback changed the number of writes")
	}
	for _, invalid := range []MasterReportInput{
		{MasterIP: local.MasterIP, E4XIP: remote.E4XIP, Enterprise: enterprise},
		{MasterIP: remote.MasterIP, E4XIP: remote.E4XIP, Enterprise: strings.Repeat("x", 32)},
		{MasterIP: remote.MasterIP, E4XIP: remote.E4XIP, Enterprise: enterprise, Script: "client-altered script"},
		{MasterIP: remote.MasterIP, E4XIP: remote.E4XIP, Enterprise: enterprise},
	} {
		if p.PrepareMasterReport(app, binding, invalid) == nil {
			t.Fatal("a caller was allowed to choose unregistered report data")
		}
	}
	config.Targets[0], config.Targets[1] = config.Targets[1], config.Targets[0]
	reordered, err := NewMasterReportProvider(project, config, nil)
	if err != nil || p.WithMasterReportProvider(reordered).MasterReportBinding(app) != binding {
		t.Fatal("reordering registrations changed the physical binding")
	}
	foreign, err := NewMasterReportProvider("environment-two", config, nil)
	if err != nil || p.WithMasterReportProvider(foreign).PrepareMasterReport(app, binding, local) == nil || p.PrepareMasterReport("foreign", binding, local) == nil {
		t.Fatal("report identity can cross environment or app")
	}
}
