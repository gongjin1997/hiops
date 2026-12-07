package legacyappmodel

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"liveops/internal/legacyobject"
)

func TestAppModelHWCResourceReportRetry(t *testing.T) {
	db := modelDB(t)
	const app = "owner"
	const orderID = "resource-123"
	var mu sync.Mutex
	var requests, keys []string
	endpoint := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/runtime" || r.Header.Get("appid") != "workload-project" {
			t.Error("incorrect cloud Runtime endpoint or scope")
			http.Error(w, "invalid", http.StatusBadRequest)
			return
		}
		if r.Header.Get("appkey") == "token" {
			_, _ = io.WriteString(w, `{"code":"200","data":{"access_token":"fixture-access"}}`)
			return
		}
		raw, err := io.ReadAll(r.Body)
		body, decodeErr := decodeDocument(raw)
		if err != nil || decodeErr != nil || r.Header.Get("appkey") != "report-key" || r.Header.Get("userid") != "original-actor" ||
			r.Header.Get("accept") != "application/json;charset=utf-8;version=2" || r.Header.Get("authorization") != "fixture-access" ||
			r.Header.Get("subscriptionid") != "root-id" || r.Header.Get("content-type") != "application/json" {
			t.Error("incorrect original subscription result headers")
			http.Error(w, "invalid", http.StatusBadRequest)
			return
		}
		items := body.objects("data")
		if len(items) != 1 {
			t.Error("incorrect subscription envelope")
			http.Error(w, "invalid", http.StatusBadRequest)
			return
		}
		attrs := objectField(items[0], "attributes")
		if items[0].string("type") != "subscription" || attrs.string("subscription_id") != "root-id" || attrs.string("sub_subscription_id") != "child-id" || attrs.string("details") != "" {
			t.Error("incorrect subscription result attributes")
		}
		hrn := attrs.objects("resource_hrns")
		if attrs.string("status") != "1" || len(hrn) != 1 || hrn[0].string("hrn") != "resource-hrn" ||
			hrn[0].string("time") == "" || hrn[0].string("name") != "Provisioned service" || hrn[0].string("resource_id") != orderID {
			t.Error("incorrect resource result attributes")
		}
		mu.Lock()
		requests, keys = append(requests, string(raw)), append(keys, r.Header.Get("Idempotency-Key"))
		count := len(keys)
		mu.Unlock()
		if count == 1 {
			_, _ = io.WriteString(w, `{"errors":[{"detail":"upstream not accepted"}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"data":{"id":"upstream-receipt"}}`)
	}))
	defer endpoint.Close()
	wrap := func(h http.Handler) http.Handler { return h }
	credentialKey := strings.Repeat("09", 32)
	mux := http.NewServeMux()
	RegisterWithStorage(mux, db, wrap, nil, nil, legacyobject.ObjectStore{}, credentialKey)
	staging := appDeployFixture(t, mux)
	account := objectField(staging("POST", CloudAccountPrefix+"/save", app,
		`{"useCommission":false,"enterprise":"cloud","project":"workload-project","account":"workload","secret":"test-secret"}`, "200"), "data")
	provider, err := WithCloudRuntime(nil, endpoint.URL+"/runtime", "token", CloudCatalogSettings{OrderAccountID: account.string("id"), HWCReportKey: "report-key"})
	if err != nil {
		t.Fatal(err)
	}
	provider.cloudRuntime.client.Transport = endpoint.Client().Transport
	mux = http.NewServeMux()
	RegisterWithStorage(mux, db, wrap, nil, provider, legacyobject.ObjectStore{}, credentialKey)
	call := appDeployFixture(t, mux)
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	order := document{"appId": app, "id": orderID, "status": "running", "providerPhase": "requires-report", "deploymentResult": "success",
		"executor": hwcResourceExecutor, "cloudAccountId": account["id"], "createBy": "original-actor", "stackName": "Provisioned service",
		"subScription": document{"type": "subscription", "attributes": document{"subId": "root-id", "childSubId": "child-id", "status": "pending",
			"resourceHrns": []document{{"hrn": "resource-hrn"}}}}}
	taskID := resourceNetworkID(orderID, "reportSubResult")
	task := document{"appId": app, "taskId": taskID, "opsId": orderID, "status": "create", "taskType": "reportSubResult"}
	if err := persistHWCResourceDeployment(context.Background(), tx, order, task); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	query := func(scope string) []document {
		return call("POST", ResourceStackPrefix+"/queryService", scope, `{"operation":"queryTask","id":"resource-123"}`, "200").objects("data")
	}
	retry := func(scope, code string) {
		call("POST", ResourceStackPrefix+"/modifyStatckStatus", scope, `{"stackId":"resource-123","newStatus":"running"}`, code)
	}
	if rows := query("foreign"); len(rows) != 0 {
		t.Fatal("foreign environment saw the resource order")
	}
	retry("foreign", "201")
	order = query(app)[0]
	if order.string("status") != "fail" || order.string("providerPhase") != "report-failed" || order.objects("tasks")[0].string("status") != "fail" ||
		objectField(objectField(order, "subScription"), "attributes").string("status") != "pending" {
		t.Fatal("rejected provider result was treated as confirmed", order)
	}
	query(app)
	retry(app, "200")
	order = query(app)[0]
	if order.string("status") != "success" || order.string("providerPhase") != "finished" || order.objects("tasks")[0].string("status") != "success" ||
		objectField(objectField(order, "subScription"), "attributes").string("status") != "1" {
		t.Fatal("confirmed report was not recorded", order)
	}
	query(app)
	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 2 || requests[0] != requests[1] || keys[0] == "" || keys[0] != keys[1] {
		t.Fatal("resource report did not preserve its exact body and idempotency key across retries")
	}
}

