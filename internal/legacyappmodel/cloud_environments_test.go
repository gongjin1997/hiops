package legacyappmodel

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"liveops/internal/legacyobject"
)

// The single listener must resolve credentials for all incoming environments.
// The per-environment handler gets only its identities and explicitly fixed cloud operations.
func TestTenantResourceProviderComposition(t *testing.T) {
	lookup, err := DecodeTenantResourceProviders(`{"east":{"endpoint":"https://east.invalid/runtime","tokenKey":"token-e","ec2JobKey":"state-e","ec2DetailKey":"detail-e"},"west":{"endpoint":"https://west.invalid/runtime","tokenKey":"token-w","ec2JobKey":"state-w","ec2DetailKey":"detail-w"}}`)
	if err != nil {
		t.Fatal(err)
	}
	local, err := NewProvider("https://installed.invalid/report", "https://installed.invalid/dispatch", "test-only", "test-key")
	if err != nil {
		t.Fatal(err)
	}
	tokens := map[string]string{"east": "test-only-east-subscription-credential", "west": "test-only-west-subscription-credential"}
	var entries []subscriptionIngressBinding
	for env, token := range tokens {
		sum := sha256.Sum256([]byte(token))
		entries = append(entries, subscriptionIngressBinding{Project: env, AppID: env, Scope: "subscribe", Service: "catalog", Actor: "subscriber", Digest: hex.EncodeToString(sum[:])})
	}
	raw, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	registry, err := WithSubscriptionIngress(local, string(raw))
	if err != nil {
		t.Fatal(err)
	}
	root := registry.WithTenantResourceProvider(lookup["east"])
	if root.cloudRuntime != lookup["east"].cloudRuntime || root.report != local.report || root.dispatch != local.dispatch || root.token != local.token || registry.cloudRuntime != nil {
		t.Fatal("binding historical reads changed installed dispatch, reporting or the original registration")
	}
	if root.WithTenantResourceProvider(lookup["west"]) != root {
		t.Fatal("existing cloud binding was overwritten")
	}
	child := root.SubscriptionIngressFor("west", "west").WithTenantResourceProvider(lookup["west"])
	if child.cloudRuntime != lookup["west"].cloudRuntime || child.dispatch != nil || child.report != nil || child.token != "" || child.credentialKey != "" {
		t.Fatal("child used another environment's cloud or installed credentials")
	}
	for env, token := range tokens {
		r := httptest.NewRequest("POST", "/liveops/opsAppDeploy/catalog/subcribe", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		e, a, _, ok := root.SubscriptionPrincipal(r)
		if !ok || e != env || a != env {
			t.Fatal("outer subscription principal unavailable for", env)
		}
		_, _, _, ok = child.SubscriptionPrincipal(r)
		if ok != (env == "west") {
			t.Fatal("wrong inner subscription scope", env)
		}
	}
	if unregistered := root.SubscriptionIngressFor("absent", "absent").WithTenantResourceProvider(lookup["absent"]); unregistered != nil {
		t.Fatal("unregistered environment inherited a provider")
	}
}

func TestResourceCreateReplaysImportedOrderWithoutCreateProvider(t *testing.T) {
	db := modelDB(t)
	_, err := db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
 ($1,'tenant','{"appId":"owner","enterpriseId":"company","account":"account","projectId":"cloud-east","projectName":"East"}'),
 ($2,'manager','{"appId":"owner","tenantObject":{"enterprise":"company","account":"account"},"e4pObject":{"regionInfo":{"projectId":"cloud-east"}},"e4xObject":{}}'),
 ($3,'prior-tenant','{"appId":"owner","enterpriseId":"company","account":"account","projectId":"cloud-east","status":"running"}'),
 ($3,'prior-init','{"appId":"owner","enterpriseId":"company","account":"account","projectId":"cloud-east","status":"stop"}'),
 ($4,'t1','{"opsId":"prior-tenant","taskType":"resouce_apply_Master"}'),($4,'e1','{"opsId":"prior-init","taskType":"createHedsEC2"}')`,
		tenantFamily, tenantManagerFamily, resourceOrderFamily, resourceTaskFamily)
	if err != nil {
		t.Fatal(err)
	}
	m := http.NewServeMux()
	RegisterWithStorage(m, db, func(h http.Handler) http.Handler { return h }, nil, nil, legacyobject.ObjectStore{})
	call := appDeployFixture(t, m)
	requests := []struct{ path, body, id string }{
		{TenantPrefix + "/createSubTenant", `{"enterpriseId":"company","account":"account","projectId":"cloud-east"}`, "prior-tenant"},
		{ResourceStackPrefix + "/initToenv", `{"id":"manager","enterprise":"company","account":"account","projectId":"cloud-east","enterpriseName":"Company","accountName":"Account","projectName":"East"}`, "prior-init"},
	}
	for _, req := range requests {
		for range 2 {
			answer := call("POST", req.path, "owner", req.body, "200")
			if objectField(answer, "data").string("id") != req.id {
				t.Fatal("wrong imported order", req.id, answer)
			}
		}
		call("POST", req.path, "outside", req.body, "201")
	}
	if _, err = db.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
 ($1,'peer','{"appId":"owner","enterpriseId":"company","account":"account","projectId":"cloud-west","projectName":"cloud-east"}')`, tenantFamily); err != nil {
		t.Fatal(err)
	}
	// A display name used by a different tenant can no longer identify the
	// pre-submission order without an owned compute receipt.
	call("POST", requests[0].path, "owner", requests[0].body, "201")
	if _, err = db.Exec(`DELETE FROM liveops_deployment_doc WHERE family=$1`, resourceOrderFamily); err != nil {
		t.Fatal(err)
	}
	for _, req := range requests {
		call("POST", req.path, "owner", req.body, "201")
	}
	var count int
	if err = db.QueryRow("SELECT count(*) FROM liveops_deployment_doc WHERE family=$1", resourceOrderFamily).Scan(&count); err != nil || count != 0 {
		t.Fatalf("a recovery-only request created an order: %d %v", count, err)
	}
}
