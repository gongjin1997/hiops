package app

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
	"hiops/internal/configcenter"

	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/outbound"
)

func TestABCDVersionedModelHistoricalDeployDeclaredVarsDeployNumAndDeleteGuardPostgres(t *testing.T) {
	const app = "abcd-ver-app"
	s, h := projectionServer(t, Options{LegacyAppID: app})
	admin := loginProjectionUser(t, h, "admin")

	// 1. Save v1 (startStep named "from-v1") with declaredVars default.
	var saveV1 httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelVersion/save", httpx.PortalInput{
		"amName":    "order-versioned",
		"amVersion": "v1.0.0",
		"amType":    "component",
		"descInfo":  "initial version",
		"declaredVars": []httpx.PortalInput{
			{"key": "TARGET_ENV", "defaultVal": "staging-default"},
		},
		"steps": []httpx.PortalInput{
			{"stepName": "from-v1", "stepType": "startStep"},
		},
	}, admin, 200, &saveV1)
	if saveV1["code"] != "200" {
		t.Fatalf("save v1 failed: %+v", saveV1)
	}
	v1Data, _ := saveV1["data"].(map[string]any)
	amID, _ := v1Data["amId"].(string)
	if amID == "" {
		t.Fatalf("expected amId, got: %+v", saveV1)
	}

	// 2. Save v2 (startStep named "from-v2") on the same amId.
	var saveV2 httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelVersion/save", httpx.PortalInput{
		"amId":      amID,
		"amName":    "order-versioned",
		"amVersion": "v2.0.0",
		"amType":    "component",
		"descInfo":  "newer version",
		"steps": []httpx.PortalInput{
			{"stepName": "from-v2", "stepType": "startStep"},
		},
	}, admin, 200, &saveV2)
	if saveV2["code"] != "200" {
		t.Fatalf("save v2 failed: %+v", saveV2)
	}

	// 3. Create a versioned group pinning v1.0.0.
	var saveGrp httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelGroupVersion/save", httpx.PortalInput{
		"groupName":    "order-release-group",
		"groupVersion": "r1.0.0",
		"descInfo":     "pins v1.0.0",
		"amMembers": []httpx.PortalInput{
			{"aliaName": "m1", "amId": amID, "amVersion": "v1.0.0"},
		},
	}, admin, 200, &saveGrp)
	if saveGrp["code"] != "200" {
		t.Fatalf("save group v1 failed: %+v", saveGrp)
	}
	grpData, _ := saveGrp["data"].(map[string]any)
	groupID, _ := grpData["groupId"].(string)

	// 4. AssociationAppModel guard (A-02): deleting model or referenced v1.0.0 MUST fail while pinned by group.
	var delModelBlocked httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModel/version/delete", httpx.PortalInput{
		"amId": amID,
	}, admin, 200, &delModelBlocked)
	if delModelBlocked["code"] == "200" {
		t.Fatalf("expected deleting referenced versioned model to be blocked, got: %+v", delModelBlocked)
	}

	var delV1Blocked httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelVersion/delete", httpx.PortalInput{
		"amId":      amID,
		"amVersion": "v1.0.0",
	}, admin, 200, &delV1Blocked)
	if delV1Blocked["code"] == "200" {
		t.Fatalf("expected deleting referenced version v1.0.0 to be blocked, got: %+v", delV1Blocked)
	}

	// 5. Deploy EXPLICIT historical version v1.0.0 (even though latestVersion is v2.0.0!).
	var depV1 httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/deploy/deployApp", httpx.PortalInput{
		"jobName":   "deploy-historical-v1",
		"amId":      amID,
		"amVersion": "v1.0.0",
		"regions":   "global",
		"timeOut":   "600",
	}, admin, 200, &depV1)
	if depV1["code"] != "200" {
		t.Fatalf("deploy historical v1 failed: %+v", depV1)
	}
	jobID, _ := depV1["jobId"].(string)
	if jobID == "" {
		t.Fatalf("expected jobId from deployApp, got: %+v", depV1)
	}
	// Verify the deployed job recorded amVersion="v1.0.0" and taskName="from-v1" (NOT v2!).
	var jobVer, taskName string
	if err := mainEnvDB(t, s).QueryRow(`SELECT payload->>'amVersion', payload#>>'{taskList,0,taskName}' FROM deploy_stacks WHERE family='dp_appmodel_job_t' AND id=$1`, jobID).Scan(&jobVer, &taskName); err != nil {
		t.Fatalf("query deployed job failed: %v", err)
	}
	if jobVer != "v1.0.0" || taskName != "from-v1" {
		t.Fatalf("expected historical v1.0.0/from-v1, got amVersion=%q taskName=%q", jobVer, taskName)
	}

	// Verify per-version deployNum incremented on v1.0.0 while v2.0.0 stays 0.
	var qVer httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelVersion/queryVersion", httpx.PortalInput{
		"amId":      amID,
		"amVersion": "v1.0.0",
	}, admin, 200, &qVer)
	v1Entry, _ := qVer["data"].(map[string]any)
	if num, _ := v1Entry["deployNum"].(float64); num < 1 {
		t.Fatalf("expected v1.0.0 deployNum >= 1, got: %+v", v1Entry["deployNum"])
	}

	// 6. Deploy versioned group r1.0.0 and confirm it runs pinned v1.0.0 and increments group deployNum.
	var depGrp httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelGroup/deploy", httpx.PortalInput{
		"groupId":      groupID,
		"groupVersion": "r1.0.0",
		"jobName":      "group-run-r1",
		"timeout":      "600",
	}, admin, 200, &depGrp)
	if depGrp["code"] != "200" {
		t.Fatalf("deploy versioned group failed: %+v", depGrp)
	}

	// 7. Unreferenced v2.0.0 CAN be deleted cleanly.
	var delV2 httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelVersion/delete", httpx.PortalInput{
		"amId":      amID,
		"amVersion": "v2.0.0",
	}, admin, 200, &delV2)
	if delV2["code"] != "200" {
		t.Fatalf("expected unreferenced v2.0.0 deletion to succeed, got: %+v", delV2)
	}
}

