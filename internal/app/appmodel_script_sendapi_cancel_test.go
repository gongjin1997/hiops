package app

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

	"hiops/internal/delivery"
	"hiops/internal/deploy"
	"hiops/internal/deploy/apicall"
	"hiops/internal/httpx"
	"hiops/internal/store"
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
	var lastSig, lastHiopsDate, lastBody string
	apiSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		apiMu.Lock()
		apiHits = append(apiHits, r.Method+" "+r.URL.Path)
		lastSig = r.Header.Get(apicall.HiopsSignatureHeader)
		lastHiopsDate = r.Header.Get(apicall.HiopsDateHeader)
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
	rulesRaw, _ := json.Marshal([]deploy.IACScriptRule{{
		Environment: "main", App: app, User: "appuser", Type: "sh", Digest: scriptDigest, Outputs: []string{"RESULT"},
	}})
	scriptRules, err := deploy.ParseIACScriptRegistry(string(rulesRaw))
	if err != nil {
		t.Fatal(err)
	}

	s, h := projectionServer(t, Options{
		LegacyAppID:    app,
		Delivery:       delivery.Options{CredentialKey: credKey},
		IACScriptRules: scriptRules,
	})
	admin := loginProjectionUser(t, h, "admin")
	seedSaltHostFixture(t, s, credKey, mockSalt.server.URL, app, "ms-asset-1", "ms-salt-1", "192.0.2.95", "ms-salt-minion-1")

	// Register a DB-backed HMAC-SHA256 API call rule via /api/v1 (P3-09, 方案 5.7).
	const ruleSecret = "hiops-sendapi-hmac-secret-key"
	var createdRule apicall.APICallRule
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/api-call-rules", map[string]any{
		"name":        "deploy-v1-hmac",
		"httpsPrefix": apiSrv.URL + "/v1/",
		"authType":    apicall.AuthTypeHMACSHA256,
		"credentials": map[string]any{"secret": ruleSecret},
	}, admin, http.StatusCreated, &createdRule)
	if !createdRule.HasCredentials {
		t.Fatalf("expected hasCredentials=true: %+v", createdRule)
	}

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
		if _, err := s.DB.Exec(`INSERT INTO `+store.LegacyTablePrefix+`deployment_doc(family,id,payload) VALUES('dp_appmodel_t',$1,$2::jsonb)`, amID, string(raw)); err != nil {
			t.Fatal(err)
		}
	}

	// Model 1: script (Salt 3008.6 + exportParams) -> sendAPI (HiOPS HMAC-SHA256 + ${SCRIPT_OUT} + outParam)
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
			"outParam": "API_TOKEN::data.items.0.token",
		},
	})

	// Model 2: sendAPI to unmatched URL must fail closed without outbound call
	saveModel("model-blocked-api", []portalInput{
		{
			"stepName": "blocked-api", "stepType": "sendAPI", "apiType": "GET",
			"apiUrl": apiSrv.URL + "/admin/secret", "successCode": "200",
		},
	})

	// Model 3: migrated legacy signed sendAPI step flagged "需重新配置认证" must fail execution with hint.
	saveModel("model-migrated-api", []portalInput{
		{
			"stepName": "migrated-api", "stepType": "sendAPI", "apiType": "POST",
			"apiUrl": apiSrv.URL + "/v1/deploy", "successCode": "200",
			"authMigrationStatus": apicall.SendAPIAuthMigrationRequired,
		},
	})

	driveAll := func(n int) {
		t.Helper()
		for range n {
			_, _ = s.DB.Exec(`UPDATE ` + store.LegacyTablePrefix + `deployment_doc SET payload=payload - 'controlCheckedAt' WHERE family='dp_appmodel_job_t'`)
			if err := s.ReconcileLegacyAppDeploy(t.Context()); err != nil {
				t.Fatal(err)
			}
			_, _ = s.DB.Exec(`UPDATE ` + store.LegacyTablePrefix + `basic_salt_ops SET next_attempt=clock_timestamp()-interval '1 second' WHERE phase<>'finished'`)
			for range 3 {
				if _, err := s.processFoundationSaltOp(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
		}
	}

	// 1. Run Model 1 end-to-end via deployApp
	var deployOut portalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/deploy/deployApp", portalInput{
		"jobName": "script-and-api", "amId": "model-script-api", "regions": "global", "timeOut": "300",
		"inputParams": []portalInput{{"key": "hosts", "type": "hosts", "value": []portalInput{{"hostName": "ms-salt-1", "ip": "192.0.2.95"}}}},
	}, admin, 200, &deployOut)
	if deployOut["code"] != "200" {
		t.Fatalf("deployApp failed: %+v", deployOut)
	}
	jobID := deployOut["jobId"].(string)
	driveAll(5)

	var status string
	if err := s.DB.QueryRow(`SELECT payload->>'status' FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family='dp_appmodel_job_t' AND id=$1`, jobID).Scan(&status); err != nil || status != "success" {
		t.Fatalf("model-script-api status=%q err=%v", status, err)
	}
	apiMu.Lock()
	if len(apiHits) != 1 || apiHits[0] != "POST /v1/deploy" || lastBody != `{"result":"salt-v96-ok"}` ||
		len(lastSig) != 64 || lastHiopsDate == "" {
		t.Fatalf("sendAPI verification failed: hits=%v body=%q sig=%q date=%q", apiHits, lastBody, lastSig, lastHiopsDate)
	}
	apiMu.Unlock()

	// Ensure credentials are never persisted in deployment_doc logs or runtime_work pending_request.
	var leakedCount int
	if err := s.DB.QueryRow(`SELECT count(*) FROM `+store.LegacyTablePrefix+`deployment_doc WHERE payload::text LIKE $1`, "%"+ruleSecret+"%").Scan(&leakedCount); err != nil || leakedCount != 0 {
		t.Fatalf("sendAPI secret leaked into deployment_doc: count=%d err=%v", leakedCount, err)
	}

	// 1b. Migrated legacy signed step ("需重新配置认证") must fail execution without hitting upstream.
	var migOut portalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/deploy/deployApp", portalInput{
		"jobName": "migrated-api", "amId": "model-migrated-api", "regions": "global", "timeOut": "300",
	}, admin, 200, &migOut)
	migJob := migOut["jobId"].(string)
	driveAll(3)
	if err := s.DB.QueryRow(`SELECT payload->>'status' FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family='dp_appmodel_job_t' AND id=$1`, migJob).Scan(&status); err != nil || status != "fail" {
		t.Fatalf("migrated sendAPI status=%q want fail err=%v", status, err)
	}

	// 2. Verify un-allowlisted sendAPI fails closed with 0 hits
	var blockedOut portalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/deploy/deployApp", portalInput{
		"jobName": "blocked-api", "amId": "model-blocked-api", "regions": "global", "timeOut": "300",
	}, admin, 200, &blockedOut)
	blockedJob := blockedOut["jobId"].(string)
	driveAll(3)
	if err := s.DB.QueryRow(`SELECT payload->>'status' FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family='dp_appmodel_job_t' AND id=$1`, blockedJob).Scan(&status); err != nil || status != "fail" {
		t.Fatalf("blocked sendAPI status=%q want fail err=%v", status, err)
	}
	apiMu.Lock()
	if len(apiHits) != 1 {
		t.Fatalf("un-allowlisted URL was contacted: %v", apiHits)
	}
	apiMu.Unlock()

	// 3. Pause before sendAPI runs, verify zero call while paused, then resume via modifyJobStatus
	var pauseDeploy portalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/deploy/deployApp", portalInput{
		"jobName": "pause-resume-test", "amId": "model-script-api", "regions": "global", "timeOut": "300",
		"inputParams": []portalInput{{"key": "hosts", "type": "hosts", "value": []portalInput{{"hostName": "ms-salt-1", "ip": "192.0.2.95"}}}},
	}, admin, 200, &pauseDeploy)
	pauseJob := pauseDeploy["jobId"].(string)
	// Stop immediately before any step executes!
	var stopOut portalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/deploy/modifyJobStatus", portalInput{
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
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/deploy/modifyJobStatus", portalInput{
		"jobId": pauseJob, "newStatus": "running",
	}, admin, 200, &resumeOut)
	if resumeOut["code"] != "200" {
		t.Fatalf("modifyJobStatus running failed: %+v", resumeOut)
	}
	driveAll(5)
	if err := s.DB.QueryRow(`SELECT payload->>'status' FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family='dp_appmodel_job_t' AND id=$1`, pauseJob).Scan(&status); err != nil || status != "success" {
		t.Fatalf("resumed job status=%q want success err=%v", status, err)
	}
	apiMu.Lock()
	if len(apiHits) != 2 {
		t.Fatalf("resumed job should execute sendAPI once: %v", apiHits)
	}
	apiMu.Unlock()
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
		Delivery:    delivery.Options{CredentialKey: credKey},
	})
	admin := loginProjectionUser(t, h, "admin")
	seedSaltHostFixture(t, s, credKey, mockSalt.server.URL, app, "eng-asset-1", "eng-salt-1", "192.0.2.96", "eng-salt-minion-1")

	// Seed a dialing AppModel with a built-in Salt script check ("uname -s").
	dialModel := `{"amId":"dial-script-m","amName":"dial-script-m","amVersion":"1.0","amType":"app","appId":"` + app + `","steps":[{"stepName":"check-os","stepType":"script","scriptType":"sh","execUser":"root","script":"uname -s","hosts":["eng-salt-1"]}]}`
	if _, err := s.DB.Exec(`INSERT INTO `+store.LegacyTablePrefix+`deployment_doc(family,id,payload) VALUES('dp_appmodel_t','dial-script-m',$1::jsonb)`, dialModel); err != nil {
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

	// 1. Trigger POST dialingtest and drive to real Salt script completion
	var dialOut portalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/model/api/deploy/project/service/dialingtest?id=eng-svc-1", nil, admin, 200, &dialOut)
	if dialOut["code"] != "200" {
		t.Fatalf("dialingtest admission failed: %+v", dialOut)
	}
	for range 8 {
		_, _ = s.DB.Exec(`UPDATE ` + store.LegacyTablePrefix + `engineering_items SET due=clock_timestamp()-interval '1 second' WHERE state IN ('waiting','watch')`)
		if _, err := s.processEngineering(t.Context()); err != nil {
			t.Fatal(err)
		}
		_, _ = s.DB.Exec(`UPDATE ` + store.LegacyTablePrefix + `deployment_doc SET payload=payload - 'controlCheckedAt' WHERE family='dp_appmodel_job_t'`)
		if err := s.ReconcileLegacyAppDeploy(t.Context()); err != nil {
			t.Fatal(err)
		}
		_, _ = s.DB.Exec(`UPDATE ` + store.LegacyTablePrefix + `basic_salt_ops SET next_attempt=clock_timestamp()-interval '1 second' WHERE phase<>'finished'`)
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
	if _, err := s.DB.Exec(`INSERT INTO `+store.LegacyTablePrefix+`deployment_doc(family,id,payload) VALUES
 ('dp_appmodel_job_t',$1,jsonb_build_object('jobId',$1::text,'appId',$2::text,'status','running','pluginType','local-model-script','createBy','initial-admin','taskList','[]'::jsonb))`, cancelJob, app); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO legacy_deploy_service_log(id,project_id,app_id,service_id,service_name,deploy_type,deploy_level,batch_id,stage,status)
 VALUES('eng-svc-2','eng-proj-1',$1,'svc-cancel','SvcCancel','appDeploy','M2',2,'deploy','run')`, app); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO `+store.LegacyTablePrefix+`engineering_runs(id,project,task_key,stage,level,actor,state)
 VALUES('eng-run-cancel','eng-proj-1',$1,'deploy','M2','initial-admin','running')`, engineeringKey("batch", "eng-proj-1", "")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`INSERT INTO `+store.LegacyTablePrefix+`engineering_items(run_id,service,position,state,inputs,receipt,due)
 VALUES('eng-run-cancel','eng-svc-2',1,'watch','{}'::jsonb,jsonb_build_object('provider','appDeploy','jobId',$1::text,'appId',$2::text),clock_timestamp()+interval '1 minute')`, cancelJob, app); err != nil {
		t.Fatal(err)
	}
	var cancelOut portalInput
	identityRequest(t, h, "POST", engineeringAPI+"/cancel/batch?projectId=eng-proj-1", nil, admin, 200, &cancelOut)
	if cancelOut["code"] != "200" {
		t.Fatalf("engineering batch cancel failed: %+v", cancelOut)
	}
	var jobStatus string
	if err := s.DB.QueryRow(`SELECT payload->>'status' FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family='dp_appmodel_job_t' AND id=$1`, cancelJob).Scan(&jobStatus); err != nil || jobStatus != "stop" {
		t.Fatalf("in-flight local appDeploy job was not stopped by batch cancel: status=%q err=%v", jobStatus, err)
	}
	// Reconcile engineering item so it reaches 'cancel' cleanly.
	if _, err := s.processEngineering(t.Context()); err != nil {
		t.Fatal(err)
	}
	var itemState, runState string
	if err := s.DB.QueryRow(`SELECT i.state, r.state FROM `+store.LegacyTablePrefix+`engineering_items i JOIN `+store.LegacyTablePrefix+`engineering_runs r ON r.id=i.run_id WHERE i.run_id='eng-run-cancel'`).Scan(&itemState, &runState); err != nil || itemState != "cancel" || runState != "cancel" {
		t.Fatalf("batch cancel engineering item/run state mismatch: item=%q run=%q err=%v", itemState, runState, err)
	}
}

