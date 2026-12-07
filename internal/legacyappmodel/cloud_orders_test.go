package legacyappmodel

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"liveops/internal/legacyobject"
)

func TestAppModelCloudServiceOrder(t *testing.T) {
	db := modelDB(t)
	const secret, token = "fixture-cloud-secret", "fixture-cloud-token"
	var requestCount atomic.Int32
	requestStarted, allowReceipt := make(chan struct{}), make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body document
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.Method != http.MethodPost || r.URL.Path != "/runtime" {
			t.Error("wrong order provider request")
			http.Error(w, "", 400)
			return
		}
		switch r.Header.Get("appKey") {
		case "token":
			attrs := objectField(objectField(body, "data"), "attributes")
			if attrs.string("secret") != secret || attrs.string("account") != "workload" || attrs.string("project") != "cloud-project" {
				t.Error("workload account authentication did not use the registered credential")
			}
			_, _ = fmt.Fprintf(w, `{"code":"200","data":{"access_token":%q}}`, token)
		case "create-order":
			items := body.objects("data")
			if r.Header.Get("Accept") != "application/json;charset=utf-8;version=2" ||
				r.Header.Get("Authorization") != token || r.Header.Get("appid") != "owner" || r.Header.Get("userid") == "" ||
				len(items) != 1 || items[0].string("type") != "open service service-a" {
				t.Error("wrong Runtime request headers or order type")
				http.Error(w, "", 400)
				return
			}
			attrs := objectField(items[0], "attributes")
			spec := objectField(attrs, "private_attrs")
			if attrs.string("_cloud_provider") != "cloud-a" || attrs.string("_bundle_id") != "owner" ||
				attrs.string("_service_project_id") != "owner" || attrs.string("_resource_type") != "ec2instance" ||
				attrs.string("_numbers") != "2" || attrs.string("_region") != "r1" || attrs.string("_az") != "az1" ||
				spec.string("flavor") != "standard" || spec["properties"] != nil || strings.Contains(fmt.Sprint(spec), "sensitive") {
				t.Error("wrong subscription attributes")
				http.Error(w, "", 400)
				return
			}
			requestCount.Add(1)
			switch attrs.string("_order_id") {
			case "order-1":
				close(requestStarted)
				select {
				case <-allowReceipt:
				case <-time.After(4 * time.Second):
					t.Error("concurrent order check timed out")
					http.Error(w, "", 504)
					return
				}
				_, _ = w.Write([]byte(`{"code":"200","data":{"data":[{"attributes":{"sub_subscription_id":"sub-1","subscription_id":"root-1","resource_hrns":["cloud-resource-1"]}}]}}`))
			case "order-2":
				_, _ = w.Write([]byte(`{"code":"200","data":{"data":[]}}`))
			case "":
				if _, present := attrs["_order_id"]; present {
					t.Error("an order number was sent for a legacy anonymous request")
				}
				_, _ = w.Write([]byte(`{"code":"200","data":{"data":[{"attributes":{"sub_subscription_id":"sub-legacy","subscription_id":"root-legacy","resource_hrns":[{"hrn":"resource-instance"}]}}]}}`))
			default:
				t.Error("unexpected order reached the provider")
				http.Error(w, "", 400)
			}
		default:
			t.Error("unregistered cloud Runtime operation")
			http.Error(w, "", 400)
		}
	}))
	defer server.Close()
	provider, err := WithCloudRuntime(nil, server.URL+"/runtime", "token", CloudCatalogSettings{
		OrderCreateKey: "create-order", OrderAccountID: "workload-fixture-id", DefaultCloud: "cloud-a",
	})
	if err != nil {
		t.Fatal(err)
	}
	provider.cloudRuntime.client.Transport = server.Client().Transport
	key := strings.Repeat("19", 32)
	sealed, err := legacyobject.SealCredential(key, cloudCredentialOwner("owner", "workload-fixture-id"), secret)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(document{"appId": "owner", "id": "workload-fixture-id", "credentialMode": "manual",
		"useCommission": false, "enterprise": "enterprise-a", "project": "cloud-project", "account": "workload",
		"sealedSecret": base64.StdEncoding.EncodeToString(sealed)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO liveops_deployment_doc(family,id,payload) VALUES($1,$2,$3::jsonb)", cloudAccountFamily, "workload-fixture-id", data); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	RegisterWithStorage(mux, db, func(h http.Handler) http.Handler { return h }, nil, provider, legacyobject.ObjectStore{}, key)
	call := appDeployFixture(t, mux)
	for _, app := range []string{"owner", "foreign"} {
		modelID := call("POST", Prefix+"/save", app, `{"amName":"开通模板","amVersion":"1","amType":"app","share":"N","steps":[{"stepType":"startStep","stepName":"开始"}]}`, "200").string("data")
		call("POST", OpenServicePrefix+"/addOpenServer", app, fmt.Sprintf(`{"serverName":"service-a","serverCode":"a","appModelID":%q,"accountInfo":[{"name":"enterprise-a"}],
"machineInfo":{"value":{"region":"r1","availability_zone":"az1","machineNum":2,"flavor":"standard","token":"sensitive","properties":{"password":"sensitive"},"disks":[[{"Password":"sensitive"}]]}}}`, modelID), "200")
	}
	const route = MetaSourcePrefix + "/createSubService"
	const first = `{"orderId":"order-1","serviceProjectId":"owner","enterpriseAccount":"enterprise-a","type":"service-a"}`
	call("POST", route, "foreign", first, "201")
	call("POST", route, "foreign", strings.Replace(first, "owner", "foreign", 1), "201")

	type asyncResult struct {
		out document
		err error
	}
	pending := make(chan asyncResult, 1)
	go func() {
		out, err := appDeployRequest(mux, "POST", route, "owner", first)
		pending <- asyncResult{out, err}
	}()
	select {
	case <-requestStarted:
	case response := <-pending:
		t.Fatalf("order did not reach Runtime: %v (%v)", response.out, response.err)
	case <-time.After(5 * time.Second):
		t.Fatal("order did not start")
	}
	unblock := func() {
		select {
		case <-allowReceipt:
		default:
			close(allowReceipt)
		}
	}
	defer unblock()
	list := call("POST", MetaSourcePrefix+"/queryOpSubs", "owner", `{"orderId":"order-1"}`, "200").objects("data")
	if len(list) != 1 || list[0].string("status") != "dispatching" {
		t.Fatal("order was not persisted before provider request")
	}
	call("POST", route, "owner", first, "201")
	unblock()
	accepted := <-pending
	receipt := objectField(accepted.out, "data")
	if accepted.err != nil || accepted.out.string("code") != "200" || receipt.string("subId") != "sub-1" ||
		receipt.string("subScriptionId") != "root-1" || receipt.string("status") != "accepted" || receipt["privateAttrs"] != nil {
		t.Fatal("order receipt missing or unsafe", accepted)
	}
	replayed := objectField(call("POST", route, "owner", first, "200"), "data")
	if receipt.string("dataId") != replayed.string("dataId") || requestCount.Load() != 1 {
		t.Fatal("same order was submitted more than once")
	}
	second := strings.Replace(first, "order-1", "order-2", 1)
	call("POST", route, "owner", second, "201")
	call("POST", route, "owner", second, "201")
	out := call("POST", MetaSourcePrefix+"/queryOpSubs", "owner", `{"orderId":"order-2"}`, "200").objects("data")
	if len(out) != 1 || out[0].string("status") != "unconfirmed" || out[0].string("subId") != "" || requestCount.Load() != 2 {
		t.Fatal("missing receipt was accepted or retried")
	}
	if out := call("POST", MetaSourcePrefix+"/queryOpSubs", "foreign", `{"orderId":"order-1"}`, "200"); out.string("total") != "0" {
		t.Fatal("order was visible to a different application")
	}
	legacy := `{"serviceProjectId":"owner","enterpriseAccount":"enterprise-a","type":"service-a"}`
	for i := 0; i < 2; i++ {
		r := httptest.NewRequest(http.MethodPost, route, strings.NewReader(legacy))
		r.Header.Set("appid", "owner")
		r.Header.Set("userid", "trusted-account")
		r.Header.Set("Idempotency-Key", "legacy-request")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		result, err := decodeDocument(w.Body.Bytes())
		row := objectField(result, "data")
		hrns := row.objects("resourceHrns")
		if err != nil || result.string("code") != "200" || row.string("orderId") != "" || row.string("subId") != "sub-legacy" ||
			len(hrns) != 1 || hrns[0].string("hrn") != "resource-instance" {
			t.Fatal("legacy order or original object HRN receipt was not retained", result, err)
		}
	}
	if requestCount.Load() != 3 {
		t.Fatal("no-order-id retry dispatched a duplicate provider write", requestCount.Load())
	}
}