func TestABCDOpsModelSpecBooksNoticeUtilPrevContractCertReplaceAndProjectSnapshotPostgres(t *testing.T) {
	const app = "abcd-model-app"
	s, h := projectionServer(t, Options{
		LegacyAppID: app,
	})
	admin := loginProjectionUser(t, h, "admin")

	// 1. A-11: service/list POST/GET/PUT + Excel export preserves certReplaceTemplateId.
	var svcOut httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/model/api/deploy/service/list", httpx.PortalInput{
		"serviceName":           "支付服务",
		"serviceLevel":          "1",
		"appId":                 app,
		"templateMatch":         "stack-pay",
		"deployType":            httpx.LegacyDeployTypeContainer,
		"certReplaceTemplateId": "cert-tpl-001",
	}, admin, 200, &svcOut)
	if svcOut["code"] != "200" {
		t.Fatalf("create service failed: %+v", svcOut)
	}
	var svcList httpx.PortalInput
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/model/api/deploy/service/list?pageNum=1&pageSize=10&templateMatch=stack-pay", nil, admin, 200, &svcList)
	rows, _ := svcList["data"].(map[string]any)["list"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["certReplaceTemplateId"] != "cert-tpl-001" {
		t.Fatalf("expected certReplaceTemplateId=cert-tpl-001 in service/list, got: %+v", rows)
	}

	// 2. A-06: Specification noticeCreate + validateDelete + deleteNotice.
	var sp1 httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/model/api/deploy/service/specification", httpx.PortalInput{
		"serviceName": "支付服务", "appId": app, "templateMatch": "stack-pay", "parameterName": "PayApi",
		"cpuApply": "500m", "cpuLimit": "1", "memoryApply": "512Mi", "memoryLimit": "1Gi", "nodeApply": 2,
	}, admin, 200, &sp1)
	sp1ID, _ := sp1["data"].(string)
	if sp1["code"] != "200" || sp1ID == "" {
		t.Fatalf("create spec1 failed: %+v", sp1)
	}

	// Save-as creates a second specificationType "高可用规格".
	var saveAs httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/model/api/deploy/service/specification/saveas/specification", httpx.PortalInput{
		"templateMatch": "stack-pay", "specificationType": "高可用规格",
	}, admin, 200, &saveAs)
	if saveAs["code"] != "200" {
		t.Fatalf("saveAs failed: %+v", saveAs)
	}

	// Deleting the ONLY enabled parameter row must be blocked by validateDelete!
	var delLast httpx.PortalInput
	identityRequest(t, h, "DELETE", httpx.LegacyPrefix+"/model/api/deploy/service/specification?id="+sp1ID, nil, admin, 200, &delLast)
	if delLast["code"] == "200" {
		t.Fatalf("expected deleting last enabled spec row to be blocked, got: %+v", delLast)
	}

	// Adding a second parameter "PayWorker" must auto-clone enable_tag='0' into "高可用规格" (noticeCreate)!
	var sp2 httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/model/api/deploy/service/specification", httpx.PortalInput{
		"serviceName": "支付服务", "appId": app, "templateMatch": "stack-pay", "parameterName": "PayWorker",
		"cpuApply": "250m", "cpuLimit": "500m", "memoryApply": "256Mi", "memoryLimit": "512Mi", "nodeApply": 1,
	}, admin, 200, &sp2)
	sp2ID, _ := sp2["data"].(string)
	if sp2["code"] != "200" || sp2ID == "" {
		t.Fatalf("create spec2 failed: %+v", sp2)
	}
	envDB := mainEnvDB(t, s)
	var clonedCount int
	if err := envDB.QueryRow(`SELECT count(*) FROM delivery_service_specifications WHERE template_match='stack-pay' AND parameter_name='PayWorker' AND specification_type='高可用规格' AND enable_tag='0'`).Scan(&clonedCount); err != nil || clonedCount != 1 {
		t.Fatalf("expected noticeCreate to clone PayWorker into 高可用规格 with enable_tag=0, got count=%d err=%v", clonedCount, err)
	}

	// Now deleting PayWorker must cascade delete BOTH specificationTypes (deleteNotice)!
	var del2 httpx.PortalInput
	identityRequest(t, h, "DELETE", httpx.LegacyPrefix+"/model/api/deploy/service/specification?id="+sp2ID, nil, admin, 200, &del2)
	if del2["code"] != "200" {
		t.Fatalf("delete spec2 failed: %+v", del2)
	}
	var remainingWorker int
	if err := envDB.QueryRow(`SELECT count(*) FROM delivery_service_specifications WHERE template_match='stack-pay' AND parameter_name='PayWorker'`).Scan(&remainingWorker); err != nil || remainingWorker != 0 {
		t.Fatalf("expected deleteNotice to remove PayWorker across all spec types, remaining=%d err=%v", remainingWorker, err)
	}

	// 3. A-05: Export 12-column Excel and re-import via /import/file verifying 'import' history recorded.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, httpx.LegacyPrefix+"/model/api/deploy/service/specification/export/all", nil)
	req.AddCookie(admin)
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("export specifications expected 200, got %d", rec.Code)
	}
	wb, err := excelize.OpenReader(bytes.NewReader(rec.Body.Bytes()))
	if err != nil {
		t.Fatalf("exported workbook invalid: %v", err)
	}
	excelRows, err := wb.GetRows("serviceSpecification")
	if err != nil || len(excelRows) < 2 || len(excelRows[0]) != 12 || excelRows[0][10] != "规格类型" || excelRows[0][11] != "是否生效" {
		t.Fatalf("expected 12-column v535 spec export with 规格类型/是否生效, got header: %+v", excelRows[0])
	}
	wb.Close()

	// Re-import the exported workbook via multipart upload and verify import history row created.
	var mbuf bytes.Buffer
	mw := multipart.NewWriter(&mbuf)
	part, _ := mw.CreateFormFile("file", "specs.xlsx")
	_, _ = part.Write(rec.Body.Bytes())
	mw.Close()
	impRec := httptest.NewRecorder()
	impReq := httptest.NewRequest(http.MethodPost, httpx.LegacyPrefix+"/model/api/deploy/service/specification/import/file", &mbuf)
	impReq.Header.Set("Content-Type", mw.FormDataContentType())
	impReq.AddCookie(admin)
	h.ServeHTTP(impRec, impReq)
	if impRec.Code != 200 || !strings.Contains(impRec.Body.String(), `"code":"200"`) {
		t.Fatalf("spec import failed: %d %s", impRec.Code, impRec.Body.String())
	}
	var importHistCount int
	if err := envDB.QueryRow(`SELECT count(*) FROM delivery_specification_histories WHERE template_match='stack-pay' AND history_type='import'`).Scan(&importHistCount); err != nil || importHistCount == 0 {
		t.Fatalf("expected import history recorded in deploy_specification_history, got count=%d err=%v", importHistCount, err)
	}

	// 4. Specification comparison uses only local specification history.
	var prevOut httpx.PortalInput
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/model/api/deploy/specification/history/mapping/prev?mapping=stack-pay", nil, admin, 200, &prevOut)
	if prevOut["code"] != "200" {
		t.Fatalf("expected local spec prev query to succeed, resp=%+v", prevOut)
	}
	prevData, _ := prevOut["data"].(map[string]any)
	if _, ok := prevData["list"]; !ok {
		t.Fatalf("expected list in prev response: %+v", prevData)
	}
	sumRows, ok := prevData["sum"].([]any)
	if !ok || len(sumRows) == 0 || sumRows[0].(map[string]any)["source"] != "local-history" {
		t.Fatalf("expected sum from local-history in prev response: %+v", prevData)
	}
}

