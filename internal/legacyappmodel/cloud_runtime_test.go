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

func TestAppModelCloudAccountProviderCheck(t *testing.T) {
	db := modelDB(t)
	var calls atomic.Int32
	const serviceToken, password = "transient-provider-token", "fixture-cloud-password"
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/runtime" || r.Header.Get("appid") != "project" ||
			r.Header.Get("userid") != "createService" || r.Header.Get("appKey") != "token-operation" {
			t.Error("unexpected token gateway request metadata")
			http.Error(w, "", 400)
			return
		}
		var input document
		err := json.NewDecoder(r.Body).Decode(&input)
		data := objectField(input, "data")
		attrs := objectField(data, "attributes")
		if err != nil || data.string("type") != "JWT-Token" || attrs.string("method") != "CREATE" ||
			attrs.string("enterprise") != "enterprise" || attrs.string("project") != "project" ||
			attrs.string("account") != "manual" || attrs.string("secret") != password {
			t.Error("incorrect token request payload")
			http.Error(w, "", 400)
			return
		}
		if calls.Add(1) == 1 {
			_, _ = fmt.Fprintf(w, `{"code":"201","msg":%q}`, password)
			return
		}
		_, _ = fmt.Fprintf(w, `{"code":"200","data":{"access_token":%q}}`, serviceToken)
	}))
	defer upstream.Close()
	provider, err := WithCloudRuntime(nil, upstream.URL+"/runtime", "token-operation")
	if err != nil {
		t.Fatal(err)
	}
	provider.cloudRuntime.client.Transport = upstream.Client().Transport
	if _, err := WithCloudRuntime(nil, "http://example.invalid/", "token-operation"); err == nil {
		t.Fatal("cloud credential transmission allowed over plain HTTP")
	}
	mux := http.NewServeMux()
	RegisterWithStorage(mux, db, func(h http.Handler) http.Handler { return h }, nil, provider, legacyobject.ObjectStore{}, strings.Repeat("19", 32))
	call := appDeployFixture(t, mux)
	account := objectField(call("POST", CloudAccountPrefix+"/save", "owner", fmt.Sprintf(`{"useCommission":false,
"enterprise":"enterprise","project":"project","account":"manual","secret":%q}`, password), "200"), "data")
	target := fmt.Sprintf(`{"id":%q}`, account.string("id"))
	call("POST", CloudAccountPrefix+"/check", "outside", target, "201")
	if calls.Load() != 0 {
		t.Fatal("foreign check reached provider")
	}
	out := call("POST", CloudAccountPrefix+"/check", "owner", target, "201")
	if strings.Contains(fmt.Sprint(out), password) {
		t.Fatal("upstream error exposed a credential")
	}
	out = call("POST", CloudAccountPrefix+"/check", "owner", `{"enterprise":"enterprise","project":"project"}`, "200")
	if out.string("msg") != "Token获取正常" || strings.Contains(fmt.Sprint(out), serviceToken) || calls.Load() != 2 {
		t.Fatal("cloud account check did not acknowledge a verified token")
	}
}
