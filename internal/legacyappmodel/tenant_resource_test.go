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

	"liveops/internal/legacyobject"
)

func TestAppModelTenantResourceProvisioning(t *testing.T) {
	db := modelDB(t)
	var creates, masterSaves, masterQueries, cmdbReports atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request document
		key := r.Header.Get("appKey")
		scope := "cloud-project"
		if key == "register-master" || key == "master-status" {
			scope = "owner"
		}
		if key == "report-cmdb" {
			var hosts []document
			if err := json.NewDecoder(r.Body).Decode(&hosts); err != nil || r.Header.Get("appid") != "owner" || r.Header.Get("userid") != "trusted-account" || len(hosts) != 2 {
				t.Error("invalid CMDB Runtime envelope")
				http.Error(w, "invalid", http.StatusBadRequest)
				return
			}
			if hosts[0].string("type") != "host" || hosts[0].string("value") != "instance-e4x/192.0.2.10" || objectField(hosts[0], "properties").string("mode_type") != "e4x_ec2" ||
				hosts[1].string("type") != "host" || hosts[1].string("value") != "instance-master/192.0.2.11" || objectField(hosts[1], "properties").string("master_id") != "0" {
				t.Error("wrong CMDB host property contract", hosts)
			}
			cmdbReports.Add(1)
			_ = json.NewEncoder(w).Encode(document{"status": "200"})
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || r.Header.Get("appid") != scope {
			t.Error("tenant used wrong provider connection")
			http.Error(w, "", 400)
			return
		}
		response := document{}
		switch key {
		case "token":
			response["access_token"] = "tenant-fixture-token"
		case "create":
			spec := objectField(objectField(request, "data"), "attributes")
			n, alias := creates.Add(1), spec.string("alias")
			if n == 1 && alias != "e4x" || n == 2 && alias != "master" || spec.string("number") != "1" || n > 2 ||
				strings.Contains(fmt.Sprint(spec), "private-disk-data") {
				t.Error("wrong apply order or resource specifications")
			}
			response["data"] = []document{{"id": "instance-" + alias, "attributes": document{"job_id": "job-" + alias}}}
		case "job":
			if j := r.Header.Get("jobid"); j != "job-e4x" && j != "job-master" {
				t.Error("unknown cloud job")
			}
			response["data"] = document{"data": document{"attributes": document{"status": "3"}}}
		case "detail":
			name, ip := r.Header.Get("instance-id"), "192.0.2.10"
			if name == "instance-master" {
				ip = "192.0.2.11"
			}
			response["data"] = document{"attributes": document{"name": name, "ip_address": ip, "status": "ACTIVE"}}
		case "register-master":
			masterSaves.Add(1)
			if request.string("masterApi") != "https://192.0.2.10:8443/salt" || request.string("masterIp") != "192.0.2.11" ||
				request.string("description") != "corp开租新建" || r.Header.Get("userid") != "trusted-account" || request.string("userid") != "trusted-account" {
				t.Error("tenant registration changed an original Runtime field")
			}
			http.Error(w, "registration response lost", http.StatusBadGateway)
			return
		case "master-status":
			if request.string("masterIp") != "192.0.2.11" || len(request) != 1 || r.Header.Get("userid") != "trusted-account" {
				t.Error("wrong tenant Master status scope")
			}
			host := "192.0.2.99"
			if masterQueries.Add(1) > 1 {
				host = "192.0.2.11"
			}
			response["list"] = []document{{"masterIp": host, "runningStatus": "oke"}, {"masterIp": host, "runningStatus": "ok"}}
		default:
			t.Error("unexpected Runtime operation")
			http.Error(w, "", 400)
			return
		}
		_ = json.NewEncoder(w).Encode(response)
	}))
	defer server.Close()
	provider, err := WithCloudRuntime(nil, server.URL+"/runtime", "token", CloudCatalogSettings{EC2CreateKey: "create", EC2JobKey: "job", EC2DetailKey: "detail",
		MasterSaveKey: "register-master", MasterQueryKey: "master-status", MasterAPIPattern: "https://e4xip:8443/salt", TenantCMDBReportKey: "report-cmdb"})
	if err != nil {
		t.Fatal(err)
	}
	provider.cloudRuntime.client.Transport = server.Client().Transport
	mux := http.NewServeMux()
	RegisterWithStorage(mux, db, func(h http.Handler) http.Handler { return h }, nil, provider, legacyobject.ObjectStore{}, strings.Repeat("19", 32))
	call := appDeployFixture(t, mux)
	data := func(value document) string {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	call("POST", CloudAccountPrefix+"/save", "owner", data(document{
		"useCommission": false, "enterprise": "corp", "project": "cloud-project", "account": "tenant", "secret": "fixture",
	}), "200")
	profile := func(alias string) document {
		return document{
			"enterpriseId": "corp", "enterpriseName": "公司", "projectId": "cloud-project", "projectName": "云项目",
			"account": "tenant", "accountName": "租户", "region": "r1", "regionName": "区域", "azone": "az1", "azName": "可用区",
			"securityAreaName": "安全区", "securityArea": "safe", "flavorType": "std", "flavor": "std.2", "imageId": "image",
			"number": "9", "alias": alias, "imageVolumes": []document{{"volume_size": 50, "volume_category": "SAS", "password": "private-disk-data"}},
		}
	}
	tenant := profile("master")
	tenant["e4xObject"] = profile("e4x")
	tenant["serviceList"] = []document{{"appName": "应用一"}}
	call("POST", TenantPrefix+"/saveTenatDatas", "owner", data(tenant), "200")
	input := data(document{"enterpriseId": "corp", "projectId": "cloud-project", "account": "tenant"})
	const create = TenantPrefix + "/createSubTenant"
	call("POST", create, "foreign", input, "201")
	order := objectField(call("POST", create, "owner", input, "200"), "data")
	id := order.string("id")
	if id == "" || creates.Load() != 1 {
		t.Fatal("first tenant resource was not submitted")
	}
	second := objectField(call("POST", create, "owner", input, "200"), "data")
	if second.string("id") != id || creates.Load() != 1 {
		t.Fatal("tenant order was restarted while active")
	}
	body := data(document{"operation": "queryTask", "id": id})
	call("POST", ResourceStackPrefix+"/queryService", "foreign", body, "200")
	if creates.Load() != 1 {
		t.Fatal("foreign status request advanced the tenant order")
	}
	tasks := call("POST", ResourceStackPrefix+"/queryService", "owner", body, "200").objects("data")[0].objects("tasks")
	if len(tasks) != 7 || tasks[0].string("status") != "success" ||
		tasks[0].objects("resources")[0].string("host_name") != "instance-e4x" ||
		tasks[1].string("status") != "running" || creates.Load() != 2 {
		t.Fatal("E4x reservation did not advance to actual Master provisioning", tasks)
	}
	result := call("POST", ResourceStackPrefix+"/queryService", "owner", body, "200").objects("data")[0]
	tasks = result.objects("tasks")
	if result.string("providerPhase") != "requires-initialization" || result.string("status") != "running" ||
		tasks[1].string("status") != "success" || tasks[2].string("status") != "create" || creates.Load() != 2 {
		t.Fatal("resource receipts did not preserve the pending initialization phase", result)
	}
	var approved, checked bool
	var jobs []ResourceAgentWork
	mux = http.NewServeMux()
	RegisterWithStorageSources(mux, db, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("appid") == "owner" {
				r.Header.Set("LiveOps-Role", "admin")
			}
			h.ServeHTTP(w, r)
		})
	}, nil, provider, StorageSources{
		CredentialKey: strings.Repeat("19", 32),
		ResourceAgent: func(_ context.Context, work ResourceAgentWork) (ResourceAgentReceipt, error) {
			jobs = append(jobs, work)
			base := ResourceAgentReceipt{NodeID: "node-" + work.InstanceID, HostName: work.HostName, Address: work.Address}
			if !approved {
				base.Status = "waiting-approval"
				return base, nil
			}
			if work.Action == "status" && !checked {
				base.Status, base.WorkID = "queued", "status-job"
				return base, nil
			}
			base.Status, base.State, base.WorkID = "succeeded", "active", work.Action+"-"+work.InstanceID
			return base, nil
		},
	})
	call = appDeployFixture(t, mux)
	inspect := func(app string) document {
		t.Helper()
		orders := call("POST", ResourceStackPrefix+"/queryService", app, body, "200").objects("data")
		if len(orders) == 0 {
			return nil
		}
		return orders[0]
	}
	if inspect("foreign") != nil || len(jobs) != 0 {
		t.Fatal("other application advanced tenant agent lifecycle")
	}
	if result = inspect("owner"); result.string("providerPhase") != "requires-initialization" || len(jobs) != 2 {
		t.Fatal("unapproved agent actions should wait", result)
	}
	retry := data(document{"stackId": id, "newStatus": "running"})
	call("POST", ResourceStackPrefix+"/modifyStatckStatus", "foreign", retry, "201")
	call("POST", ResourceStackPrefix+"/modifyStatckStatus", "owner", retry, "200")
	approved = true
	if result = inspect("owner"); result.string("providerPhase") != "requires-initialization-check" || result.objects("tasks")[2].string("status") != "success" {
		t.Fatal("tenant agents did not acknowledge both start commands", result)
	}
	if result = inspect("owner"); result.string("providerPhase") != "requires-initialization-check" || result.objects("tasks")[3].string("status") != "running" {
		t.Fatal("E4X status was completed without a separate acknowledgement", result)
	}
	checked = true
	result = inspect("owner")
	last := jobs[len(jobs)-1]
	if result.string("providerPhase") != "requires-master-registration" || result.objects("tasks")[3].string("status") != "success" ||
		result.objects("tasks")[4].string("status") != "running" || last.InstanceID != "instance-e4x" || last.Action != "status" ||
		last.ExpectedNodeID != "node-instance-e4x" || last.HostName != "instance-e4x" || last.Address != "192.0.2.10" {
		t.Fatal("tenant agent lifecycle lost accepted cloud and enrollment values", result, last)
	}
	if result = inspect("owner"); result.string("providerPhase") != "requires-master-registration" {
		t.Fatal("unrelated Master was allowed to close registration", result)
	}
	if result = inspect("owner"); result.string("providerPhase") != "finished" || result.string("status") != "success" || result.objects("tasks")[4].string("providerPhase") != "master-confirmed" ||
		result.objects("tasks")[5].string("status") != "success" || result.objects("tasks")[6].string("providerPhase") != "reserved-noop" || cmdbReports.Load() != 1 ||
		masterSaves.Load() != 1 || masterQueries.Load() != 2 {
		t.Fatal("tenant receipts did not close Master and CMDB workflows", result, masterSaves.Load(), masterQueries.Load(), cmdbReports.Load())
	}
	inspect("owner")
	if cmdbReports.Load() != 1 {
		t.Fatal("tenant CMDB report was duplicated")
	}
}
