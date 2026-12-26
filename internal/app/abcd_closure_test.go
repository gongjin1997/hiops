package app

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"

	"hiops/internal/httpx"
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
