package app

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"hiops/internal/delivery/wire"
	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
)

func TestV535SpecificationsHistorySwitchExpansionAndOpLogPostgres(t *testing.T) {
	const app = "v535-spec-app"
	s, h := projectionServer(t, Options{LegacyAppID: app})
	admin := loginProjectionUser(t, h, "admin")

	// All 7 new/updated 535 model routes + operationLogManager/add must reject unauthenticated calls.
	for _, tc := range []struct {
		method string
		path   string
	}{
		{"GET", httpx.LegacyPrefix + "/model/api/deploy/service/specification/view?templateMatch=stack-x"},
		{"POST", httpx.LegacyPrefix + "/model/api/deploy/service/specification/change/specification?templateMatch=stack-x&specificationType=ha"},
		{"POST", httpx.LegacyPrefix + "/model/api/deploy/service/specification/saveas/specification?templateMatch=stack-x&specificationType=ha"},
		{"DELETE", httpx.LegacyPrefix + "/model/api/deploy/service/specification/delete/specification?templateMatch=stack-x&specificationType=ha"},
		{"GET", httpx.LegacyPrefix + "/model/api/deploy/specification/history?pageNum=1&pageSize=10"},
		{"GET", httpx.LegacyPrefix + "/model/api/deploy/specification/history/mapping/prev?mapping=stack-x"},
		{"GET", httpx.LegacyPrefix + "/model/api/deploy/expansion/iac/template/query?nameStrs=stack-x"},
		{"POST", httpx.LegacyPrefix + "/system/api/operationLogManager/add"},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString("{}"))
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s %s expected 401, got %d", tc.method, tc.path, rec.Code)
		}
	}

	// Seed a service catalog record so specification validation succeeds.
	if _, err := mainEnvDB(t, s).Exec(`INSERT INTO delivery_services(id,service_name,app_id,template_match,created_by,last_updated_by,created_time,last_updated_time)
 VALUES('cat-v535-1','订单服务',$1,'stack-order','admin','admin',now(),now())`, app); err != nil {
		t.Fatal(err)
	}

	// 1. Create a default specification.
	var createOut httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/model/api/deploy/service/specification", httpx.PortalInput{
		"serviceName":   "订单服务",
		"appId":         app,
		"templateMatch": "stack-order",
		"parameterName": "OrderApi",
		"cpuApply":      "500m",
		"cpuLimit":      "1",
		"memoryApply":   "512Mi",
		"memoryLimit":   "1Gi",
		"nodeApply":     2,
		"description":   "base spec",
	}, admin, 200, &createOut)
	if createOut["code"] != "200" {
		t.Fatalf("create specification failed: %+v", createOut)
	}
	specID, _ := createOut["data"].(string)
	if specID == "" {
		t.Fatalf("expected spec id, got: %+v", createOut)
	}

	// 2. Update specification (records 'update' history).
	var putOut httpx.PortalInput
	identityRequest(t, h, "PUT", httpx.LegacyPrefix+"/model/api/deploy/service/specification", httpx.PortalInput{
		"id":            specID,
		"serviceName":   "订单服务",
		"appId":         app,
		"templateMatch": "stack-order",
		"parameterName": "OrderApi",
		"cpuApply":      "750m",
		"cpuLimit":      "2",
		"memoryApply":   "512Mi",
		"memoryLimit":   "2Gi",
		"nodeApply":     3,
		"description":   "scaled spec",
	}, admin, 200, &putOut)
	if putOut["code"] != "200" {
		t.Fatalf("update specification failed: %+v", putOut)
	}

	// 3. Save-as a new specificationType '高可用规格' (cloned as enableTag='0', records 'saveas' history).
	var saveAsOut httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/model/api/deploy/service/specification/saveas/specification?templateMatch=stack-order&specificationType=%E9%AB%98%E5%8F%AF%E7%94%A8%E8%A7%84%E6%A0%BC", nil, admin, 200, &saveAsOut)
	if saveAsOut["code"] != "200" {
		t.Fatalf("saveAsSpecification failed: %+v", saveAsOut)
	}

	// Verify list returns specificationTypeList with both types.
	var listOut httpx.PortalInput
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/model/api/deploy/service/specification?templateMatch=stack-order", nil, admin, 200, &listOut)
	if listOut["code"] != "200" {
		t.Fatalf("listSpecifications failed: %+v", listOut)
	}
	listData := listOut["data"].(map[string]any)
	sums := listData["sum"].([]any)
	if len(sums) != 1 {
		t.Fatalf("expected 1 sum row, got: %+v", listData)
	}
	typeList, _ := sums[0].(map[string]any)["specificationTypeList"].([]any)
	if len(typeList) != 2 {
		t.Fatalf("expected 2 specification types in sum, got: %+v", sums[0])
	}

	// 4. Reject deleting active '默认规格'.
	var badDel httpx.PortalInput
	identityRequest(t, h, "DELETE", httpx.LegacyPrefix+"/model/api/deploy/service/specification/delete/specification?templateMatch=stack-order&specificationType=%E9%BB%98%E8%AE%A4%E8%A7%84%E6%A0%BC", nil, admin, 200, &badDel)
	if badDel["code"] == "200" {
		t.Fatalf("expected deleting active specification type to fail, got: %+v", badDel)
	}

	// 5. Switch active specification to '高可用规格'.
	var chgOut httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/model/api/deploy/service/specification/change/specification", httpx.PortalInput{
		"templateMatch":     "stack-order",
		"specificationType": "高可用规格",
	}, admin, 200, &chgOut)
	if chgOut["code"] != "200" {
		t.Fatalf("changeSpecification failed: %+v", chgOut)
	}

	// 6. Verify 535 GET /view returns active specification parameters AND legacy POST /view still works.
	var getViewOut httpx.PortalInput
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/model/api/deploy/service/specification/view?templateMatch=stack-order", nil, admin, 200, &getViewOut)
	if getViewOut["code"] != "200" {
		t.Fatalf("GET /view failed: %+v", getViewOut)
	}
	viewItems, _ := getViewOut["data"].([]any)
	if len(viewItems) != 5 {
		t.Fatalf("expected 5 active spec parameters from GET /view, got %d (%+v)", len(viewItems), viewItems)
	}

	// 7. Delete now-inactive '默认规格' (records 'delete_type' history).
	var delTypeOut httpx.PortalInput
	identityRequest(t, h, "DELETE", httpx.LegacyPrefix+"/model/api/deploy/service/specification/delete/specification?templateMatch=stack-order&specificationType=%E9%BB%98%E8%AE%A4%E8%A7%84%E6%A0%BC", nil, admin, 200, &delTypeOut)
	if delTypeOut["code"] != "200" {
		t.Fatalf("delete inactive specificationType failed: %+v", delTypeOut)
	}

	// 8. Query paginated specification history.
	var histOut httpx.PortalInput
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/model/api/deploy/specification/history?pageNum=1&pageSize=20&templateMatch=stack-order", nil, admin, 200, &histOut)
	if histOut["code"] != "200" {
		t.Fatalf("query specification history failed: %+v", histOut)
	}
	histData := histOut["data"].(map[string]any)
	histList := histData["list"].([]any)
	if len(histList) < 4 {
		t.Fatalf("expected >=4 history rows (add,update,saveas,delete_type), got %d (%+v)", len(histList), histList)
	}

	// 9. Query mapping/prev.
	var prevOut httpx.PortalInput
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/model/api/deploy/specification/history/mapping/prev?mapping=stack-order", nil, admin, 200, &prevOut)
	if prevOut["code"] != "200" {
		t.Fatalf("prev mapping query failed: %+v", prevOut)
	}
	prevMap := prevOut["data"].(map[string]any)
	if items, _ := prevMap["stack-order"].([]any); len(items) == 0 {
		t.Fatalf("expected prev specs for stack-order, got: %+v", prevMap)
	}

	// 10. Query expansion IaC templates.
	var expOut httpx.PortalInput
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/model/api/deploy/expansion/iac/template/query?nameStrs=stack-order", nil, admin, 200, &expOut)
	if expOut["code"] != "200" {
		t.Fatalf("expansion query failed: %+v", expOut)
	}
	expList, _ := expOut["data"].([]any)
	if len(expList) == 0 {
		t.Fatalf("expected >=1 expansion template match, got: %+v", expOut)
	}

	// 11. POST system operationLogManager/add + verify queryable.
	var addLogOut httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/system/api/operationLogManager/add", httpx.PortalInput{
		"operation": "v535.spec.switch",
		"method":    "DeployServiceSpecificationController.changeSpecification",
		"params":    `{"templateMatch":"stack-order","specificationType":"高可用规格"}`,
		"ipStr":     "192.168.2.162",
	}, admin, 200, &addLogOut)
	if addLogOut["status"] != "0000" {
		t.Fatalf("addOperationLog failed: %+v", addLogOut)
	}

	var queryLogOut httpx.PortalInput
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/system/api/operationLogManager?operation=v535.spec.switch&pageNum=1&pageSize=10", nil, admin, 200, &queryLogOut)
	if queryLogOut["status"] != "0000" || queryLogOut["total"] != float64(1) {
		t.Fatalf("expected 1 queried operation log, got: %+v", queryLogOut)
	}
}