// TestSendAPIStepRuleStructuralSaveValidation covers Audit Issue 8 save-time validation:
// structural host/port/path-segment matching and rejection of dynamic scheme/host or
// all-variable URLs at template save time.
func TestSendAPIStepRuleStructuralSaveValidation(t *testing.T) {
	s, h := projectionServer(t, Options{})
	_ = s
	admin := loginProjectionUser(t, h, "admin")

	var rule apicall.APICallRule
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/api-call-rules", map[string]any{
		"name":        "example-host-rule",
		"httpsPrefix": "HTTPS://API.Example.COM:443/",
		"authType":    apicall.AuthTypeBearer,
		"credentials": map[string]any{"token": "demo-bearer-token"},
	}, admin, http.StatusCreated, &rule)
	if rule.HTTPSPrefix != "https://api.example.com" {
		t.Fatalf("expected normalized prefix https://api.example.com, got %q", rule.HTTPSPrefix)
	}

	saveWithURL := func(name, apiURL string) portalInput {
		t.Helper()
		var out portalInput
		identityRequest(t, h, http.MethodPost, deploy.Prefix+"/save", portalInput{
			"amName": name, "amVersion": "1.0.0", "amType": "app", "share": "N",
			"steps": []portalInput{
				{"stepType": "startStep", "stepName": "开始"},
				{"stepType": "sendAPI", "stepName": "调用接口", "execMachine": "local", "apiType": "POST", "apiUrl": apiURL, "successCode": "200", "outParam": "API_RES::code"},
			},
		}, admin, http.StatusOK, &out)
		return out
	}

	for i, badURL := range []string{
		"https://${host}/x",
		"${apiUrl}",
		"https://api.example.com.attacker.example/steal",
		"https://api.example.com:8443/other-service",
		"https://api.example.computer/x",
	} {
		resp := saveWithURL("bad-api-"+strings.Repeat("x", i+1), badURL)
		if resp["code"] != "201" {
			t.Fatalf("expected save rejection for %q, got %+v", badURL, resp)
		}
	}

	for i, goodURL := range []string{
		"https://api.example.com/v1/orders",
		"https://api.example.com/${path}",
	} {
		resp := saveWithURL("good-api-"+strings.Repeat("g", i+1), goodURL)
		if resp["code"] != "200" {
			t.Fatalf("expected save acceptance for %q, got %+v", goodURL, resp)
		}
	}
}