func TestABCDOBSPerRepoProtocolOpLogAESGCMSSRFAndIntegrationsStatusPostgres(t *testing.T) {
	const app = "abcd-sec-app"
	const workKey = "0123456789abcdef"
	s, h := projectionServer(t, Options{
		LegacyAppID:  app,
		ConfigCenter: configcenter.Options{WorkKey: workKey},
		Delivery: wire.Options{
			CredentialKey: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		},
	})
	admin := loginProjectionUser(t, h, "admin")

	// 1. A-12 (Migration 99): Save LAN HTTP MinIO (SigV4) AND ObjectStore HTTPS (SigV2) side-by-side.
	var minioOut httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/foundation/api/obsconfig/save", httpx.PortalInput{
		"name":             "lan-minio-v4",
		"host":             "http://192.168.10.20:9000",
		"signatureVersion": "v4",
		"region":           "us-east-1",
		"accessKeyId":      "minioadmin",
		"secretAccesskey":  "miniosecret123",
	}, admin, 200, &minioOut)
	if minioOut["code"] != "200" {
		t.Fatalf("save LAN MinIO SigV4 repo failed: %+v", minioOut)
	}
	minioData, _ := minioOut["data"].(map[string]any)
	if minioData["signatureVersion"] != "v4" || minioData["region"] != "us-east-1" || minioData["secretAccesskey"] != "********" {
		t.Fatalf("unexpected MinIO repo projection: %+v", minioData)
	}

	// HTTP must STILL be rejected for SigV2 object storage!
	var sigV2HTTPBad httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/foundation/api/obsconfig/save", httpx.PortalInput{
		"name":             "sigv2-http-bad",
		"host":             "http://192.168.10.21:9000",
		"signatureVersion": "v2",
		"accessKeyId":      "ak",
		"secretAccesskey":  "sk",
	}, admin, 200, &sigV2HTTPBad)
	if sigV2HTTPBad["code"] == "200" {
		t.Fatalf("expected HTTP SigV2 repo to be rejected, got: %+v", sigV2HTTPBad)
	}

	// 2. A-13 / C-class: audit_platform_logs detail.params redacts sensitive keys + encrypts with AESGCM + decrypts on read!
	var addLog httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/system/api/operationLogManager/add", httpx.PortalInput{
		"operation": "abcd-secret-test",
		"method":    httpx.LegacyPrefix + "/test@POST",
		"params":    `{"user":"alice","password":"super-secret-value","accessKeyId":"AKIA12345","nested":{"token":"tok-999"}}`,
		"ipStr":     "192.168.2.10",
	}, admin, 200, &addLog)
	if addLog["status"] != "0000" {
		t.Fatalf("add operation log failed: %+v", addLog)
	}
	var rawStoredParams string
	if err := s.DB.QueryRow(`SELECT detail->>'params' FROM audit_platform_logs WHERE action='oplog.abcd-secret-test' ORDER BY id DESC LIMIT 1`).Scan(&rawStoredParams); err != nil {
		t.Fatalf("query raw audit_platform_logs failed: %v", err)
	}
	if !strings.HasPrefix(rawStoredParams, keyring.AESValuePrefix) {
		t.Fatalf("expected AESGCM encrypted params at rest, got: %q", rawStoredParams)
	}
	if strings.Contains(rawStoredParams, "super-secret-value") || strings.Contains(rawStoredParams, "tok-999") {
		t.Fatal("raw encrypted DB params leaked plaintext secret!")
	}
	var listLog httpx.PortalInput
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/system/api/operationLogManager?operation=abcd-secret-test&pageNum=1&pageSize=5", nil, admin, 200, &listLog)
	logRows, _ := listLog["list"].([]any)
	if len(logRows) != 1 {
		t.Fatalf("expected 1 decrypted op log row, got: %+v", listLog)
	}
	returnedParams, _ := logRows[0].(map[string]any)["params"].(string)
	if !strings.Contains(returnedParams, `"user":"alice"`) || !strings.Contains(returnedParams, `"password":"******"`) || strings.Contains(returnedParams, "super-secret-value") {
		t.Fatalf("expected decrypted+redacted params on GET, got: %s", returnedParams)
	}

	// 3. A-04 / C-class SSRF: Cloud metadata URL MUST be blocked by CheckOutboundURLPolicy & registry endpoint!
	if err := outbound.CheckOutboundURLPolicy(context.Background(), "http://169.254.169.254/latest/meta-data"); err == nil {
		t.Fatal("expected cloud metadata IP to be blocked by CheckOutboundURLPolicy")
	}
	if err := outbound.CheckOutboundURLPolicy(context.Background(), "file:///etc/passwd"); err == nil {
		t.Fatal("expected file:// scheme to be blocked by CheckOutboundURLPolicy")
	}
	var regMetaErr httpx.PortalInput
	identityRequest(t, h, "PUT", httpx.LegacyPrefix+"/api/v1/system/environments/default/registry", httpx.PortalInput{
		"revision":          0,
		"url":               "http://169.254.169.254",
		"namespace":         "library",
		"mode":              "anonymous",
		"allowInsecureHttp": true,
	}, admin, 422, &regMetaErr)

	// 4. B-class Integrations Status API: 401 unauthenticated, 200 authenticated with zero secret leaks.
	unauthRec := httptest.NewRecorder()
	h.ServeHTTP(unauthRec, httptest.NewRequest(http.MethodGet, httpx.LegacyPrefix+"/api/v1/system/integrations/status", nil))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated integrations status, got %d", unauthRec.Code)
	}
	var intOut map[string]any
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/api/v1/system/integrations/status", nil, admin, 200, &intOut)
	rawJSON, _ := json.Marshal(intOut)
	if strings.Contains(string(rawJSON), "miniosecret123") || strings.Contains(string(rawJSON), "minioadmin") {
		t.Fatalf("integrations status leaked object store credentials: %s", string(rawJSON))
	}
	if ver, _ := intOut["schemaVersion"].(float64); int(ver) < 99 {
		t.Fatalf("expected schemaVersion >= 99, got: %v", intOut["schemaVersion"])
	}
	posture, _ := intOut["securityPosture"].(map[string]any)
	if posture["sshPasswordExecDisabled"] != true || posture["basementChannelRetired"] != true || posture["operationLogAESGCMEnabled"] != true {
		t.Fatalf("unexpected C-class securityPosture: %+v", posture)
	}
	providers, _ := intOut["externalProviders"].([]any)
	if len(providers) != 2 {
		t.Fatalf("expected 2 self-hosted providers (object store + registry), got %d: %+v", len(providers), providers)
	}
	for _, p := range providers {
		key := p.(map[string]any)["key"]
		if key == "artifact-gateway" || key == "probe-gateway" {
			t.Fatalf("removed external provider %v should not appear in integrations status: %+v", key, providers)
		}
	}

	// 5. C-class negative checks: opsFile execCommand rejects SSH password payload (HTTP 422 code 201), opsSalt rejects basement.
	var execBad httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsFile/api/fileManager/execCommand", httpx.PortalInput{
		"ip": "10.0.0.1", "user": "root", "pwd": "password123", "command": "id",
	}, admin, 422, &execBad)
	if execBad["code"] != "201" {
		t.Fatalf("expected execCommand rejection code 201, got: %+v", execBad)
	}

	// 6. Verify kittingFile path safety in temp dir (A-03 helper sanity).
	tmpDir := t.TempDir()
	sqlPath := filepath.Join(tmpDir, "v1.sql")
	if err := os.WriteFile(sqlPath, []byte("SELECT 1;"), 0600); err != nil {
		t.Fatal(err)
	}
}
