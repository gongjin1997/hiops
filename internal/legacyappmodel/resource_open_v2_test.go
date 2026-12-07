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

func TestAppModelResourceV2Network(t *testing.T) {
	db := modelDB(t)
	var vpcs, subnets, computes, computePolls atomic.Int32
	const initialCredential = "test-only-ecs-initial-credential"
	endpoint := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body document
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.Header.Get("appid") != "provider-project" {
			t.Error("unexpected network runtime envelope")
			http.Error(w, "", 400)
			return
		}
		out := document{"code": "200"}
		key := r.Header.Get("appkey")
		if key != "token" && (r.Header.Get("Authorization") != "access-fixture" || r.Header.Get("hwProjectId") != "operation-project" ||
			r.Header.Get("regions") != "operation-region" || r.Header.Get("userid") != "createVPCByHWC") {
			t.Error("wrong operating network scope")
		}
		switch key {
		case "token":
			out["data"] = document{"access_token": "access-fixture"}
		case "vpc":
			spec := objectField(body, "vpc")
			if !strings.HasPrefix(spec.string("name"), "vpc-") || spec.string("cidr") != "10.20.0.0/16" ||
				spec.string("description") != "liveops create createVPCByHWC." {
				t.Error("wrong VPC contract")
			}
			vpcs.Add(1)
			out["data"] = document{"vpc": document{"id": "vpc-confirmed", "name": "confirmed-vpc"}}
		case "subnet":
			spec := objectField(body, "subnet")
			if spec.string("vpc_id") != "vpc-confirmed" || spec.string("cidr") != "10.20.10.0/24" ||
				spec.string("gateway_ip") != "10.20.10.1" || spec["enable_dhcp"] != true || len(spec["dnsList"].([]any)) != 2 {
				t.Error("wrong subnet contract")
			}
			if subnets.Add(1) == 2 {
				out["data"] = document{}
			} else {
				out["data"] = document{"subnet": document{"id": "sub-confirmed", "neutron_network_id": "network-1"}}
			}
		case "ecs":
			computes.Add(1)
			instance := objectField(body, "server")
			if !strings.HasPrefix(instance.string("name"), "vm-") || instance.string("availability_zone") != "az1" ||
				instance.string("imageRef") != "img" || instance.string("flavorRef") != "m2" || instance.string("count") != "2" ||
				instance.string("adminPass") != initialCredential || instance.string("vpcid") != "vpc-confirmed" ||
				instance.objects("nics")[0].string("subnet_id") != "sub-confirmed" || instance.objects("data_volumes")[0].string("size") != "20" {
				t.Error("wrong original ECS wire request")
			}
			out["data"] = document{"job_id": "ecs-job-123", "serverIds": []string{"vm-one", "vm-two"}}
		case "ecs-job":
			if r.Header.Get("jobId") != "ecs-job-123" || len(body) != 0 {
				t.Error("job poll did not use the confirmed cloud job id")
			}
			state := "RUNNING"
			if computePolls.Add(1) == 2 {
				state = "SUCCESS"
			}
			out["data"] = document{"status": state}
		default:
			t.Error("unexpected network runtime operation")
			http.Error(w, "", 400)
			return
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer endpoint.Close()
	key := strings.Repeat("19", 32)
	mux := http.NewServeMux()
	wrap := func(h http.Handler) http.Handler { return h }
	RegisterWithStorage(mux, db, wrap, nil, nil, legacyobject.ObjectStore{}, key)
	staging := appDeployFixture(t, mux)
	text := func(doc document) string {
		raw, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	account := objectField(staging("POST", CloudAccountPrefix+"/save", "owner", text(document{
		"useCommission": false, "enterprise": "provider", "project": "provider-project", "account": "workload", "secret": "fixture",
	}), "200"), "data")
	provider, err := WithCloudRuntime(nil, endpoint.URL+"/runtime", "token", CloudCatalogSettings{
		OrderAccountID: account.string("id"), HWCVPCKey: "vpc", HWCSubnetKey: "subnet", HWCProject: "operation-project", HWCRegion: "operation-region",
	})
	if err != nil {
		t.Fatal(err)
	}
	provider.cloudRuntime.client.Transport = endpoint.Client().Transport
	mux = http.NewServeMux()
	RegisterWithStorage(mux, db, wrap, nil, provider, legacyobject.ObjectStore{}, key)
	call := appDeployFixture(t, mux)

	template := call("POST", Prefix+"/save", "owner", text(document{
		"amName": "开通模板", "amVersion": "1", "amType": "app", "share": "N", "steps": []document{{"stepType": "startStep", "stepName": "开始"}},
	}), "200").string("data")
	if _, err := db.Exec("CREATE TABLE legacy_config_center_docs (kind text NOT NULL, id text NOT NULL, payload jsonb NOT NULL, PRIMARY KEY(kind,id))"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO legacy_config_center_docs(kind,id,payload) VALUES('ops_configlabel_t','label-1',$1::jsonb)",
		text(document{"appId": "owner", "confId": "label-1", "labelName": "配置"})); err != nil {
		t.Fatal(err)
	}
	for _, service := range []string{"web", "api"} {
		call("POST", OpenServicePrefix+"/addOpenServer", "owner", text(document{
			"serverName": service, "serverCode": service, "appModelID": template, "configID": "label-1",
			"machineInfo": document{"value": document{"machineNum": 2, "machineName": "vm", "region": "r1", "availability_zone": "az1",
				"imageRef": "img", "volumeSize": 20, "flavorRef": "m2", "cidr_vpc": "10.20.0.0/16", "cidr_subNet": "10.20.10.0/24", "gateway_ip": "10.20.10.1"}},
		}), "200")
	}
	const create = ResourceStackPrefix + "/v2.0/createService"
	direct := document{"serviceName": "web", "enterpriseId": "corp-a", "hwcloud": "cloud-a", "hwProjectId": "tenant-project", "appId": "owner"}
	call("POST", create, "foreign", text(direct), "201")
	direct["hwVpcId"] = "other-vpc"
	call("POST", create, "owner", text(direct), "201")
	delete(direct, "hwVpcId")
	stack := call("POST", create, "owner", text(direct), "200").string("stackId")
	if stack == "" || vpcs.Load() != 1 || subnets.Load() != 1 {
		t.Fatal("network resources were not provisioned")
	}
	if id := call("POST", create, "owner", text(direct), "200").string("stackId"); id != stack {
		t.Fatal("duplicate request reserved a new resource order")
	}
	direct["hwVpcId"], direct["hwSubNetId"] = "vpc-confirmed", "sub-confirmed"
	if id := call("POST", create, "owner", text(direct), "200").string("stackId"); id != stack {
		t.Fatal("explicit owned network did not match the existing resource order")
	}
	direct["hwVpcId"] = "wrong-vpc"
	call("POST", create, "owner", text(direct), "201")
	lookup := func(id, app string) []document {
		return call("POST", ResourceStackPrefix+"/queryService", app, text(document{"operation": "queryTask", "id": id}), "200").objects("data")
	}
	order := lookup(stack, "owner")[0]
	if order.string("providerPhase") != "requires-ecs" || order.string("status") != "running" ||
		order.string("hwVpcId") != "vpc-confirmed" || order.string("hwSubNetId") != "sub-confirmed" || len(order.objects("tasks")) != 4 ||
		len(lookup(stack, "foreign")) != 0 {
		t.Fatal("cloud receipts or original tasks missing", order)
	}
	envelope := func(enterprise string) string {
		private := document{"enterprise_id": enterprise, "hc_domain_id": "cloud-a", "hc_project_id": "tenant-project", "service_name": "api"}
		attrs := document{"private_attrs": private, "subscription_id": "root-" + enterprise, "sub_subscription_id": "leaf-" + enterprise, "resource_hrns": []string{"cloud-resource"}}
		return text(document{"data": []document{{"type": "open service api", "attributes": attrs}}})
	}
	gateway := call("POST", create, "owner", envelope("corp-a"), "200").string("stackId")
	if gateway == "" || gateway == stack || vpcs.Load() != 1 || subnets.Load() != 1 {
		t.Fatal("ready scoped network was not reused")
	}
	pending := call("POST", create, "owner", envelope("corp-b"), "200").string("stackId")
	order = lookup(pending, "owner")[0]
	if order.string("status") != "unconfirmed" || order.string("hwVpcId") != "vpc-confirmed" || order.string("hwSubNetId") != "" ||
		objectField(objectField(order, "subScription"), "attributes").string("status") != "pending" {
		t.Fatal("failed subnet receipt discarded confirmed VPC or fabricated success", order)
	}
	call("POST", create, "owner", envelope("corp-b"), "200")
	if vpcs.Load() != 2 || subnets.Load() != 2 {
		t.Fatal("uncertain operation was repeated")
	}

	settings := provider.cloudRuntime.catalog
	settings.HWCECSKey, settings.HWCJobKey, settings.HWCAdminPassword = "ecs", "ecs-job", initialCredential
	full, err := WithCloudRuntime(nil, endpoint.URL+"/runtime", "token", settings)
	if err != nil {
		t.Fatal(err)
	}
	full.cloudRuntime.client.Transport = endpoint.Client().Transport
	mux = http.NewServeMux()
	RegisterWithStorage(mux, db, wrap, nil, full, legacyobject.ObjectStore{}, key)
	call = appDeployFixture(t, mux)
	withCompute := call("POST", create, "owner", envelope("corp-c"), "200").string("stackId")
	if withCompute == "" || computes.Load() != 1 {
		t.Fatal("enabled compute phase did not submit real ECS job")
	}
	call("POST", create, "owner", envelope("corp-c"), "200")
	if computes.Load() != 1 || len(lookup(withCompute, "foreign")) != 0 || computePolls.Load() != 0 {
		t.Fatal("confirmed compute request was repeated or queried across applications")
	}
	order = lookup(withCompute, "owner")[0]
	if order.string("status") != "running" || order.string("providerPhase") != "ecs-poll" || order.string("providerJobId") != "ecs-job-123" {
		t.Fatal("pending provider result changed the application state", order)
	}
	pausePath := ResourceStackPrefix + "/modifyStatckStatus"
	call("POST", pausePath, "foreign", text(document{"stackId": withCompute, "newStatus": "stop"}), "201")
	call("POST", pausePath, "owner", text(document{"stackId": withCompute, "newStatus": "stop"}), "200")
	paused := lookup(withCompute, "owner")[0]
	if paused.string("status") != "stop" || paused.string("stopScope") != "scheduler" || paused.string("pausedPhase") != "requires-agent" ||
		paused.objects("tasks")[0].string("status") != "success" || paused.objects("tasks")[1].string("status") != "stop" || computes.Load() != 1 {
		t.Fatal("scheduler stop lost the accepted ECS outcome or advanced downstream work", paused)
	}
	call("POST", pausePath, "owner", text(document{"stackId": withCompute, "newStatus": "running"}), "200")
	order = lookup(withCompute, "owner")[0]
	steps := order.objects("tasks")
	if order.string("status") != "running" || order.string("providerPhase") != "requires-agent" ||
		steps[0].string("status") != "success" || steps[1].string("status") != "create" ||
		strings.Contains(fmt.Sprint(order), initialCredential) {
		t.Fatal("confirmed compute result skipped Agent setup or exposed credentials", order)
	}
	const resumed = "resume-resource-stack"
	const network = "resume-network"
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	pendingOrder := document{"id": resumed, "appId": "owner", "createBy": "trusted-account", "status": "running", "executor": hwcResourceExecutor,
		"providerPhase": "network", "networkId": network, "cloudAccountId": account.string("id"), "hwProjectIdByOp": "operation-project",
		"regionByOp": "operation-region", "macAliasName": "vm", "macNum": "2", "volumeSize": "20", "region": "r1",
		"availabilityZone": "az1", "imageRef": "img", "flavorRef": "m2"}
	begin := document{"taskId": resourceNetworkID(resumed, "createEC2"), "appId": "owner", "opsId": resumed, "taskType": "createEC2", "status": "running", "providerPhase": "network"}
	if err := persistHWCResourceDeployment(t.Context(), tx, pendingOrder, begin); err != nil {
		t.Fatal(err)
	}
	if err := saveDocument(t.Context(), tx, resourceNetworkFamily, network, document{"id": network, "appId": "owner", "status": "subnet-reserved",
		"vpcid": "vpc-confirmed", "vpcName": "confirmed-vpc", "subNetName": "resume-owned", "cidr_subNet": "10.20.10.0/24", "gateway_ip": "10.20.10.1"}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	beforeVPCs, beforeSubnets, beforeComputes := vpcs.Load(), subnets.Load(), computes.Load()
	completed := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			restarted := service{db: db, credentialKey: key, provider: full}
			completed <- restarted.reconcileEnvironmentItem(t.Context(), "fixture", "owner", environmentWork{family: resourceOrderFamily, id: resumed})
		}()
	}
	for i := 0; i < 2; i++ {
		if err := <-completed; err != nil {
			t.Fatal(err)
		}
	}
	if vpcs.Load() != beforeVPCs || subnets.Load() != beforeSubnets+1 || computes.Load() != beforeComputes+1 {
		t.Fatal("background recovery duplicated a confirmed VPC or pending subnet and ECS write", vpcs.Load(), subnets.Load(), computes.Load())
	}
}