func TestAppModelHWCResourcesPreserveOriginalHRNs(t *testing.T) {
	in, err := decodeDocument([]byte(`{"data":[{"type":"subscription","attributes":{"subscription_id":"root","sub_subscription_id":"child","resource_hrns":[{"hrn":"id"}],"private_attrs":{"enterprise_id":"corp","hc_domain_id":"cloud","hc_project_id":"project","service_name":"web"}}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	order, err := readResourceOrderV2(in, "owner", "original-actor")
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(order)
	if err != nil || !strings.Contains(string(wire), `"resourceHrns":[{"hrn":"id"}]`) {
		t.Fatal("original resource HRN object was discarded")
	}
}

func TestAppModelHWCResourceReportReceiptWhilePaused(t *testing.T) {
	db := modelDB(t)
	const app, id = "owner", "paused-report"
	const actor = "trusted-account"
	provider, err := WithCloudRuntime(nil, "https://fixture.invalid/runtime", "token", CloudCatalogSettings{OrderAccountID: "fixture-account", HWCReportKey: "report"})
	if err != nil {
		t.Fatal(err)
	}
	s := service{db: db, provider: provider}
	ctx := t.Context()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	order := document{"appId": app, "id": id, "status": "running", "providerPhase": "requires-report", "deploymentResult": "success",
		"executor": hwcResourceExecutor, "createBy": actor, "stackName": "Paused delivery",
		"subScription": document{"type": "subscription", "attributes": document{"subId": "parent", "childSubId": "child", "status": "pending"}}}
	taskID := resourceNetworkID(id, "reportSubResult")
	task := document{"appId": app, "taskId": taskID, "opsId": id, "status": "create", "taskType": "reportSubResult"}
	if err := persistHWCResourceDeployment(ctx, tx, order, task); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	job, err := s.claimHWCResourceReport(ctx, app, id)
	if err != nil || job == nil {
		t.Fatal("report failed to claim", err)
	}
	mux := http.NewServeMux()
	RegisterWithStorage(mux, db, func(h http.Handler) http.Handler { return h }, nil, provider, legacyobject.ObjectStore{})
	call := appDeployFixture(t, mux)
	const edit = ResourceStackPrefix + "/modifyStatckStatus"
	call("POST", edit, app, `{"stackId":"paused-report","newStatus":"stop"}`, "200")
	if err := s.finishHWCResourceReport(ctx, job, nil); err != nil {
		t.Fatal(err)
	}
	inspect := func() document {
		return call("POST", ResourceStackPrefix+"/queryService", app, `{"operation":"queryTask","id":"paused-report"}`, "200").objects("data")[0]
	}
	snapshot := inspect()
	if snapshot.string("status") != "stop" || snapshot.string("pausedPhase") != "report-confirmed" || snapshot.objects("tasks")[0].string("status") != "success" {
		t.Fatal("late acknowledged report did not persist separately from scheduler stop", snapshot)
	}
	call("POST", edit, app, `{"stackId":"paused-report","newStatus":"running"}`, "200")
	if snapshot = inspect(); snapshot.string("status") != "success" || snapshot.string("providerPhase") != "finished" {
		t.Fatal("resume did not retain the first provider acknowledgement", snapshot)
	}
	if job, err := s.claimHWCResourceReport(ctx, app, id); err != nil || job != nil {
		t.Fatal("confirmed report became eligible for resubmission", job, err)
	}
}
