package legacyappmodel

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"liveops/internal/legacyobject"
)

func TestAppModelEnvironmentProvisioning(t *testing.T) {
	db := modelDB(t)
	var creates, masterSaves, masterQueries atomic.Int32
	want := []string{"primary", "secondary", "e4x"}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body document
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.Header.Get("appid") != "project-a" {
			t.Error("unexpected environment Runtime request")
			http.Error(w, "", 400)
			return
		}
		out := document{}
		switch r.Header.Get("appKey") {
		case "token":
			out["access_token"] = "fixture-token"
		case "create":
			fields := objectField(objectField(body, "data"), "attributes")
			alias, slot := fields.string("alias"), int(creates.Add(1)-1)
			if slot >= len(want) || want[slot] != alias {
				t.Error("unexpected resource order", alias, slot)
			}
			if alias == "secondary" && (fields.string("az") != "az-override" || fields.string("security_area") != "safe-override") {
				t.Error("secondary profile ignored explicit placement override")
			}
			out["data"] = []document{{"id": "vm-" + alias, "attributes": document{"job_id": "job-" + alias}}}
		case "job":
			out["data"] = document{"attributes": document{"status": "3"}}
		case "detail":
			host := r.Header.Get("instance-id")
			ip := map[string]string{"vm-e4x": "192.0.2.25", "vm-primary": "192.0.2.26", "vm-secondary": "192.0.2.27"}[host]
			out["data"] = document{"attributes": document{"name": host, "ip_address": ip, "status": "ACTIVE"}}
		case "master-register":
			masterSaves.Add(1)
			if body.string("masterIp") != "192.0.2.26" || body.string("masterApi") != "https://192.0.2.25:8443/salt" ||
				body.string("enterprise") != "corp" || body.string("securityArea") != "safe-default" || body.string("description") != "corpsafe-default初始化创建" ||
				r.Header.Get("userid") != "trusted-account" || body.string("userid") != "trusted-account" {
				t.Error("environment Master registration did not match the original scope", body)
			}
			out["id"] = "registered"
		case "master-state":
			masterQueries.Add(1)
			if len(body) != 1 || body.string("masterIp") != "192.0.2.26" {
				t.Error("environment Master status used the wrong target", body)
			}
			out["runningStatus"] = "ok"
		default:
			t.Error("unexpected environment operation")
			http.Error(w, "", 400)
			return
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer server.Close()
	provider, err := WithCloudRuntime(nil, server.URL+"/runtime", "token", CloudCatalogSettings{EC2CreateKey: "create", EC2JobKey: "job", EC2DetailKey: "detail",
		MasterSaveKey: "master-register", MasterQueryKey: "master-state", MasterAPIPattern: "https://e4xip:8443/salt"})
	if err != nil {
		t.Fatal(err)
	}
	provider.cloudRuntime.client.Transport = server.Client().Transport
	mux := http.NewServeMux()
	RegisterWithStorage(mux, db, func(h http.Handler) http.Handler { return h }, nil, provider, legacyobject.ObjectStore{}, strings.Repeat("25", 32))
	call := appDeployFixture(t, mux)
	text := func(d document) string {
		bytes, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		return string(bytes)
	}
	call("POST", CloudAccountPrefix+"/save", "owner", text(document{"useCommission": false, "enterprise": "corp", "project": "project-a", "account": "cloud", "secret": "fixture"}), "200")
	templateID := call("POST", Prefix+"/save", "owner", text(document{
		"amName": "应用", "amVersion": "1", "amType": "app", "share": "N",
		"steps": []document{{"stepType": "startStep", "stepName": "开始"}},
	}), "200").string("data")
	placement := document{"projectId": "project-a", "region": "region", "availabilityZone": "az-default", "securityArea": "safe-default"}
	makeResource := func(name, kind string) document {
		return document{"serviceName": name, "alias": name, "e4Type": kind, "flavor": "std.2", "imageId": "image", "number": 1}
	}
	root := document{"enterpriseName": "企业", "enterprise": "corp", "enterpriseType": "test", "accountName": "账号", "account": "cloud"}
	secondary := makeResource("secondary", "master-second")
	secondary["customAz"], secondary["customSecurityArea"] = "az-override", "safe-override"
	manager := objectField(call("POST", TenantManagerPrefix+"/save", "owner", text(document{
		"tenantObject": root,
		"e4xObject": document{"regionInfo": placement, "e4xTenant": root, "serviceList": []document{
			makeResource("e4x", "e4x-one"), {"serviceName": "application", "appModuleName": "应用待办", "appModuleId": templateID},
		}},
		"e4pObject": document{"regionInfo": placement, "serviceList": []document{makeResource("primary", "master")},
			"otherSecurityAreas": []document{{"regionInfo": placement, "serviceList": []document{secondary}}}},
	}), "200"), "data")
	identity := document{"id": manager.string("id"), "enterprise": "corp", "enterpriseName": "企业",
		"projectId": "project-a", "projectName": "项目", "account": "cloud", "accountName": "账号"}
	const create = ResourceStackPrefix + "/initToenv"
	call("POST", create, "foreign", text(identity), "201")
	identity["projectId"] = "project-other"
	call("POST", create, "owner", text(identity), "201")
	if creates.Load() != 0 {
		t.Fatal("unowned or mismatched profile reached the provider")
	}
	identity["projectId"] = "project-a"
	order := objectField(call("POST", create, "owner", text(identity), "200"), "data")
	id := order.string("id")
	if id == "" || creates.Load() != 1 {
		t.Fatal("first environment job missing")
	}
	identity["id"] = ""
	if same := objectField(call("POST", create, "owner", text(identity), "200"), "data"); same.string("id") != id || creates.Load() != 1 {
		t.Fatal("profile lookup and concurrent order reservation disagree")
	}
	query := text(document{"operation": "queryTask", "id": id})
	for i := 2; i <= 3; i++ {
		call("POST", ResourceStackPrefix+"/queryService", "owner", query, "200")
		if creates.Load() != int32(i) {
			t.Fatal("next provider operation did not follow confirmed predecessor", i)
		}
	}
	computed := call("POST", ResourceStackPrefix+"/queryService", "owner", query, "200").objects("data")[0]
	tasks := computed.objects("tasks")
	if len(tasks) != 6 || computed.string("providerPhase") != "requires-initialization" ||
		tasks[0].string("status") != "success" || tasks[1].string("status") != "success" || tasks[2].string("status") != "success" ||
		tasks[3].string("taskType") != "initEnv" || tasks[4].string("taskType") != "reportMaster" || tasks[5].string("taskType") != "deployApp" ||
		tasks[3].string("status") != "create" || tasks[5].string("status") != "create" {
		t.Fatal("environment stages did not preserve the original resource and pending task sequence", tasks)
	}
	mux = http.NewServeMux()
	var works []ResourceAgentWork
	RegisterWithStorageSources(mux, db, func(h http.Handler) http.Handler { return h }, nil, provider, StorageSources{
		CredentialKey: strings.Repeat("25", 32),
		ResourceAgent: func(_ context.Context, work ResourceAgentWork) (ResourceAgentReceipt, error) {
			works = append(works, work)
			return ResourceAgentReceipt{NodeID: "node-" + work.InstanceID, WorkID: work.Action + "-" + work.InstanceID, Status: "succeeded",
				State: "active", HostName: work.HostName, Address: work.Address}, nil
		},
	})
	call = appDeployFixture(t, mux)
	inspect := func() document {
		return call("POST", ResourceStackPrefix+"/queryService", "owner", query, "200").objects("data")[0]
	}
	if got := inspect(); got.string("providerPhase") != "requires-initialization" || len(works) != 3 || masterSaves.Load() != 0 {
		t.Fatal("environment skipped independent agent health checks", got)
	}
	if got := inspect(); got.string("providerPhase") != "requires-master-registration" || len(works) != 6 || masterSaves.Load() != 1 || masterQueries.Load() != 0 {
		t.Fatal("environment did not wait for original Master status", got)
	}
	finished := inspect()
	tasks = finished.objects("tasks")
	if finished.string("status") != "success" || finished.string("providerPhase") != "finished" || tasks[4].string("providerPhase") != "master-confirmed" || tasks[5].string("status") != "success" {
		t.Fatal("environment did not record finished deployment", finished)
	}
	inspect()
	var jobs int
	if err := db.QueryRow(`SELECT count(*) FROM liveops_deployment_doc j JOIN liveops_deployment_doc t ON t.payload#>>'{execBody,job_id}'=j.id
WHERE j.family='dp_appmodel_job_t' AND j.payload->>'opsId'=$1 AND j.payload->>'status'='success'
 AND t.family='op_service_task_t' AND t.payload->>'appId'='owner' AND t.payload->>'status'='success'`, id).Scan(&jobs); err != nil || jobs != 1 || masterQueries.Load() != 1 {
		t.Fatal("environment completion duplicated or missed a real job or provider call", jobs, masterQueries.Load(), err)
	}
}
