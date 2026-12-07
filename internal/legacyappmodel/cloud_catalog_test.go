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

func TestAppModelCloudRuntimeCatalog(t *testing.T) {
	db := modelDB(t)
	var tokens, queries atomic.Int32
	const token = "fixture-iam-token"
	mock := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("appKey")
		if r.Method != http.MethodPost || r.URL.Path != "/runtime" {
			t.Error("incorrect Runtime request")
			w.WriteHeader(400)
			return
		}
		if key == "token" {
			tokens.Add(1)
			_, _ = fmt.Fprintf(w, `{"code":"200","data":{"access_token":%q}}`, token)
			return
		}
		queries.Add(1)
		if r.Header.Get("Authorization") != token {
			t.Error("missing original authorization header")
		}
		switch key {
		case "images":
			if r.Header.Get("appid") != "owner" || r.Header.Get("project") != "cloud-project" || r.Header.Get("account") != "service-account" ||
				r.Header.Get("biztype") != "compute" || r.Header.Get("regioncode") != "region-2" || r.Header.Get("flavortype") != "performance" ||
				r.Header.Get("securityareacode") != "private" || r.Header.Get("type") != "public" {
				t.Error("image request fields did not match the released contract")
			}
			_, _ = fmt.Fprint(w, `{"code":"200","data":{"code":"200","data":[{"imageId":"img","imageName":"平台镜像","volumes":[{"volume_size":40,"secret":"never-expose"}],"password":"never-expose"}]}}`)
		case "types", "flavors":
			var info document
			err := json.Unmarshal([]byte(r.Header.Get("X-HIC-Info")), &info)
			if err != nil || info.string("userid") != "trusted-account" || info.string("projectid") != "cloud-id" ||
				r.Header.Get("appid") != "cloud-project" || r.Header.Get("userid") != "trusted-account" || r.Header.Get("account-id") != "service-account" ||
				r.Header.Get("X-HIC-Scope") != "internal" || r.Header.Get("X-HIC-Rtype") != "sync" ||
				r.Header.Get("X-HIC-Env") != "fixture-env" || r.Header.Get("X-HIC-Region") != "fixture-region" ||
				r.Header.Get("region-code") != "region-2" || r.Header.Get("az-code") != "zone-1" {
				t.Error("flavor request fields did not match the released contract")
			}
			if key == "types" {
				if r.Header.Get("biz-typ-code") != "compute" {
					t.Error("missing original flavor-types operation field")
				}
				_, _ = fmt.Fprint(w, `{"code":"200","data":{"data":[{"flavorTypeCode":"performance","flavorTypeName":"性能型","token":"never-expose"}]}}`)
			} else {
				if r.Header.Get("biz-type-code") != "compute" || r.Header.Get("flavor-type-code") != "performance" {
					t.Error("missing original flavors operation fields")
				}
				_, _ = fmt.Fprint(w, `{"code":"200","data":{"data":[{"flavorCode":"8c16g","vcpus":8,"ram":16384}]}}`)
			}
		default:
			t.Error("unexpected Runtime key")
			w.WriteHeader(400)
		}
	}))
	defer mock.Close()
	provider, err := WithCloudRuntime(nil, mock.URL+"/runtime", "token", CloudCatalogSettings{
		ImageKey: "images", FlavorTypesKey: "types", FlavorsKey: "flavors", Environment: "fixture-env", HICRegion: "fixture-region",
	})
	if err != nil {
		t.Fatal(err)
	}
	provider.cloudRuntime.client.Transport = mock.Client().Transport
	mux := http.NewServeMux()
	RegisterWithStorage(mux, db, func(h http.Handler) http.Handler { return h }, nil, provider, legacyobject.ObjectStore{}, strings.Repeat("20", 32))
	call := appDeployFixture(t, mux)
	call("POST", CloudAccountPrefix+"/save", "owner", `{"useCommission":false,"enterprise":"enterprise","project":"cloud-project","account":"service-account","secret":"fixture-password"}`, "200")
	const params = `"appId":"cloud-project","account":"service-account","projectId":"cloud-id","bizTypeCode":"compute","regionCode":"region-2",
"azCode":"zone-1","flavorTypeCode":"performance","type":"public","securityArea":"private"`
	input := "{" + params + "}"
	call("POST", EC2Prefix+"/queryImages", "outside", input, "201")
	if tokens.Load() != 0 || queries.Load() != 0 {
		t.Fatal("outside environment reached provider")
	}
	for endpoint, field := range map[string][2]string{
		"/queryImages": {"imageId", "img"}, "/flavorTypes": {"flavorTypeCode", "performance"}, "/flavors": {"flavorCode", "8c16g"},
	} {
		result := call("POST", EC2Prefix+endpoint, "owner", input, "200")
		rows := result.objects("data")
		if len(rows) != 1 || rows[0].string(field[0]) != field[1] || strings.Contains(fmt.Sprint(result), "never-expose") || strings.Contains(fmt.Sprint(result), token) {
			t.Fatal("incorrect catalog projection", endpoint, field)
		}
	}
	if tokens.Load() != 3 || queries.Load() != 3 {
		t.Fatal(tokens.Load(), queries.Load())
	}
}