func TestV535ThirdPartyKittingMinIOSigV4AndEnvRegistryPrivateTLSPostgres(t *testing.T) {
	const app = "v535-kit-app"
	const bucket = "kitting-minio"
	const version = "2.5.0"

	var mu sync.Mutex
	sigV4Count := 0
	objects := map[string]string{
		version + "/kitting.json": `{
			"id": "kit-250",
			"name": "demo-suite",
			"version": "2.5.0",
			"kitting_type": "standard",
			"artifactory": [
				{"type": "package", "tag_info": "App&NZ", "service_name": "orders", "name": "orders-app", "path": "apps/orders.tar.gz"}
			]
		}`,
		version + "/third_party/thirdpackage.json": `{
			"artifactory": [
				{"Type": "third-package", "tag_info": "Third-party&NZ", "microservice_name": "redis", "name": "redis-7", "path": "third_party/redis-7.zip"},
				{"Type": "third-package", "tag_info": "Third-party&UZ", "microservice_name": "nginx", "name": "nginx-1.26", "path": "third_party/nginx.tar.gz"}
			]
		}`,
	}

	minioSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		mu.Lock()
		sigV4Count++
		mu.Unlock()
		key := strings.TrimPrefix(r.URL.Path, "/"+bucket+"/")
		if body, ok := objects[key]; ok {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer minioSrv.Close()

	s, h := projectionServer(t, Options{
		LegacyAppID: app,
		Delivery: wire.Options{
			Storage: objectstore.ObjectStore{
				Endpoint:         minioSrv.URL,
				DefaultBucket:    bucket,
				AccessKey:        "minioadmin",
				SecretKey:        "miniosecret",
				Region:           "us-east-1",
				SignatureVersion: "v4",
			},
			VersionSourceBucket: bucket,
		},
	})
	admin := loginProjectionUser(t, h, "admin")

	envDB := mainEnvDB(t, s)
	// Seed a deployment project for resolveModelKitting.
	if _, err := envDB.Exec(`INSERT INTO delivery_projects(id,name,"version",created_by,last_updated_by,created_time,last_updated_time)
 VALUES('proj-v535-1','V535 Kit',$1,'admin','admin',now(),now())`, version); err != nil {
		t.Fatal(err)
	}

	var resolveOut httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/model/api/project/manage/resolve", httpx.PortalInput{
		"projectId": "proj-v535-1",
		"version":   version,
		"jsonPath":  version + "/kitting.json",
	}, admin, 200, &resolveOut)
	if resolveOut["code"] != "200" {
		t.Fatalf("resolveModelKitting failed: %+v", resolveOut)
	}
	resData := resolveOut["data"].(map[string]any)
	if count, _ := resData["count"].(float64); count < 3 {
		t.Fatalf("expected main + 2 third-party kitting items (>=3), got: %+v", resData)
	}

	var tpItemCount int
	if err := envDB.QueryRow(`SELECT count(*) FROM delivery_package_items WHERE version_id='proj-v535-1' AND metadata->>'thirdParty'='true'`).Scan(&tpItemCount); err != nil || tpItemCount != 2 {
		t.Fatalf("expected 2 third-party items in delivery_package_items, got count=%d err=%v", tpItemCount, err)
	}

	var tpCount int
	if err := envDB.QueryRow(`SELECT count(*) FROM delivery_third_party_packages WHERE version=$1`, version).Scan(&tpCount); err != nil || tpCount != 2 {
		t.Fatalf("expected 2 project_third_party rows, got count=%d err=%v", tpCount, err)
	}

	// Verify Migration 97 allowInsecureHttp persistence on environment registry API.
	regPath := testSystemEnvironments + "/main/registry"
	var regView environment.RegistrySettingsView
	identityRequest(t, h, "PUT", regPath, httpx.PortalInput{
		"url":               "http://192.168.2.162:5000",
		"namespace":         "hiops",
		"mode":              "anonymous",
		"revision":          0,
		"allowInsecureHttp": true,
	}, admin, 200, &regView)
	if !regView.AllowInsecureHTTP {
		t.Fatalf("expected allowInsecureHttp=true on save response, got: %+v", regView)
	}

	var getReg environment.RegistrySettingsView
	identityRequest(t, h, "GET", regPath, nil, admin, 200, &getReg)
	if !getReg.AllowInsecureHTTP {
		t.Fatalf("expected allowInsecureHttp=true on reload, got: %+v", getReg)
	}

	mu.Lock()
	hits := sigV4Count
	mu.Unlock()
	if hits < 2 {
		t.Fatalf("expected >=2 SigV4 MinIO reads (main + thirdpackage.json), got %d", hits)
	}
}
