package legacyappmodel

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"liveops/internal/legacyobject"
)

func TestHistoricalTenantProjectRenameUsesMasterReceipt(t *testing.T) {
	const input = "{\"enterpriseId\":\"fixture-enterprise\",\"projectId\":\"fixture-cloud-project\",\"account\":\"fixture-account\"}"
	const env = "fixture-app"
	const orderID = "fixture-tenant-order"
	const taskID = "fixture-tenant-step"
	const computeID = "fixture-tenant-ec2"
	type testCase struct {
		name        string
		displayName string
		sourceApp   string
		receipt     string
		reverse     string
		secondOrder bool
		wantCode    string
		wantMessage string
	}
	for _, tc := range []testCase{
		{name: "display name changed", displayName: "new-name", receipt: computeID, wantCode: "200"},
		{name: "name alone with no receipt", displayName: "old-name", receipt: "", wantCode: "201", wantMessage: "历史租户订单归属待核对"},
		{name: "foreign cloud receipt", displayName: "old-name", sourceApp: "other-app", receipt: computeID, wantCode: "201", wantMessage: "历史租户订单归属待核对"},
		{name: "receipt belongs to another order", displayName: "old-name", receipt: computeID, reverse: "another-order", wantCode: "201", wantMessage: "历史租户订单归属待核对"},
		{name: "two orders claim the same receipt", displayName: "old-name", receipt: computeID, secondOrder: true, wantCode: "201", wantMessage: "历史租户订单归属待核对"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := modelDB(t)
			var calls atomic.Int32
			remote := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				t.Error("historical reservation issued a provider request")
				http.Error(w, "unexpected", http.StatusInternalServerError)
			}))
			defer remote.Close()
			raw, _ := json.Marshal(map[string]tenantRuntimeBinding{env: {
				Endpoint: remote.URL, TokenKey: "token", EC2JobKey: "status", EC2DetailKey: "detail",
			}})
			providers, err := DecodeTenantResourceProviders(string(raw))
			if err != nil {
				t.Fatal(err)
			}
			provider := providers[env]
			provider.cloudRuntime.catalog.EC2CreateKey = "create"
			provider.cloudRuntime.client.Transport = remote.Client().Transport
			cred := strings.Repeat("13", 32)
			newAPI := func() func(string, string, string, string, string) document {
				mux := http.NewServeMux()
				RegisterWithStorage(mux, db, func(h http.Handler) http.Handler { return h }, nil, provider, legacyobject.ObjectStore{}, cred)
				return appDeployFixture(t, mux)
			}
			account := "{\"useCommission\":false,\"enterprise\":\"fixture-enterprise\",\"project\":\"fixture-cloud-project\",\"account\":\"fixture-account\",\"secret\":\"synthetic-fixture\"}"
			newAPI()("POST", CloudAccountPrefix+"/save", env, account, "200")
			seed := func(family, id string, value document) {
				t.Helper()
				body, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec("INSERT INTO liveops_deployment_doc(family,id,payload) VALUES($1,$2,$3)", family, id, body); err != nil {
					t.Fatal(err)
				}
			}
			seed(tenantFamily, "fixture-profile", document{"appId": env, "enterpriseId": "fixture-enterprise", "projectId": "fixture-cloud-project", "projectName": tc.displayName, "account": "fixture-account"})
			seed(resourceOrderFamily, orderID, document{"id": orderID, "appId": env, "enterpriseId": "fixture-enterprise", "projectId": "old-name", "account": "fixture-account", "status": "running"})
			spec := []document{{"projectId": "fixture-cloud-project", "appid": "fixture-cloud-project", "account": "fixture-account", "enterprise": "fixture-enterprise"}}
			seed(resourceTaskFamily, taskID, document{"taskId": taskID, "opsId": orderID, "taskType": "resouce_apply_Master", "status": "running", "orderBy": 2, "macList": spec, "execBody": document{"taskId": tc.receipt}})
			compute := document{"id": computeID, "appid": "fixture-cloud-project", "createdAppid": env, "enterprise": "fixture-enterprise", "account": "fixture-account"}
			if tc.sourceApp != "" {
				compute["appId"] = tc.sourceApp
			}
			if tc.reverse != "" {
				compute["opsId"] = tc.reverse
			}
			seed(ec2TaskFamily, computeID, compute)
			if tc.secondOrder {
				seed(resourceOrderFamily, "other-order", document{"appId": env, "enterpriseId": "fixture-enterprise", "projectId": "old-name", "account": "fixture-account", "status": "running"})
				seed(resourceTaskFamily, "other-step", document{"opsId": "other-order", "taskType": "resouce_apply_Master", "status": "running", "orderBy": 2, "macList": spec, "execBody": document{"taskId": computeID}})
			}
			for range 2 {
				got := newAPI()("POST", TenantPrefix+"/createSubTenant", env, input, tc.wantCode)
				if tc.wantCode == "200" {
					if data := objectField(got, "data"); data.string("id") != orderID || data.string("projectId") != "old-name" {
						t.Fatal("wrong historical order", got)
					}
				} else if !strings.Contains(got.string("msg"), tc.wantMessage) {
					t.Fatal("unexpected refusal", got)
				}
			}
			// Source evidence is read-only, including uncertain or refused rows.
			if calls.Load() != 0 || historicalTenantDocumentCount(t, db, ec2TaskFamily) != 1 {
				t.Fatal("request generated a provider call or duplicated compute")
			}
			wantOrders := 1
			if tc.secondOrder {
				wantOrders++
			}
			if historicalTenantDocumentCount(t, db, resourceOrderFamily) != wantOrders {
				t.Fatal("request duplicated a resource order")
			}
		})
	}
}

func historicalTenantDocumentCount(t *testing.T, db *sql.DB, family string) int {
	t.Helper()
	var count int
	if err := db.QueryRow("SELECT count(*) FROM liveops_deployment_doc WHERE family=$1", family).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}
