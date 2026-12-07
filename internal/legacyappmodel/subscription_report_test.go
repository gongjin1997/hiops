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

	"liveops/internal/legacyobject"
)

func TestAppModelWorkerResumesExplicitSubscriptionReceipt(t *testing.T) {
	db := modelDB(t)
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/runtime" {
			_, _ = w.Write([]byte(`{"access_token":"worker-access"}`))
			return
		}
		if r.URL.Path != "/subscriptions/top/result" || r.Header.Get("Authorization") != "worker-access" ||
			r.Header.Get("Idempotency-Key") != "subscription-result-record-1" {
			t.Error("scheduled report escaped its original scope or idempotency key")
			http.Error(w, "invalid", http.StatusBadRequest)
			return
		}
		calls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	provider, err := WithCloudRuntime(nil, server.URL+"/runtime", "token", CloudCatalogSettings{SubscriptionReportURL: server.URL + "/subscriptions"})
	if err != nil {
		t.Fatal(err)
	}
	provider.cloudRuntime.client.Transport = server.Client().Transport
	registered, err := WithSubscriptionIngress(provider, `[{"project":"env","appId":"owner","actor":"service-user","scope":"subscribe","service":"fixture","sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}]`)
	if err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("19", 32)
	mux := http.NewServeMux()
	RegisterWithStorage(mux, db, func(h http.Handler) http.Handler { return h }, nil, provider, legacyobject.ObjectStore{}, key)
	call := appDeployFixture(t, mux)
	call("POST", CloudAccountPrefix+"/save", "owner", `{"useCommission":false,"enterprise":"enterprise","project":"owner","account":"reporting","secret":"fixture-password"}`, "200")
	if _, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
 ('dp_subcribe_data','record','{"appId":"owner","type":"subscribe","status":"success","executor":"local-control","createdBy":"service-user","subSubscriptionId":"leaf","jobId":"job","attributes":{"subscription_id":"top","service_project_id":"owner"},"ingressActor":"service-user","ingressScope":"subscribe","ingressService":"fixture"}'),
 ('dp_appmodel_job_t','job','{"appId":"owner","subSubscribeId":"leaf","status":"success"}')`); err != nil {
		t.Fatal(err)
	}
	check := func(_ context.Context, _ string) (bool, error) { return true, nil }
	worker := func(active *Provider) {
		t.Helper()
		if err := ReconcileEnvironment(t.Context(), db, "env", "owner", active, StorageSources{CredentialKey: key}, check, nil); err != nil {
			t.Fatal(err)
		}
	}
	worker(provider)
	if calls.Load() != 0 {
		t.Fatal("revoked service identity was replaced by its local membership")
	}
	if _, err := db.Exec(`UPDATE liveops_deployment_doc SET payload=payload-'workerCheckedAt' WHERE family='dp_subcribe_data' AND id='record'`); err != nil {
		t.Fatal(err)
	}
	worker(registered)
	worker(registered)
	var receipt string
	if err := db.QueryRow(`SELECT payload->>'reportedKey' FROM liveops_deployment_doc WHERE family='dp_subcribe_data' AND id='record'`).Scan(&receipt); err != nil ||
		calls.Load() != 1 || receipt != "subscription-result-record-1" {
		t.Fatal("local subscription was not delivered exactly once without a browser", calls.Load(), receipt, err)
	}
}

func TestAppModelOriginalSubscriptionReport(t *testing.T) {
	db := modelDB(t)
	var resultCalls, tokenCalls atomic.Int32
	const accessToken = "fixture-token"
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body document
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.Method != http.MethodPost {
			t.Error("invalid original report request")
			http.Error(w, "", 400)
			return
		}
		if r.URL.Path == "/runtime" {
			attrs := objectField(objectField(body, "data"), "attributes")
			if r.Header.Get("appid") != "owner" || r.Header.Get("appKey") != "token" ||
				attrs.string("account") != "reporting" || attrs.string("secret") != "fixture-password" {
				t.Error("wrong service cloud connection")
			}
			tokenCalls.Add(1)
			_, _ = w.Write([]byte(`{"code":"200","data":{"access_token":"fixture-token"}}`))
			return
		}
		n := resultCalls.Add(1)
		items := body.objects("data")
		if len(items) != 1 || items[0].string("type") != "subscribe" || r.Header.Get("Authorization") != accessToken ||
			r.Header.Get("Content-Type") != "application/json" {
			t.Error("wrong original report envelope")
			http.Error(w, "", 400)
			return
		}
		attrs := objectField(items[0], "attributes")
		if attrs.string("service_project_id") != "owner" || attrs.string("details") != "手工上报" || attrs["private_attrs"] != nil {
			t.Error("original service project or report status details were lost")
		}
		switch r.URL.Path {
		case "/subscriptions/order-ok/result":
			if attrs.string("status") != "1" || r.Header.Get("Idempotency-Key") != "subscription-result-report-ok-1" ||
				len(attrs["resource_hrns"].([]any)) != 1 {
				t.Error("successful report did not preserve actual resource references")
			}
		case "/subscriptions/order-fail/result":
			if attrs.string("status") != "2" || attrs["resource_hrns"] != nil {
				t.Error("failure report leaked resource references")
			}
		default:
			t.Error("report escaped its configured path")
		}
		if n == 1 {
			_, _ = w.Write([]byte(`{"code":"500","message":"retry"}`))
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()

	provider, err := WithCloudRuntime(nil, server.URL+"/runtime", "token", CloudCatalogSettings{SubscriptionReportURL: server.URL + "/subscriptions"})
	if err != nil {
		t.Fatal(err)
	}
	provider.cloudRuntime.client.Transport = server.Client().Transport
	mux := http.NewServeMux()
	RegisterWithStorage(mux, db, func(h http.Handler) http.Handler { return h }, nil, provider, legacyobject.ObjectStore{}, strings.Repeat("19", 32))
	call := appDeployFixture(t, mux)
	call("POST", CloudAccountPrefix+"/save", "owner", `{"useCommission":false,"enterprise":"enterprise","project":"owner","account":"reporting","secret":"fixture-password"}`, "200")
	for _, item := range []struct{ id, order string }{{"report-ok", "order-ok"}, {"report-fail", "order-fail"}, {"bad-order", ".."}} {
		payload, err := json.Marshal(document{"id": item.id, "appId": "owner", "type": "subscribe", "status": "running",
			"attributes": document{"service_project_id": "owner", "subscription_id": item.order, "resource_hrns": []string{"resource-fixture"},
				"private_attrs": document{"secret": "legacy-record"}}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec("INSERT INTO liveops_deployment_doc(family,id,payload) VALUES($1,$2,$3::jsonb)", subscriptionFamily, item.id, payload); err != nil {
			t.Fatal(err)
		}
	}
	const prefix = SubscribePrefix + "/updateStatus/"
	call("POST", prefix+"report-ok/1", "foreign", "{}", "201")
	call("POST", prefix+"bad-order/1", "owner", "{}", "201")
	if tokenCalls.Load() != 0 {
		t.Fatal("foreign or invalid reports reached the provider")
	}
	call("POST", prefix+"report-ok/1", "owner", "{}", "201")
	info := call("POST", SubscribePrefix+"/list", "owner", `{"id":"report-ok"}`, "200").objects("data")[0]
	if info.string("status") != "running" {
		t.Fatal("failed acknowledgement changed local state")
	}
	call("POST", prefix+"report-ok/1", "owner", "{}", "200")
	call("POST", prefix+"report-ok/1", "owner", "{}", "200")
	call("POST", prefix+"report-fail/2", "owner", "{}", "200")
	if tokenCalls.Load() != 3 || resultCalls.Load() != 3 {
		t.Fatal("completed status was repeated or another provider route was used", tokenCalls.Load(), resultCalls.Load())
	}
}

func TestAppModelAutomaticSubscriptionReceipt(t *testing.T) {
	db := modelDB(t)
	var receipts atomic.Int32
	started, finish := make(chan struct{}), make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request document
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("wrong automatic report body: %v", err)
			http.Error(w, "", 400)
			return
		}
		if r.URL.Path == "/runtime" {
			_, _ = w.Write([]byte(`{"access_token":"receipt-fixture"}`))
			return
		}
		items := request.objects("data")
		if r.URL.Path != "/subscriptions/auto-order/result" || r.Header.Get("Authorization") != "receipt-fixture" ||
			len(items) != 1 || objectField(items[0], "attributes").string("details") != "订购成功" ||
			objectField(items[0], "attributes").string("status") != "1" {
			t.Error("automatic receipt did not preserve original completion contract")
		}
		if receipts.Add(1) == 1 {
			close(started)
			select {
			case <-finish:
			case <-time.After(5 * time.Second):
				t.Error("overlapping report verification did not finish")
			}
			http.Error(w, "", 503)
			return
		}
		w.WriteHeader(204)
	}))
	defer server.Close()
	provider, err := WithCloudRuntime(nil, server.URL+"/runtime", "token", CloudCatalogSettings{SubscriptionReportURL: server.URL + "/subscriptions"})
	if err != nil {
		t.Fatal(err)
	}
	provider.cloudRuntime.client.Transport = server.Client().Transport
	mux := http.NewServeMux()
	RegisterWithStorage(mux, db, func(h http.Handler) http.Handler { return h }, nil, provider, legacyobject.ObjectStore{}, strings.Repeat("75", 32))
	call := appDeployFixture(t, mux)
	call("POST", CloudAccountPrefix+"/save", "owner", `{"useCommission":false,"enterprise":"enterprise","project":"owner","account":"receipt","secret":"fixture"}`, "200")
	model := call("POST", Prefix+"/save", "owner", `{"amName":"自动回传","amVersion":"1","amType":"app","share":"N","steps":[{"stepName":"开始","stepType":"startStep"}]}`, "200").string("data")
	call("POST", SubscribePrefix+"/config/save", "owner", `{"service":"auto","serviceName":"回传","projectId":"provision","amId":"`+model+`"}`, "200")
	const body = `{"data":[{"type":"subscribe","attributes":{"subscription_id":"auto-order","sub_subscription_id":"auto-sub","service_project_id":"owner","project_id":"consumer","enterprise_id":"ent","private_attrs":{}}}]}`
	const route = "/liveops/opsAppDeploy/auto/subcribe"
	type receiptResponse struct {
		body document
		err  error
	}
	first := make(chan receiptResponse, 1)
	go func() {
		data, err := appDeployRequest(mux, "POST", route, "owner", body)
		first <- receiptResponse{data, err}
	}()
	defer func() {
		select {
		case <-finish:
		default:
			close(finish)
		}
	}()
	select {
	case <-started:
	case reply := <-first:
		t.Fatal("first order did not reach result endpoint", reply)
	case <-time.After(5 * time.Second):
		t.Fatal("first report never started")
	}
	call("POST", route, "owner", body, "200")
	if receipts.Load() != 1 {
		t.Fatal("overlapping accepted orders both reported")
	}
	close(finish)
	if reply := <-first; reply.err != nil || reply.body.string("code") != "200" {
		t.Fatal("callback rejection must preserve the accepted order", reply)
	}
	var state, reportKey, reportedKey string
	if err := db.QueryRow(`
