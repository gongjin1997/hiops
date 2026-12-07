package platform

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"liveops/internal/legacyappmodel"
	"liveops/internal/legacydelivery"
)

func TestAppModelScriptAndSendAPIAndPauseResumePostgres(t *testing.T) {
	if isolateSaltTestCA(t, t.Name()) {
		return
	}
	const app = "model-script-api-app"
	credKey := strings.Repeat("84", 32)
	mockSalt := newMockSaltServer(t)

	var apiMu sync.Mutex
	var apiHits []string
	var lastAuth, lastSDKDate, lastBody string
	apiSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		apiMu.Lock()
		apiHits = append(apiHits, r.Method+" "+r.URL.Path)
		lastAuth = r.Header.Get("Authorization")
		lastSDKDate = r.Header.Get("X-Sdk-Date")
		lastBody = string(body)
		apiMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{"code":"200","msg":"deployed-ok","data":{"items":[{"token":"tok-v98-verified"}]}}`))
	}))
	defer apiSrv.Close()

	scriptBody := "RESULT=salt-v96-ok\n"
	sum := sha256.Sum256([]byte(scriptBody))
	scriptDigest := hex.EncodeToString(sum[:])
	rulesRaw, _ := json.Marshal([]legacyappmodel.IACScriptRule{{
		Environment: "main", App: app, User: "appuser", Type: "sh", Digest: scriptDigest, Outputs: []string{"RESULT"},
	}})
	scriptRules, err := legacyappmodel.ParseIACScriptRegistry(string(rulesRaw))
	if err != nil {
		t.Fatal(err)
	}
	sendRulesRaw, _ := json.Marshal([]legacyappmodel.SendAPIRule{{
		Environment: "main", App: app, Prefix: apiSrv.URL + "/v1/",
		SignKey: "apig-prod", AccessKey: "ak-fixture", SecretKey: "sk-fixture",
	}})
	sendRules, err := legacyappmodel.ParseSendAPIRegistry(string(sendRulesRaw))
	if err != nil {
		t.Fatal(err)
	}

	s, h := projectionServer(t, Options{
		LegacyAppID:    app,
		Delivery:       legacydelivery.Options{CredentialKey: credKey},
		IACScriptRules: scriptRules,
		SendAPIRules:   sendRules,
	})
	admin := loginProjectionUser(t, h, "admin")
	seedSaltHostFixture(t, s, credKey, mockSalt.server.URL, app, "ms-asset-1", "ms-salt-1", "192.0.2.95", "ms-salt-minion-1")

	saveModel := func(amID string, steps []portalInput) {
		t.Helper()
		payload := portalInput{
			"amId": amID, "amName": amID, "amVersion": "1.0", "amType": "app", "appId": app,
			"steps": steps,
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.DB.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES('dp_appmodel_t',$1,$2::jsonb)`, amID, string(raw)); err != nil {
			t.Fatal(err)
		}
	}

	// Model 1: script (Salt 3008.6 + exportParams) -> sendAPI (APIG HMAC-SHA256 + ${SCRIPT_OUT} + outParam)
	saveModel("model-script-api", []portalInput{
		{
			"stepName": "run-salt-script", "stepType": "script", "scriptType": "sh",
			"execUser": "appuser", "script": scriptBody, "hostInfos": "${hosts}",
			"exportParams": []portalInput{{"key": "SCRIPT_OUT", "value": "RESULT"}},
		},
		{
			"stepName": "notify-api", "stepType": "sendAPI", "apiType": "POST",
			"apiUrl": apiSrv.URL + "/v1/deploy", "body": `{"result":"${SCRIPT_OUT}"}`,
			"successCode": "200", "successTexts": []string{"deployed-ok"},
			"outParam": "API_TOKEN::data.items.0.token", "apigSign": true, "apigSignKey": "apig-prod",
		},
	})

	// Model 2: sendAPI to un-allowlisted URL must fail closed without outbound call
	saveModel("model-blocked-api", []portalInput{
		{
			"stepName": "blocked-api", "stepType": "sendAPI", "apiType": "GET",
			"apiUrl": apiSrv.URL + "/admin/secret", "successCode": "200",
		},
	})

	driveAll := func(n int) {
		t.Helper()
		for range n {
			_, _ = s.DB.Exec(`UPDATE liveops_deployment_doc SET payload=payload - 'controlCheckedAt' WHERE family='dp_appmodel_job_t'`)
			if err := s.ReconcileLegacyAppDeploy(t.Context()); err != nil {
				t.Fatal(err)
			}
			_, _ = s.DB.Exec(`UPDATE liveops_basic_salt_ops SET next_attempt=clock_timestamp()-interval '1 second' WHERE phase<>'finished'`)
			for range 3 {
				if _, err := s.processFoundationSaltOp(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
		}
	}

	// 1. Run Model 1 end-to-end via deployApp
	var deployOut portalInput
	identityRequest(t, h, "POST", "/liveops/opsAppDeploy/api/deploy/deployApp", portalInput{
		"jobName": "script-and-api", "amId": "model-script-api", "regions": "global", "timeOut": "300",
		"inputParams": []portalInput{{"key": "hosts", "type": "hosts", "value": []portalInput{{"hostName": "ms-salt-1", "ip": "192.0.2.95"}}}},
	}, admin, 200, &deployOut)
	if deployOut["code"] != "200" {
		t.Fatalf("deployApp failed: %+v", deployOut)
	}
	jobID := deployOut["jobId"].(string)
	driveAll(5)

	var status string
	if err := s.DB.QueryRow(`SELECT payload->>'status' FROM liveops_deployment_doc WHERE family='dp_appmodel_job_t' AND id=$1`, jobID).Scan(&status); err != nil || status != "success" {
		t.Fatalf("model-script-api status=%q err=%v", status, err)
	}
	apiMu.Lock()
	if len(apiHits) != 1 || apiHits[0] != "POST /v1/deploy" || lastBody != `{"result":"salt-v96-ok"}` ||
		!strings.HasPrefix(lastAuth, "SDK-HMAC-SHA256 Access=ak-fixture,") || lastSDKDate == "" {
		t.Fatalf("sendAPI verification failed: hits=%v body=%q auth=%q date=%q", apiHits, lastBody, lastAuth, lastSDKDate)
	}
	apiMu.Unlock()

	// 2. Verify un-allowlisted sendAPI fails closed with 0 hits
	var blockedOut portalInput
	identityRequest(t, h, "POST", "/liveops/opsAppDeploy/api/deploy/deployApp", portalInput{
		"jobName": "blocked-api", "amId": "model-blocked-api", "regions": "global", "timeOut": "300",
	}, admin, 200, &blockedOut)
	blockedJob := blockedOut["jobId"].(string)
	driveAll(3)
	if err := s.DB.QueryRow(`SELECT payload->>'status' FROM liveops_deployment_doc WHERE family='dp_appmodel_job_t' AND id=$1`, blockedJob).Scan(&status); err != nil || status != "fail" {
		t.Fatalf("blocked sendAPI status=%q want fail err=%v", status, err)
	}
	apiMu.Lock()
	if len(apiHits) != 1 {
		t.Fatalf("un-allowlisted URL was contacted: %v", apiHits)
	}
	apiMu.Unlock()

	// 3. Pause before sendAPI runs, verify zero call while paused, then resume via modifyJobStatus
	var pauseDeploy portalInput
	identityRequest(t, h, "POST", "/liveops/opsAppDeploy/api/deploy/deployApp", portalInput{
		"jobName": "pause-resume-test", "amId": "model-script-api", "regions": "global", "timeOut": "300",
		"inputParams": []portalInput{{"key": "hosts", "type": "hosts", "value": []portalInput{{"hostName": "ms-salt-1", "ip": "192.0.2.95"}}}},
	}, admin, 200, &pauseDeploy)
	pauseJob := pauseDeploy["jobId"].(string)
	// Stop immediately before any step executes!
	var stopOut portalInput
	identityRequest(t, h, "POST", "/liveops/opsAppDeploy/api/deploy/modifyJobStatus", portalInput{
		"jobId": pauseJob, "newStatus": "stop",
	}, admin, 200, &stopOut)
	if stopOut["code"] != "200" {
		t.Fatalf("modifyJobStatus stop failed: %+v", stopOut)
	}
	driveAll(3)
	apiMu.Lock()
	if len(apiHits) != 1 {
		t.Fatalf("stopped job must not call sendAPI: %v", apiHits)
	}
	apiMu.Unlock()
	// Resume via modifyJobStatus(running) and verify completion!
	var resumeOut portalInput
	identityRequest(t, h, "POST", "/liveops/opsAppDeploy/api/deploy/modifyJobStatus", portalInput{
		"jobId": pauseJob, "newStatus": "running",
	}, admin, 200, &resumeOut)
	if resumeOut["code"] != "200" {
		t.Fatalf("modifyJobStatus running failed: %+v", resumeOut)
	}
	driveAll(5)
	if err := s.DB.QueryRow(`SELECT payload->>'status' FROM liveops_deployment_doc WHERE family='dp_appmodel_job_t' AND id=$1`, pauseJob).Scan(&status); err != nil || status != "success" {
		t.Fatalf("resumed job status=%q want success err=%v", status, err)
	}
	apiMu.Lock()
	if len(apiHits) != 2 {
		t.Fatalf("resumed job should execute sendAPI once: %v", apiHits)
	}
	apiMu.Unlock()

	// 4. Subscription ingress ({service}/subcribe) runs async runtime sendAPI model and syncs status!
	saveModel("model-sub-api", []portalInput{
		{
			"stepName": "sub-notify", "stepType": "sendAPI", "apiType": "POST",
			"apiUrl": apiSrv.URL + "/v1/subscribe", "body": `{"sub":"ok"}`,
			"successCode": "200", "successTexts": []string{"deployed-ok"},
		},
	})
	var cfgOut portalInput
	identityRequest(t, h, "POST", legacyappmodel.SubscribePrefix+"/config/save", portalInput{
		"service": "ordersvc", "serviceName": "订购验收", "projectId": "provisioning", "amId": "model-sub-api",
	}, admin, 200, &cfgOut)
	if cfgOut["code"] != "200" {
		t.Fatalf("subcribe config save failed: %+v", cfgOut)
	}
	var subOut portalInput
	identityRequest(t, h, "POST", "/liveops/opsAppDeploy/ordersvc/subcribe", portalInput{
		"data": []portalInput{{
			"type": "subscribe",
			"attributes": portalInput{
				"subscription_id":     "sub-top-1",
				"sub_subscription_id": "sub-leaf-1",
				"service_project_id":  app,
				"project_id":          "consumer",
				"enterprise_id":       "valid",
				"private_attrs":       portalInput{},
			},
		}},
	}, admin, 200, &subOut)
	if subOut["code"] != "200" {
		t.Fatalf("subscription ingress failed: %+v", subOut)
	}
	driveAll(4)
	var subStatus string
	if err := s.DB.QueryRow(`SELECT payload->>'status' FROM liveops_deployment_doc WHERE family='dp_subcribe_data' AND payload->>'subSubscriptionId'='sub-leaf-1'`).Scan(&subStatus); err != nil || subStatus != "success" {
		t.Fatalf("async subscription status=%q want success err=%v", subStatus, err)
	}
}

func TestEngineeringDialingScriptAndBatchCancelPropagationPostgres(t *testing.T) {
	if isolateSaltTestCA(t, t.Name()) {
		return
	}
	const app = "eng-script-cancel-app"
	credKey := strings.Repeat("93", 32)
	mockSalt := newMockSaltServer(t)
	s, h := projectionServer(t, Options{
		LegacyAppID: app,
		Delivery:    legacydelivery.Options{CredentialKey: credKey},
	})
	admin := loginProjectionUser(t, h, "admin")
	seedSaltHostFixture(t, s, credKey, mockSalt.server.URL, app, "eng-asset-1", "eng-salt-1", "192.0.2.96", "eng-salt-minion-1")

	// Seed a dialing AppModel with a built-in Salt script check ("uname -s").
	dialModel := `{"amId":"dial-script-m","amName":"dial-script-m","amVersion":"1.0","amType":"app","appId":"` + app + `","steps":[{"stepName":"check-os","stepType":"script","scriptType":"sh","execUser":"root","script":"uname -s","hosts":["eng-salt-1"]}]}`
	if _, err := s.DB.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES('dp_appmodel_t','dial-script-m',$1::jsonb)`, dialModel); err != nil {
		t.Fatal(err)
	}
	// Seed engineering project & service for dialingtest!
	if _, err := s.DB.Exec(`INSERT INTO legacy_deploy_project(id,name,version,status) VALUES('eng-proj-1','Dialing Proj','v1','running')`); err != nil {
		t.Fatal(err)
	}
	dialCfg := `{"config":{"scriptTestConfig":"require","scriptTest":{"appId":"` + app + `","testScriptId":"dial-script-m","serviceConfig":[]}}}`
	if _, err := s.DB.Exec(`INSERT INTO legacy_deploy_service_log(id,project_id,app_id,service_id,service_name,deploy_type,deploy_level,batch_id,stage,status,dialing_test)
 VALUES('eng-svc-1','eng-proj-1',$1,'dial-script-m','SvcDial','appDeploy','M2',1,'deploy','success',$2::jsonb)`, app, dialCfg); err != nil {
		t.Fatal(err)
	}

	// 1. Trigger POST /liveops/model/api/deploy/project/service/dialingtest and drive to real Salt script completion
	var dialOut portalInput
	identityRequest(t, h, "POST", "/liveops/model/api/deploy/project/service/dialingtest?id=eng-svc-1", nil, admin, 200, &dialOut)
	if dialOut["code"] != "200" {
		t.Fatalf("dialingtest admission failed: %+v", dialOut)
	}
	for range 8 {
		_, _ = s.DB.Exec(`UPDATE liveops_engineering_items SET due=clock_timestamp()-interval '1 second' WHERE state IN ('waiting','watch')`)
		if _, err := s.processEngineering(t.Context()); err != nil {
			t.Fatal(err)
		}
		_, _ = s.DB.Exec(`UPDATE liveops_deployment_doc SET payload=payload - 'controlCheckedAt' WHERE family='dp_appmodel_job_t'`)
		if err := s.ReconcileLegacyAppDeploy(t.Context()); err != nil {
			t.Fatal(err)
		}
		_, _ = s.DB.Exec(`UPDATE liveops_basic_salt_ops SET next_attempt=clock_timestamp()-interval '1 second' WHERE phase<>'finished'`)
		for range 3 {
			if _, err := s.processFoundationSaltOp(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
	var svcStage, svcStatus string
	if err := s.DB.QueryRow(`SELECT stage,status FROM legacy_deploy_service_log WHERE id='eng-svc-1'`).Scan(&svcStage, &svcStatus); err != nil || svcStage != "test" || svcStatus != "success" {
		t.Fatalf("dialingtest with real local script step: stage=%q status=%q err=%v", svcStage, svcStatus, err)
	}

	// 2. Batch cancel propagates to in-flight local appDeploy job!
	const cancelJob = "local-eng-inflight-job"
	if _, err := s.DB.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES
 ('dp_appmodel_job_t',$1,jsonb_build_object('jobId',$1::text,'appId',$2::text,'status','running','pluginType','local-model-script','createBy','initial-admin','taskList','[]'::jsonb))`, cancelJob, app); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO legacy_deploy_service_log(id,project_id,app_id,service_id,service_name,deploy_type,deploy_level,batch_id,stage,status)
 VALUES('eng-svc-2','eng-proj-1',$1,'svc-cancel','SvcCancel','appDeploy','M2',2,'deploy','run')`, app); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO liveops_engineering_runs(id,project,task_key,stage,level,actor,state)
 VALUES('eng-run-cancel','eng-proj-1',$1,'deploy','M2','initial-admin','running')`, engineeringKey("batch", "eng-proj-1", "")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO liveops_engineering_items(run_id,service,position,state,inputs,receipt,due)
 VALUES('eng-run-cancel','eng-svc-2',1,'watch','{}'::jsonb,jsonb_build_object('provider','appDeploy','jobId',$1::text,'appId',$2::text),clock_timestamp()+interval '1 minute')`, cancelJob, app); err != nil {
		t.Fatal(err)
	}
	var cancelOut portalInput
	identityRequest(t, h, "POST", engineeringAPI+"/cancel/batch?projectId=eng-proj-1", nil, admin, 200, &cancelOut)
	if cancelOut["code"] != "200" {
		t.Fatalf("engineering batch cancel failed: %+v", cancelOut)
	}
	var jobStatus string
	if err := s.DB.QueryRow(`SELECT payload->>'status' FROM liveops_deployment_doc WHERE family='dp_appmodel_job_t' AND id=$1`, cancelJob).Scan(&jobStatus); err != nil || jobStatus != "stop" {
		t.Fatalf("in-flight local appDeploy job was not stopped by batch cancel: status=%q err=%v", jobStatus, err)
	}
	// Reconcile engineering item so it reaches 'cancel' cleanly.
	if _, err := s.processEngineering(t.Context()); err != nil {
		t.Fatal(err)
	}
	var itemState, runState string
	if err := s.DB.QueryRow(`SELECT i.state, r.state FROM liveops_engineering_items i JOIN liveops_engineering_runs r ON r.id=i.run_id WHERE i.run_id='eng-run-cancel'`).Scan(&itemState, &runState); err != nil || itemState != "cancel" || runState != "cancel" {
		t.Fatalf("batch cancel engineering item/run state mismatch: item=%q run=%q err=%v", itemState, runState, err)
	}
}
