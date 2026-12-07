package legacyappmodel

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestAppModelStandaloneEC2AgentAndReport(t *testing.T) {
	db := modelDB(t)
	var reports atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/runtime" || r.Header.Get("appkey") != "report-key" ||
			r.Header.Get("appid") != "service-project" || r.Header.Get("userid") != "trusted-account" {
			t.Error("unexpected original Runtime scope")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var body document
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		hosts := body.objects("data")
		if len(hosts) != 1 || hosts[0].string("host_innerip") != "192.0.2.8" || hosts[0].string("host_name") != "fixture-vm" ||
			hosts[0].string("appid") != "cloud-project" || hosts[0].string("enterprise") != "configured-enterprise" ||
			hosts[0].string("master_id") != "master-42" || hosts[0].string("master_ip") != "192.0.2.2" ||
			hosts[0].string("pip") != "master-42" || hosts[0].string("ec2_task_id") == "" {
			t.Error("original inventory envelope lost its instance or scope")
		}
		reports.Add(1)
		switch hosts[0].string("ec2_task_id") {
		case "rejected-report":
			_ = json.NewEncoder(w).Encode(document{"code": "201", "data": document{"status": -1}})
		case "unknown-report":
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_ = conn.Close()
		default:
			_ = json.NewEncoder(w).Encode(document{"status": "200"})
		}
	}))
	defer upstream.Close()
	provider, err := WithCloudRuntime(nil, upstream.URL+"/runtime", "token", CloudCatalogSettings{
		EC2ReportKey: "report-key", EC2ReportAppID: "service-project", EC2ReportEnterprise: "configured-enterprise",
	})
	if err != nil {
		t.Fatal(err)
	}
	provider.cloudRuntime.client.Transport = upstream.Client().Transport
	if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
('dp_ec2task','compute','{"appId":"owner","appid":"cloud-project","id":"compute","executor":"cloud-runtime","status":"running","providerPhase":"provisioned","managedLifecycle":true,"createdBy":"trusted-account","masterId":"master-42","masterIp":"192.0.2.2","ec2List":[{"id":"instance","providerPhase":"ready","ip_address":"192.0.2.8","host_name":"fixture-vm"}]}')`); err != nil {
		t.Fatal(err)
	}
	var actions []string
	confirmed := false
	mux := http.NewServeMux()
	RegisterWithStorageSources(mux, db, func(h http.Handler) http.Handler { return h }, nil, provider, StorageSources{
		ResourceAgent: func(_ context.Context, in ResourceAgentWork) (ResourceAgentReceipt, error) {
			actions = append(actions, in.Action)
			if in.AppID != "owner" || in.InstanceID != "instance" || in.HostName != "fixture-vm" || in.Address != "192.0.2.8" ||
				in.Action == "status" && in.ExpectedNodeID != "registered" {
				t.Fatal("agent received an unverified target", in)
			}
			out := ResourceAgentReceipt{NodeID: "registered", WorkID: "durable-" + in.Action, HostName: in.HostName, Address: in.Address, Status: "succeeded", State: "active"}
			if in.Action == "status" && !confirmed {
				out.Status, out.State = "queued", ""
			}
			return out, nil
		},
	})
	call := appDeployFixture(t, mux)
	query := func(app string) { call("POST", EC2TaskPrefix+"/query", app, `{"id":"compute"}`, "200") }
	query("other")
	query("owner")
	query("owner")
	if len(actions) != 2 || actions[0] != "start" || actions[1] != "status" || reports.Load() != 0 {
		t.Fatal("inventory write occurred before the independent node status receipt", actions, reports.Load())
	}
	confirmed = true
	query("owner")
	query("owner")
	var status, report, phase string
	if err := db.QueryRow(`SELECT payload->>'status',payload->>'report',payload->>'providerPhase' FROM liveops_deployment_doc WHERE family='dp_ec2task' AND id='compute'`).Scan(&status, &report, &phase); err != nil ||
		status != "success" || report != "true" || phase != "finished" || reports.Load() != 1 {
		t.Fatal("a confirmed independent EC2 job did not complete exactly once", status, report, phase, reports.Load(), err)
	}
	for _, item := range []struct{ id, phase string }{
		{"rejected-report", "ec2-report-rejected"}, {"unknown-report", "ec2-report-unconfirmed"},
	} {
		if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) SELECT family,$1::text,
 (payload-'reportStartedAt')||jsonb_build_object('id',$1::text,'status','running','report','false','providerPhase','requires-ec2-report')
 FROM liveops_deployment_doc WHERE family='dp_ec2task' AND id='compute'`, item.id); err != nil {
			t.Fatal(err)
		}
		request := `{"id":"` + item.id + `"}`
		call("POST", EC2TaskPrefix+"/query", "owner", request, "200")
		call("POST", EC2TaskPrefix+"/query", "owner", request, "200")
		if err := db.QueryRow(`SELECT payload->>'status',payload->>'report',payload->>'providerPhase' FROM liveops_deployment_doc WHERE family='dp_ec2task' AND id=$1`, item.id).Scan(&status, &report, &phase); err != nil ||
			status != "running" || report != "fail" || phase != item.phase {
			t.Fatal(item, status, report, phase, err)
		}
	}
	if reports.Load() != 3 {
		t.Fatal("report was repeated after a terminal or unknown acknowledgement", reports.Load())
	}

}