SELECT payload->>'status', coalesce(payload->>'reportKey',''), coalesce(payload->>'reportedKey','')
FROM liveops_deployment_doc WHERE family=$1 AND payload->>'subSubscriptionId'='auto-sub'`,
		subscriptionFamily).Scan(&state, &reportKey, &reportedKey); err != nil {
		t.Fatal(err)
	}
	if state != "success" || reportKey == "" || reportedKey != "" || receipts.Load() != 1 {
		t.Fatal("failed report was not distinguishable from completed local job", state, reportKey, reportedKey, receipts.Load())
	}
	call("POST", route, "owner", body, "200")
	call("POST", route, "owner", body, "200")
	if receipts.Load() != 2 {
		t.Fatal("completed callback was repeated or missing", receipts.Load())
	}
	var jobs int
	if err := db.QueryRow("SELECT count(*) FROM liveops_deployment_doc WHERE family=$1 AND payload->>'subSubscribeId'='auto-sub'", modelJobFamily).Scan(&jobs); err != nil || jobs != 1 {
		t.Fatal("receipt retry caused duplicate deployment", jobs, err)
	}
}

func TestAppModelJobTerminalSubscriptionReport(t *testing.T) {
	db := modelDB(t)
	var receipts atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input document
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Error(err)
			http.Error(w, "", 400)
			return
		}
		if r.URL.Path == "/runtime" {
			_, _ = w.Write([]byte(`{"access_token":"fixture-authorization"}`))
			return
		}
		receipts.Add(1)
		items := input.objects("data")
		if len(items) != 1 || r.URL.Path != "/subscription/group-order/result" ||
			r.Header.Get("Authorization") != "fixture-authorization" ||
			objectField(items[0], "attributes").string("details") != "订购失败" ||
			objectField(items[0], "attributes").string("status") != "2" {
			t.Error("completed run did not send original failure report")
		}
		w.WriteHeader(204)
	}))
	defer server.Close()
	provider, err := WithCloudRuntime(nil, server.URL+"/runtime", "token", CloudCatalogSettings{SubscriptionReportURL: server.URL + "/subscription"})
	if err != nil {
		t.Fatal(err)
	}
	provider.cloudRuntime.client.Transport = server.Client().Transport
	mux := http.NewServeMux()
	RegisterWithStorage(mux, db, func(next http.Handler) http.Handler { return next }, nil, provider, legacyobject.ObjectStore{}, strings.Repeat("75", 32))
	call := appDeployFixture(t, mux)
	call("POST", CloudAccountPrefix+"/save", "owner", `{"useCommission":false,"enterprise":"enterprise","project":"owner","account":"receipt","secret":"fixture"}`, "200")
	for _, row := range []struct{ family, id, payload string }{
		{modelGroupJobFamily, "group", `{"appId":"owner","status":"running","subSubscribeId":"leaf","groupMembers":[{"jobId":"one","status":"running"},{"jobId":"two","status":"running"}]}`},
		{modelJobFamily, "one", `{"appId":"owner","status":"running","groupId":"group"}`},
		{modelJobFamily, "two", `{"appId":"owner","status":"running","groupId":"group"}`},
		{subscriptionFamily, "order", `{"appId":"owner","jobId":"group","status":"running","subSubscriptionId":"leaf","type":"subscribe",
"attributes":{"service_project_id":"owner","subscription_id":"group-order"}}`},
	} {
		if _, err := db.Exec("INSERT INTO liveops_deployment_doc(family,id,payload) VALUES ($1,$2,$3::jsonb)", row.family, row.id, row.payload); err != nil {
			t.Fatal(err)
		}
	}
	call("POST", DeployPrefix+"/modifyJobStatus", "owner", `{"jobId":"one","newStatus":"fail"}`, "200")
	if receipts.Load() != 0 {
		t.Fatal("running group was reported as finished")
	}
	call("POST", DeployPrefix+"/modifyJobStatus", "owner", `{"jobId":"two","newStatus":"success"}`, "200")
	order := call("POST", SubscribePrefix+"/list", "owner", `{"id":"order"}`, "200").objects("data")[0]
	if receipts.Load() != 1 || order.string("status") != "fail" {
		t.Fatal("terminal group outcome was not acknowledged or persisted")
	}
}
