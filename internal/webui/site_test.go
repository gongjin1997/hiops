package webui

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPublishedBrowserAssets(t *testing.T) {
	site := Handler()
	var count, entries, adapted int
	for name, digest := range map[string]string{"liveops-shared-header.zip": "c19de67e65049e79f6961a97f123c3cc87aed255cecc7dc936f5aa6aa16e4bf7", "liveops-ui-1.9.13.296.zip": "6ba2e25e34df969ec273df856f0a4edb46c2e923e0df1cb5744bbeb02e22adf5"} {
		blob, err := files.ReadFile("releases/" + name)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(blob)
		if hex.EncodeToString(sum[:]) != digest {
			t.Fatal(name, "release digest")
		}
		z, err := zip.NewReader(bytes.NewReader(blob), int64(len(blob)))
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range z.File {
			if f.FileInfo().IsDir() || strings.HasSuffix(f.Name, ".sh") {
				continue
			}
			var path string
			if strings.HasPrefix(f.Name, "iam_ui/") {
				path = "/" + strings.TrimPrefix(f.Name, "iam_ui/")
			} else {
				path = "/liveops/" + strings.TrimPrefix(strings.TrimPrefix(f.Name, "liveops_ui/"), "liveops/")
			}
			if strings.HasSuffix(path, "/index.html") {
				path = strings.TrimSuffix(path, "index.html")
				entries++
			}
			response := httptest.NewRecorder()
			site.ServeHTTP(response, httptest.NewRequest("GET", path, nil))
			if response.Code != 200 {
				t.Fatalf("%s: %d", path, response.Code)
			}
			count++
			rd, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			original, err := io.ReadAll(rd)
			rd.Close()
			if err != nil {
				t.Fatal(err)
			}
			if strings.HasSuffix(path, "/") {
				body := response.Body.String()
				if strings.Count(body, scalableViewport) != 1 || strings.Contains(body, "maximum-scale") || strings.Contains(body, "user-scalable=0") {
					t.Fatal(path, "published page must allow zoom")
				}
				original = publishedViewport.ReplaceAllLiteral(original, []byte(scalableViewport))
				if path != "/liveops/systemcfg/" {
					adapted++
				}
			}
			switch path {
			case "/roma-web-common/header/js/romaBasic.js", "/liveops/common/header/js/romaBasic.js":
				adapted++
				want, err := files.ReadFile("navigation.js")
				if err != nil || !bytes.Equal(response.Body.Bytes(), want) {
					t.Fatal(path, "LiveOps header")
				}
			case "/liveops/systemcfg/":
				adapted++
				body := response.Body.String()
				if !strings.Contains(body, "/liveops/settings-entry.js") || !strings.Contains(body, "data-native-js=") || !strings.Contains(body, "data-module-js=") || strings.Contains(body, `<script src="/liveops/systemcfg/umi.`) {
					t.Fatal(path, "native/published router ownership")
				}
			case "/liveops/deployDelivers/p__deployDelivers__systemcfg__serviceConfig.41015de4.async.js":
				adapted++
				if !bytes.Equal(response.Body.Bytes(), deliveryPicker(original)) || bytes.Equal(response.Body.Bytes(), original) {
					t.Fatal(path, "storage picker initialization")
				}
			case "/liveops/systemcfg/p__systemcfg__saltManage.f321f423.async.js":
				adapted++
				want, err := saltMinionEntry(original)
				if err != nil || !bytes.Equal(response.Body.Bytes(), want) ||
					bytes.Count(want, []byte("location.search+"+`"#/systemcfg/saltMinions"`)) != 1 {
					t.Fatal(path, "Salt master toolbar must retain the selected environment when opening Minion bindings")
				}
			case "/liveops/systemcfg/p__systemcfg__column__addColumn.75b775a5.async.js":
				adapted++
				if !bytes.Equal(response.Body.Bytes(), columnVisibility(original)) || !bytes.Contains(response.Body.Bytes(), []byte("/menu/visibility-options")) {
					t.Fatal(path, "column editor missing its local visibility options")
				}
			case "/liveops/deployDelivers/p__deployDelivers__homePage.6577751d.async.js":
				adapted++
				if !bytes.Equal(response.Body.Bytes(), deliveryHomeChart(original)) || bytes.Equal(response.Body.Bytes(), original) {
					t.Fatal(path, "late chart response")
				}
			case largePublishedAsset:
				adapted++
				if !bytes.Equal(response.Body.Bytes(), ecrScopeLabels(original)) || !bytes.Contains(response.Body.Bytes(), []byte(`key:"projectId",value:"云资源范围 ID"`)) || !bytes.Contains(response.Body.Bytes(), []byte(`key:"accountId",label:"云账号 ID 不能为空"`)) {
					t.Fatal(path, "published ECR form must name the external cloud scope and account")
				}
			case "/liveops/appdeploy/p__roma__resourceInit.02ada26a.async.js":
				adapted++
				if !bytes.Equal(response.Body.Bytes(), resourceInitEntry(original)) || !bytes.Contains(response.Body.Bytes(), []byte("a&&a.childs?")) || bytes.Equal(response.Body.Bytes(), original) {
					t.Fatal(path, "empty volume catalog")
				}
			case "/liveops/nodemanage/":
				adapted++
				want, err := roleControlPage(original)
				if err != nil || !bytes.Equal(response.Body.Bytes(), want) || !bytes.Contains(want, []byte("/liveops/role-controls.js")) {
					t.Fatal(path, "missing node management controls")
				}
			case "/liveops/nodemanage/p__nodemanage__agent.da7e5f28.async.js", "/liveops/nodemanage/p__nodemanage__master.ca37de8d.async.js", "/liveops/nodemanage/p__nodemanage__router.0b486261.async.js":
				adapted++
				observers := 2
				if strings.Contains(path, "__master.") {
					observers = 1
				}
				if bytes.Count(response.Body.Bytes(), []byte("window.LiveOpsObserveDirectory")) != observers {
					t.Fatal(path, "missing directory observation callback")
				}
				if bytes.Count(response.Body.Bytes(), []byte("window.LiveOpsRoleAction")) != 1 || bytes.Equal(original, response.Body.Bytes()) {
					t.Fatal(path, "role action column missing")
				}
			case "/liveops/cmdb/vendors.b8d001bc.async.js":
				adapted++
				want, err := cmdbEnrollmentEntry(original)
				if err != nil || !bytes.Equal(response.Body.Bytes(), want) || !bytes.Contains(want, []byte(`"接入已有主机"`)) {
					t.Fatal(path, "CMDB host enrollment entry")
				}
			case "/liveops/cmdb/p__cmonitor__dynamicGroup__index.95b7b6a0.async.js":
				adapted++
				if !bytes.Equal(response.Body.Bytes(), dynamicGroupEntry(original)) || bytes.Equal(response.Body.Bytes(), original) {
					t.Fatal(path, "empty business group")
				}
			case "/liveops/p__liveapp__platform.10a124d8.async.js":
				adapted++
				if !bytes.Equal(response.Body.Bytes(), portalNavigation(original)) || !bytes.Contains(response.Body.Bytes(), []byte(`createElement("liveops-directory"`)) || bytes.Contains(response.Body.Bytes(), []byte("2021-01-13")) || bytes.Contains(response.Body.Bytes(), []byte("createElement(te,null)")) {
					t.Fatal(path, "portal navigation")
				}
			case "/liveops/p__liveapp__sendFile.45206d6f.async.js", "/liveops/p__liveapp__order.fbbeec91.async.js", "/liveops/p__liveapp__downloadFile.c9cda1f8.async.js":
				adapted++
				kind := "sendFile"
				if strings.Contains(path, "__order.") {
					kind = "order"
				} else if strings.Contains(path, "__downloadFile.") {
					kind = "downloadFile"
				}
				want, err := foundationRiskEntry(kind)(original)
				if err != nil || !bytes.Equal(response.Body.Bytes(), want) ||
					bytes.Contains(want, []byte(`"HCS"!==`)) ||
					!bytes.Contains(want, []byte("this.localRiskOrders=Array.isArray(t.orders)?t.orders:[]")) ||
					!bytes.Contains(want, []byte("this.disabled||this.__submit()")) ||
					bytes.Contains(want, []byte("t.attributes&&attributes.registryVO")) {
					t.Fatal(path, "foundation operation risk integration")
				}
				if kind == "sendFile" && bytes.Contains(want, []byte(`"200"===e.code?`)) {
					t.Fatal(path, "sendFile non-2xx response guard missing")
				}

			default:
				if strings.Contains(path, "/umi.") && strings.HasSuffix(path, ".js") && bytes.Contains(original, []byte("/roma-web/foundation/user")) {
					if !bytes.Equal(response.Body.Bytes(), nativeBusinessEntry(original)) || bytes.Contains(response.Body.Bytes(), []byte("/roma-web/foundation/user")) || !bytes.Contains(response.Body.Bytes(), []byte(`"/liveops/api/v1/logout",{method:"POST"}`)) {
						t.Fatal(path, "native session integration")
					}
					adapted++
					break
				}
				if !bytes.Equal(response.Body.Bytes(), original) {
					t.Fatalf("bytes differ for %s", path)
				}
			}
			if strings.HasSuffix(path, "/") && !strings.Contains(response.Header().Get("Content-Security-Policy"), "sha256-") {
				t.Fatal("missing original script hashes", path)
			}
		}
	}
	if count != 455 || entries != 8 || adapted != 34 {
		t.Fatalf("%d browser resources %d entry documents %d deployment adaptations", count, entries, adapted)
	}
	t.Logf("%d released resources, %d entry documents, %d runtime adaptations", count, entries, adapted)
	r := httptest.NewRecorder()
	site.ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/liveops/lndir.sh", nil))
	if r.Code != 404 {
		t.Fatal("unexpected installer route")
	}
}

func TestPublishedLoginIllustration(t *testing.T) {
	const original = "76faf32482753fa2440828a24aa81f216f9b158b05e1e6c7a9dae25da93e8f1c"
	w := httptest.NewRecorder()
	Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/liveops/ui/login-illustration.png", nil))
	digest := sha256.Sum256(w.Body.Bytes())
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/png" || hex.EncodeToString(digest[:]) != original {
		t.Fatal("Go must serve the released login illustration without alteration")
	}
}
