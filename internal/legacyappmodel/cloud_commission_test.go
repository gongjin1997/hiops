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

func TestAppModelCloudCommission(t *testing.T) {
	db := modelDB(t)
	const secret, token, grant = "fixture-issuer-password", "fixture-issuer-token", "fixture-owner-grant"
	var issues, switches atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request document
		key := r.Header.Get("appkey")
		expectedApp := "issuer-project"
		switch key {
		case "images":
			expectedApp = "owner"
		case "types", "flavors":
			expectedApp = "delegated-project"
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || r.Method != http.MethodPost ||
			r.URL.Path != "/runtime" || r.Header.Get("appid") != expectedApp {
			t.Error("wrong commission request")
			http.Error(w, "", 400)
			return
		}
		data := objectField(request, "data")
		attrs := objectField(data, "attributes")
		switch r.Header.Get("appkey") {
		case "token":
			if data.string("type") != "JWT-Token" || attrs.string("account") != "issuer" ||
				attrs.string("secret") != secret || attrs.string("project") != "issuer-project" {
				t.Error("issuer token request does not match the registered credential")
			}
			issues.Add(1)
			_, _ = fmt.Fprintf(w, `{"access_token":%q}`, token)
		case "commission":
			if data.string("type") != "assumeRoleToken" || r.Header.Get("authorization") != token ||
				attrs.string("principal") != "delegated-project" {
				t.Error("wrong commission grant envelope")
			}
			switches.Add(1)
			switch attrs.string("roleName") {
			case "Manager":
				_, _ = fmt.Fprintf(w, `{"code":"403","message":%q}`, secret)
			case "Owner":
				_, _ = fmt.Fprintf(w, `{"code":"200","data":{"access_token":%q}}`, grant)
			default:
				t.Error("wrong requested cloud role")
				http.Error(w, "", 400)
			}
		case "images":
			if r.Header.Get("authorization") != grant || r.Header.Get("project") != "delegated-project" ||
				r.Header.Get("account") != "target" {
				t.Error("cloud images used the wrong delegated account or token")
			}
			_, _ = w.Write([]byte(`{"code":"200","data":{"data":[{"imageId":"delegated-image","imageName":"委托镜像"}]}}`))
		case "types", "flavors":
			var info document
			if err := json.Unmarshal([]byte(r.Header.Get("X-HIC-Info")), &info); err != nil ||
				r.Header.Get("authorization") != grant || r.Header.Get("account-id") != "target" ||
				r.Header.Get("userid") == "" || r.Header.Get("region-code") != "r" ||
				r.Header.Get("az-code") != "zone" || info.string("projectid") != "hic-id" {
				t.Error("delegated flavor query did not carry its original scoped fields")
			}
			if key == "types" {
				if r.Header.Get("biz-typ-code") != "compute" {
					t.Error("delegated flavor type request differs from old field contract")
				}
				_, _ = w.Write([]byte(`{"code":"200","data":{"data":[{"flavorTypeCode":"general","flavorTypeName":"通用"}]}}`))
			} else {
				if r.Header.Get("biz-type-code") != "compute" || r.Header.Get("flavor-type-code") != "general" {
					t.Error("delegated flavor request differs from old field contract")
				}
				_, _ = w.Write([]byte(`{"code":"200","data":{"data":[{"flavorCode":"small","vcpus":2}]}}`))
			}
		default:
			t.Error("unregistered commission operation")
			http.Error(w, "", 400)
		}
	}))
	defer server.Close()
	key := strings.Repeat("19", 32)
	access := func(h http.Handler) http.Handler { return h }
	mux := http.NewServeMux()
	RegisterWithStorage(mux, db, access, nil, nil, legacyobject.ObjectStore{}, key)
	issuer := objectField(appDeployFixture(t, mux)("POST", CloudAccountPrefix+"/save", "owner",
		fmt.Sprintf(`{"useCommission":false,"account":"issuer","enterprise":"enterprise-a","project":"issuer-project","secret":%q}`, secret), "200"), "data")
	configuration := CloudCatalogSettings{
		CommissionSwitchKey: "commission", CommissionIssuerID: issuer.string("id"), CommissionProjects: "delegated-project",
		ImageKey:       "images",
		FlavorTypesKey: "types", FlavorsKey: "flavors", Environment: "env", HICRegion: "hic",
	}
	provider, err := WithCloudRuntime(nil, server.URL+"/runtime", "token", configuration)
	if err != nil {
		t.Fatal(err)
	}
	broken := configuration
	broken.CommissionIssuerID = ""
	if _, err := WithCloudRuntime(nil, server.URL+"/runtime", "token", broken); err == nil {
		t.Fatal("partial deployment commission settings were accepted")
	}
	provider.cloudRuntime.client.Transport = server.Client().Transport
	mux = http.NewServeMux()
	RegisterWithStorage(mux, db, access, nil, provider, legacyobject.ObjectStore{}, key)
	call := appDeployFixture(t, mux)

	const route = CloudAccountPrefix + "/queryRoleCommissions"
	const input = `{"useCommission":true,"project":"delegated-project","issuerId":"browser-choice"}`
	call("POST", route, "foreign", input, "201")
	call("POST", route, "owner", `{"useCommission":true,"project":"project-denied"}`, "201")
	if issues.Load() != 0 || switches.Load() != 0 {
		t.Fatal("an unauthorized app or target reached Runtime")
	}
	roles := call("POST", route, "owner", input, "200")
	if fmt.Sprint(roles["data"]) != "[Owner]" || issues.Load() != 1 || switches.Load() != 2 {
		t.Fatal("cloud grant list did not distinguish confirmed and denied roles", roles)
	}
	_, err = db.Exec("INSERT INTO liveops_deployment_doc(family,id,payload) VALUES($1,$2,$3::jsonb)", cloudAccountFamily, "delegated",
		`{"appId":"owner","useCommission":true,"project":"delegated-project","commissionRole":"Owner","account":"target"}`)
	if err != nil {
		t.Fatal(err)
	}
	check := call("POST", CloudAccountPrefix+"/check", "owner", `{"id":"delegated"}`, "200")
	for _, sensitive := range []string{secret, token, grant} {
		if strings.Contains(fmt.Sprint(check), sensitive) {
			t.Fatal("cloud delegation leaked credential material")
		}
	}
	if issues.Load() != 2 || switches.Load() != 3 {
		t.Fatal("registered delegated account did not use its selected cloud role")
	}
	directory := call("POST", EC2Prefix+"/queryImages", "owner", `{"appId":"delegated-project","account":"target","region":"r","securityArea":"private"}`, "200").objects("data")
	if len(directory) != 1 || directory[0].string("imageId") != "delegated-image" || issues.Load() != 3 || switches.Load() != 4 {
		t.Fatal("registered delegated account could not read its actual image catalog", directory)
	}
	const flavorRequest = `{"appId":"delegated-project","account":"target","projectId":"hic-id","regionCode":"r","azCode":"zone","bizTypeCode":"compute","flavorTypeCode":"general"}`
	if out := call("POST", EC2Prefix+"/flavorTypes", "owner", flavorRequest, "200").objects("data"); len(out) != 1 || out[0].string("flavorTypeCode") != "general" {
		t.Fatal("registered delegated account did not read its actual flavor types", out)
	}
	if out := call("POST", EC2Prefix+"/flavors", "owner", flavorRequest, "200").objects("data"); len(out) != 1 || out[0].string("flavorCode") != "small" {
		t.Fatal("registered delegated account did not read its actual flavors", out)
	}
	if issues.Load() != 5 || switches.Load() != 6 {
		t.Fatal("cloud pickers did not use verified delegated tokens")
	}
	call("POST", CloudAccountPrefix+"/delete", "owner", fmt.Sprintf(`{"id":%q}`, issuer.string("id")), "201")
	const creation = `{"useCommission":true,"project":"delegated-project","enterprise":"new-enterprise","commissionRole":"Owner","account":"request-account","secret":"unused"}`
	conn := objectField(call("POST", CloudAccountPrefix+"/save", "owner", creation, "200"), "data")
	id := conn.string("id")
	if id == "" || conn.string("account") != "issuer" || conn.string("secret") != "******" {
		t.Fatal("commissioned connection did not use the server configured issuer", conn)
	}
	call("POST", CloudAccountPrefix+"/save", "owner", creation, "201")
	change := fmt.Sprintf(`{"id":%q,"useCommission":true,"commissionRole":"Manager"}`, id)
	call("POST", CloudAccountPrefix+"/update", "owner", change, "201")
	change = fmt.Sprintf(`{"id":%q,"useCommission":true,"commissionRole":"Owner","projectName":"已更新"}`, id)
	call("POST", CloudAccountPrefix+"/update", "foreign", change, "201")
	conn = objectField(call("POST", CloudAccountPrefix+"/update", "owner", change, "200"), "data")
	if conn.string("projectName") != "已更新" || conn.string("commissionRole") != "Owner" {
		t.Fatal("commission update did not persist verified delegation", conn)
	}
	var private bool
	if err := db.QueryRow(`SELECT payload ?| ARRAY['sealedSecret','secret','authorization','access_token','token']
FROM liveops_deployment_doc WHERE family=$1 AND id=$2`, cloudAccountFamily, id).Scan(&private); err != nil || private {
		t.Fatal("commissioned account persisted transient credentials or token", err)
	}
	call("POST", CloudAccountPrefix+"/update", "owner", fmt.Sprintf(`{"id":%q,"useCommission":false,"account":"selected-user","secret":"******"}`, id), "201")
	manual := fmt.Sprintf(`{"id":%q,"useCommission":false,"account":"selected-user","secret":"replacement"}`, id)
	call("POST", CloudAccountPrefix+"/update", "foreign", manual, "201")
	converted := objectField(call("POST", CloudAccountPrefix+"/update", "owner", manual, "200"), "data")
	if converted.string("useCommission") != "false" || converted.string("account") != "selected-user" ||
		converted.string("project") != "delegated-project" || converted.string("enterprise") != "new-enterprise" || converted.string("secret") != "******" {
		t.Fatal("switch to manual changed the identity scope or exposed the replacement secret", converted)
	}
	var mode string
	var sealed bool
	if err := db.QueryRow("SELECT payload->>'credentialMode', payload ? 'sealedSecret' FROM liveops_deployment_doc WHERE family=$1 AND id=$2",
		cloudAccountFamily, id).Scan(&mode, &sealed); err != nil || mode != "manual" || !sealed {
		t.Fatal("switch to manual did not persist encrypted replacement", mode, sealed, err)
	}
	appBody := fmt.Sprintf(`{"id":%q}`, id)
	call("POST", CloudAccountPrefix+"/delete", "foreign", appBody, "201")
	call("POST", CloudAccountPrefix+"/delete", "owner", appBody, "200")
	call("POST", CloudAccountPrefix+"/check", "owner", appBody, "201")

}
