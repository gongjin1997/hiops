package legacyappmodel

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"liveops/internal/legacyobject"
)

func TestAppModelOriginalCloudAccountAuthorization(t *testing.T) {
	db := modelDB(t)
	var grants, revokes atomic.Int32
	var refuse, unavailable atomic.Bool
	fixture := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body document
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil ||
			r.Method != http.MethodPost || r.URL.Path != "/runtime" || r.Header.Get("appkey") != "batch-auth" ||
			r.Header.Get("appid") != "owner" || r.Header.Get("userid") != "trusted-account" ||
			r.Header.Get("Authorization") != "fixture-authorization" || r.Header.Get("Idempotency-Key") == "" ||
			body.string("appid") != "allowed" || fmt.Sprint(body["appKeys"]) != "[query-master save-master create-ecs query-ecs login]" ||
			len(body) != 3 {
			t.Error("authorization request did not match its original contract")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch body.string("isDelete") {
		case "false":
			grants.Add(1)
		case "true":
			revokes.Add(1)
		default:
			t.Error("incorrect authorization operation")
		}
		if refuse.Load() {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if unavailable.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(document{"code": "200"})
	}))
	defer fixture.Close()
	provider, err := WithCloudRuntime(nil, fixture.URL+"/runtime", "token", CloudCatalogSettings{
		AccountAuthKey: "batch-auth", AccountAuthToken: "fixture-authorization",
		AccountAuthProjects: "allowed", AccountAuthOperations: "query-master,save-master,create-ecs,query-ecs,login",
	})
	if err != nil {
		t.Fatal(err)
	}
	provider.cloudRuntime.client.Transport = fixture.Client().Transport
	mux := http.NewServeMux()
	RegisterWithStorage(mux, db, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("operator") == "" {
				r.Header.Set("LiveOps-Role", "admin")
			}
			h.ServeHTTP(w, r)
		})
	}, nil, provider, legacyobject.ObjectStore{}, strings.Repeat("19", 32))
	call := appDeployFixture(t, mux)
	const saveBody = `{"useCommission":false,"account":"connected","secret":"fixture-manual","enterprise":"company","project":"allowed"}`
	const saveRoute = CloudAccountPrefix + "/save"
	const deleteRoute = CloudAccountPrefix + "/delete"
	call("POST", saveRoute+"?operator=1", "owner", saveBody, "201")
	call("POST", saveRoute, "owner", strings.Replace(saveBody, "allowed", "foreign", 1), "201")
	if grants.Load() != 0 {
		t.Fatal("untrusted cloud project or operator reached Runtime")
	}
	created := objectField(call("POST", saveRoute, "owner", saveBody, "200"), "data")
	if created.string("accountAuthPhase") != "active" || created.string("secret") != "******" {
		t.Fatal("provider confirmation did not become the public connection state", created)
	}
	call("POST", saveRoute, "owner", strings.Replace(saveBody, "company", "different-enterprise", 1), "201")
	body := fmt.Sprintf(`{"id":%q}`, created.string("id"))
	call("POST", deleteRoute, "foreign", body, "201")
	call("POST", deleteRoute, "owner", fmt.Sprintf(`{"id":%q,"project":"different"}`, created.string("id")), "201")
	refuse.Store(true)
	call("POST", deleteRoute, "owner", body, "201")
	still := call("POST", CloudAccountPrefix+"/query", "owner", body, "200").objects("data")
	if len(still) != 1 || still[0].string("accountAuthPhase") != "active" {
		t.Fatal("rejected revocation removed the valid local connection")
	}
	refuse.Store(false)
	call("POST", deleteRoute, "owner", body, "200")
	call("POST", deleteRoute, "owner", body, "201")
	if grants.Load() != 1 || revokes.Load() != 2 {
		t.Fatal("unexpected provider write count", grants.Load(), revokes.Load())
	}
	unavailable.Store(true)
	call("POST", saveRoute, "owner", saveBody, "201")
	call("POST", saveRoute, "owner", saveBody, "201")
	pending := call("POST", CloudAccountPrefix+"/query", "owner", `{"project":"allowed"}`, "200").objects("data")
	if len(pending) != 1 || pending[0].string("accountAuthPhase") != "grant-unconfirmed" || grants.Load() != 2 {
		t.Fatal("uncertain remote authorization was retried or promoted", pending, grants.Load())
	}
}
