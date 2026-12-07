package platform

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"liveops/internal/legacyappmodel"
	"liveops/internal/legacydelivery"
)

func TestAppModelACLCreateCheckAndDeleteAndDLQRecoveryPostgres(t *testing.T) {
	if isolateSaltTestCA(t, t.Name()) {
		return
	}
	const app = "model-acl-app"
	credKey := strings.Repeat("72", 32)

	var mu sync.Mutex
	var createdRules []string
	var deletedRules []string
	checkPolls := map[string]int{}
	ruleSeq := 0
	pauseGate := false

	aclSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		key := r.Header.Get("appKey")
		mu.Lock()
		defer mu.Unlock()
		switch key {
		case "find-acl":
			_, _ = w.Write([]byte(`{"code":"200","data":{"data":[{"id":"acl-uuid-01"}]}}`))
		case "create-acl-rule":
			var req struct {
				Data struct {
					Attributes struct {
						SourceIP string `json:"source_ip_address"`
						DestIP   string `json:"destination_ip_address"`
						DestPort string `json:"destination_port"`
					} `json:"attributes"`
				} `json:"data"`
			}
			_ = json.Unmarshal(body, &req)
			desc := req.Data.Attributes.SourceIP + "->" + req.Data.Attributes.DestIP + ":" + req.Data.Attributes.DestPort
			createdRules = append(createdRules, desc)
			// Simulate already-exists (11050015) on 10.0.0.1->10.1.0.1:80
			if desc == "10.0.0.1->10.1.0.1:80" {
				_, _ = w.Write([]byte(`{"code":"200","data":{"data":{"attributes":{"result_code":"11050015","result_description":"exists"}}}}`))
				return
			}
			ruleSeq++
			id := "rule-" + string(rune('0'+ruleSeq))
			jid := "vpcjob-" + string(rune('0'+ruleSeq))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "200",
				"data": map[string]any{
					"data": map[string]any{
						"id":         id,
						"attributes": map[string]any{"job_id": jid},
					},
				},
			})
		case "check-acl-job":
			jid := r.Header.Get("jobId")
			checkPolls[jid]++
			status := 3
			// First poll stays running (status=1), second returns status=3 (success)
			if checkPolls[jid] == 1 || pauseGate {
				status = 1
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "200",
				"data": map[string]any{"data": map[string]any{"attributes": map[string]any{"status": status}}},
			})
		case "delete-acl-rule":
			deletedRules = append(deletedRules, r.Header.Get("aclId")+"/"+r.Header.Get("ruleId"))
			_, _ = w.Write([]byte(`{"code":"200","data":{"deleted":true}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer aclSrv.Close()

	aclRaw, _ := json.Marshal(map[string]legacyappmodel.ACLProviderConfig{
		"main": {
			Endpoint: aclSrv.URL, LocalApp: app,
			FindACLKey: "find-acl", CreateACLRuleKey: "create-acl-rule",
			CheckJobKey: "check-acl-job", DeleteACLRuleKey: "delete-acl-rule",
			Authorization: "Bearer acl-token",
		},
	})
	aclProviders, err := legacyappmodel.DecodeACLProviders(string(aclRaw))
	if err != nil {
		t.Fatal(err)
	}

	s, h := projectionServer(t, Options{
		LegacyAppID:  app,
		Delivery:     legacydelivery.Options{CredentialKey: credKey},
		ACLProviders: aclProviders,
	})
	admin := loginProjectionUser(t, h, "admin")

	saveModel := func(amID string, steps []portalInput) {
		raw, _ := json.Marshal(portalInput{
			"amId": amID, "amName": amID, "amVersion": "1.0", "amType": "app", "appId": app, "steps": steps,
		})
		if _, err := s.DB.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES('dp_appmodel_t',$1,$2::jsonb)`, amID, string(raw)); err != nil {
			t.Fatal(err)
		}
	}

	// 2-step model: aclRuleCreate (Cartesian 2x1x2 = 4 rules, 1 already exists, 3 created with toDelete=true -> outParam) -> aclRuleDel (${createdAclDel})
	saveModel("model-acl-chain", []portalInput{
		{
			"stepName": "create-acl", "stepType": "aclRuleCreate",
			"accountName": "acct-1", "region": "cn-south-1", "securityArea": "dmz", "projectId": "proj-1",
			"outParam": "createdAclDel",
			"rules": []portalInput{{
				"protocol": "tcp", "ruleType": "ingress", "action": "allow",
				"sourceIp": "10.0.0.1,10.0.0.2", "sourcePort": "1-65535",
				"destinationIp": "10.1.0.1", "destinationPort": "80,443",
				"description": "allow web", "toDelete": true,
			}},
		},
		{
			"stepName": "cleanup-acl", "stepType": "aclRuleDel",
			"delData": "${createdAclDel}",
		},
	})

	// Pause mid-polling to prove DLQ-equivalent durable PostgreSQL resume without duplicate create calls!
	mu.Lock()
	pauseGate = true
	mu.Unlock()

	var deployOut portalInput
	identityRequest(t, h, "POST", "/liveops/opsAppDeploy/api/deploy/deployApp", portalInput{
		"jobName": "acl-chain-test", "amId": "model-acl-chain", "regions": "global", "timeOut": "300", "inputParams": []portalInput{},
	}, admin, 200, &deployOut)
	if deployOut["code"] != "200" {
		t.Fatalf("deployApp failed: %+v", deployOut)
	}
	jobID, _ := deployOut["jobId"].(string)
	if jobID == "" {
		t.Fatalf("expected jobId, got: %+v", deployOut)
	}

	// Drive find_acl + 4 create_rule + 1 running poll
	for i := 0; i < 8; i++ {
		_, _ = s.DB.Exec(`UPDATE liveops_deployment_doc SET payload=payload - 'controlCheckedAt' WHERE family='dp_appmodel_job_t'`)
		if err := s.ReconcileLegacyAppDeploy(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	createdBeforeStop := len(createdRules)
	mu.Unlock()
	if createdBeforeStop != 4 {
		t.Fatalf("expected 4 Cartesian ACL create attempts before stop, got %d (%v)", createdBeforeStop, createdRules)
	}

	// Stop job while polling is still in progress
	identityRequest(t, h, "POST", "/liveops/opsAppDeploy/api/deploy/modifyJobStatus", portalInput{
		"jobId": jobID, "appId": app, "status": "stop",
	}, admin, 200, nil)

	// Unblock polling and resume via modifyJobStatus (safe DLQ redrive parity)
	mu.Lock()
	pauseGate = false
	mu.Unlock()
	identityRequest(t, h, "POST", "/liveops/opsAppDeploy/api/deploy/modifyJobStatus", portalInput{
		"jobId": jobID, "appId": app, "status": "running",
	}, admin, 200, nil)

	for i := 0; i < 20; i++ {
		_, _ = s.DB.Exec(`UPDATE liveops_deployment_doc SET payload=payload - 'controlCheckedAt' WHERE family='dp_appmodel_job_t'`)
		if err := s.ReconcileLegacyAppDeploy(t.Context()); err != nil {
			t.Fatal(err)
		}
	}

	var status string
	if err := s.DB.QueryRow(`SELECT payload->>'status' FROM liveops_deployment_doc WHERE family='dp_appmodel_job_t' AND id=$1`, jobID).Scan(&status); err != nil || status != "success" {
		t.Fatalf("expected ACL chain job success after resume, got status=%q err=%v", status, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(createdRules) != 4 {
		t.Fatalf("resume duplicated ACL create calls! got %d want 4", len(createdRules))
	}
	if len(deletedRules) != 3 {
		t.Fatalf("expected aclRuleDel to delete 3 newly-created rules from outParam delData, got %d (%v)", len(deletedRules), deletedRules)
	}
}

func TestAppModelGaussOpDNSBindInitMasterHWCAndParityPostgres(t *testing.T) {
	if isolateSaltTestCA(t, t.Name()) {
		return
	}
	const app = "model-resource-suite-app"
	credKey := strings.Repeat("73", 32)
	sfsRoot := t.TempDir()
	mockSalt := newMockSaltServer(t)

	var mu sync.Mutex
	var gaussCreateBody map[string]any
	gaussChecks := 0
	dnsCreates := 0
	dnsChecks := 0
	masterSaved := false
	masterQueries := 0
	hwcVPCCalls := 0
	hwcSubnetCalls := 0
	var sendAPISignTime, sendAPINonce, sendAPISign string

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()

		// 1. Legacy sendAPI (X-SIGN-TIME / X-NONCE-TOKEN / X-SERVER-SIGN)
		if strings.HasPrefix(r.URL.Path, "/legacy-api/") {
			sendAPISignTime = r.Header.Get("X-SIGN-TIME")
			sendAPINonce = r.Header.Get("X-NONCE-TOKEN")
			sendAPISign = r.Header.Get("X-SERVER-SIGN")
			_, _ = w.Write([]byte(`{"code":"200","data":{"meta.info":{"ver":"v98-quoted"},"raw":"bare-ok"}}`))
			return
		}
		// 2. IaaS DNS Bind (dnstv1)
		if strings.HasPrefix(r.URL.Path, "/internal/iaas/network/dns/dnstv1/") {
			if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/records") {
				dnsCreates++
				_, _ = w.Write([]byte(`{"data":{"id":"dns-req-1","attributes":{"result_code":"success","job_id":"dns-job-1"}}}`))
				return
			}
			if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/jobs/dns-job-1") {
				dnsChecks++
				code := "10200001"
				if dnsChecks >= 2 {
					code = "10200000"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"attributes": map[string]any{"response_code": code}}})
				return
			}
		}
		// 3. Runtime appKey multiplexer (GaussOp, MasterReport, HWC IAM/VPC/Subnet)
		switch r.Header.Get("appKey") {
		case "gauss-create":
			_ = json.Unmarshal(body, &gaussCreateBody)
			_, _ = w.Write([]byte(`{"code":"200","data":{"data":{"id":"gauss-jid-99"}}}`))
		case "gauss-query":
			gaussChecks++
			st := "running"
			if gaussChecks >= 2 {
				st = "success"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "200", "data": map[string]any{"data": map[string]any{"status": st, "message": "gauss done"}}})
		case "master-save":
			masterSaved = true
			_, _ = w.Write([]byte(`{"code":"200","message":"ok"}`))
		case "master-query":
			masterQueries++
			rs := "initializing"
			if masterQueries >= 2 {
				rs = "ok"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "200", "data": map[string]any{"list": []map[string]any{{"masterIp": "192.0.2.50", "runningStatus": rs}}}})
		case "hwc-token":
			_, _ = w.Write([]byte(`{"code":"200","data":{"access_token":"hwc-tok-1"}}`))
		case "hwc-vpc":
			hwcVPCCalls++
			_, _ = w.Write([]byte(`{"code":"200","data":{"vpc":{"id":"vpc-hwc-101","name":"ent-vpc"}}}`))
		case "hwc-subnet":
			hwcSubnetCalls++
			_, _ = w.Write([]byte(`{"code":"200","data":{"subnet":{"id":"sub-hwc-202","name":"ent-sub","neutron_subnet_id":"nsub-1","neutron_network_id":"nnet-1"}}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	gaussRaw, _ := json.Marshal(map[string]legacyappmodel.GaussOpProviderConfig{
		"main": {Endpoint: srv.URL, LocalApp: app, ProviderApp: app, CreateKey: "gauss-create", QueryKey: "gauss-query", Region: "cn-south-1", Bucket: "kitting-bkt", SFSRoot: sfsRoot},
	})
	gaussProviders, err := legacyappmodel.DecodeGaussOpProviders(string(gaussRaw))
	if err != nil {
		t.Fatal(err)
	}
	dnsRaw, _ := json.Marshal(map[string]legacyappmodel.DNSBindProviderConfig{
		"main": {Endpoint: srv.URL, LocalApp: app, Authorization: "Bearer dns-tok", AllowedZones: []string{"example.internal"}},
	})
	dnsProviders, err := legacyappmodel.DecodeDNSBindProviders(string(dnsRaw))
	if err != nil {
		t.Fatal(err)
	}
	masterRaw, _ := json.Marshal(map[string]legacyappmodel.MasterReportProviderConfig{
		"main": {
			Endpoint: srv.URL, LocalApp: app, SaveKey: "master-save", QueryKey: "master-query",
			MasterAPIPattern: "https://e4xip:8443",
			Targets: []legacyappmodel.MasterReportInput{{
				MasterIP: "192.0.2.50", E4XIP: "192.0.2.51",
				Enterprise: "0123456789abcdef0123456789abcdef", Script: "approved-init",
			}},
		},
	})
	masterProviders, err := legacyappmodel.DecodeMasterReportProviders(string(masterRaw))
	if err != nil {
		t.Fatal(err)
	}
	cloudProvider, err := legacyappmodel.WithCloudRuntime(nil, srv.URL, "hwc-token", legacyappmodel.CloudCatalogSettings{
		HWCVPCKey: "hwc-vpc", HWCSubnetKey: "hwc-subnet", HWCProject: "hw-proj-1", HWCRegion: "cn-south-1",
	})
	if err != nil {
		t.Fatal(err)
	}

	scriptBody := "RESULT=salt-v96-ok\n"
	sum := sha256.Sum256([]byte(scriptBody))
	scriptRulesRaw, _ := json.Marshal([]legacyappmodel.IACScriptRule{{
		Environment: "main", App: app, User: "appuser", Type: "sh", Digest: hex.EncodeToString(sum[:]), Outputs: []string{"RESULT"},
	}})
	scriptRules, _ := legacyappmodel.ParseIACScriptRegistry(string(scriptRulesRaw))
	sendRulesRaw, _ := json.Marshal([]legacyappmodel.SendAPIRule{{
		Environment: "main", App: app, Prefix: srv.URL + "/legacy-api/", SignKey: "legacy-hmac-secret",
	}})
	sendRules, _ := legacyappmodel.ParseSendAPIRegistry(string(sendRulesRaw))

	s, h := projectionServer(t, Options{
		LegacyAppID:           app,
		Delivery:              legacydelivery.Options{CredentialKey: credKey},
		AppDeploy:             cloudProvider,
		GaussOpProviders:      gaussProviders,
		DNSBindProviders:      dnsProviders,
		MasterReportProviders: masterProviders,
		IACScriptRules:        scriptRules,
		SendAPIRules:          sendRules,
	})
	admin := loginProjectionUser(t, h, "admin")
	seedSaltHostFixture(t, s, credKey, mockSalt.server.URL, app, "e4x-asset-1", "e4x-host-1", "192.0.2.51", "e4x-minion-1")

	// Register a real sealed HWC cloud account via legacy API (uses LIVEOPS_CREDENTIAL_KEY)
	var acctOut portalInput
	identityRequest(t, h, "POST", "/liveops/opsAppDeploy/api/iamAccount/save", portalInput{
		"useCommission": "false", "enterprise": "ent-hwc-01", "project": "hw-proj-1", "account": "hwc-user", "secret": "hwc-secret-pass",
	}, admin, 200, &acctOut)
	if acctOut["code"] != "200" {
		t.Fatalf("iamAccount/save failed: %+v", acctOut)
	}

	saveModel := func(amID string, steps []portalInput) {
		raw, _ := json.Marshal(portalInput{
			"amId": amID, "amName": amID, "amVersion": "1.0", "amType": "app", "appId": app, "steps": steps,
		})
		if _, err := s.DB.Exec(`INSERT INTO liveops_deployment_doc(family,id,payload) VALUES('dp_appmodel_t',$1,$2::jsonb)`, amID, string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	runToTerminal := func(amID string, inputs []portalInput, extra ...portalInput) string {
		body := portalInput{"jobName": "job-" + amID, "amId": amID, "regions": "global", "timeOut": "300", "inputParams": inputs}
		for _, e := range extra {
			for k, v := range e {
				body[k] = v
			}
		}
		var out portalInput
		identityRequest(t, h, "POST", "/liveops/opsAppDeploy/api/deploy/deployApp", body, admin, 200, &out)
		jobID, _ := out["jobId"].(string)
		if out["code"] != "200" || jobID == "" {
			t.Fatalf("deploy %s failed: %+v", amID, out)
		}
		for i := 0; i < 25; i++ {
			_, _ = s.DB.Exec(`UPDATE liveops_deployment_doc SET payload=payload - 'controlCheckedAt' WHERE family='dp_appmodel_job_t'`)
			if err := s.ReconcileLegacyAppDeploy(t.Context()); err != nil {
				t.Fatal(err)
			}
			_, _ = s.DB.Exec(`UPDATE liveops_basic_salt_ops SET next_attempt=clock_timestamp()-interval '1 second' WHERE phase<>'finished'`)
			for range 3 {
				_, _ = s.processFoundationSaltOp(t.Context())
			}
		}
		var st string
		if err := s.DB.QueryRow(`SELECT payload->>'status' FROM liveops_deployment_doc WHERE family='dp_appmodel_job_t' AND id=$1`, jobID).Scan(&st); err != nil {
			t.Fatal(err)
		}
		if st != "success" {
			var logs string
			_ = s.DB.QueryRow(`SELECT coalesce(string_agg(payload::text, E'\n'),'') FROM liveops_deployment_doc WHERE family IN ('dp_appmodel_task_t','dp_appmodel_tasklog_t')`).Scan(&logs)
			t.Fatalf("model %s job %s status=%q want success\n%s", amID, jobID, st, logs)
		}
		return jobID
	}

	// A. GaussOp + DNSBind + InitMaster
	saveModel("model-gauss-dns-master", []portalInput{
		{
			"stepName": "gauss-init", "stepType": "gaussOp",
			"resourceTag": "orders-db", "dbUser": "app_u", "dbPass": "SuperSecret1!",
			"schema": "orders", "url": "10.0.0.9:8000", "dbInstance": "inst-1", "dbName": "bizdb",
			"sqlFile": "baseline.sql", "sqlContent": "CREATE TABLE ${TBL}(id int);",
			"storageType": "sfs",
			"replace": []portalInput{{"key": "${TBL}", "value": "t_orders"}},
		},
		{
			"stepName": "dns-bind", "stepType": "dnsBind",
			"domain": "svc.example.internal", "vip": "10.2.3.4",
			"accountName": "acct-1", "projectId": "proj-1", "region": "hc_cn-south-1",
		},
		{
			"stepName": "init-master", "stepType": "initMaster",
			"e4xHost": "e4x-host-1", "e4xIp": "192.0.2.51",
			"masterHost": "master-1", "masterIp": "192.0.2.50",
			"enterprise": "0123456789abcdef0123456789abcdef", "security_area": "dmz",
		},
	})
	runToTerminal("model-gauss-dns-master", []portalInput{})

	// Verify GaussOp SFS Liquibase changelog + substituted SQL + masked dp_resource_t
	var changelogFound, sqlFound bool
	_ = filepath.Walk(sfsRoot, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		data, _ := os.ReadFile(p)
		if info.Name() == "changelog.xml" && strings.Contains(string(data), "databaseChangeLog") {
			changelogFound = true
		}
		if strings.HasSuffix(info.Name(), ".sql") && strings.Contains(string(data), "CREATE TABLE t_orders") {
			sqlFound = true
		}
		return nil
	})
	if !changelogFound || !sqlFound {
		t.Fatalf("GaussOp SFS staging incomplete: changelog=%v sql=%v", changelogFound, sqlFound)
	}
	var maskedPass string
	if err := s.DB.QueryRow(`SELECT payload->'stackData'->>'dbPass' FROM liveops_deployment_doc WHERE family='dp_resource_t' LIMIT 1`).Scan(&maskedPass); err != nil || maskedPass != "******" {
		t.Fatalf("dp_resource_t did not mask dbPass: %q %v", maskedPass, err)
	}
	mu.Lock()
	if gaussCreateBody == nil || !masterSaved || masterQueries < 2 || dnsCreates != 1 || dnsChecks != 2 {
		mu.Unlock()
		t.Fatalf("unexpected provider counts: gauss=%v masterSaved=%v masterQ=%d dnsC=%d dnsQ=%d", gaussCreateBody != nil, masterSaved, masterQueries, dnsCreates, dnsChecks)
	}
	mu.Unlock()

	// Verify DNSBind idempotency: second run for same domain skips IaaS CreateRecord!
	saveModel("model-dns-idempotent", []portalInput{{
		"stepName": "dns-bind-2", "stepType": "dnsBind",
		"domain": "svc.example.internal", "vip": "10.2.3.4",
		"accountName": "acct-1", "projectId": "proj-1", "region": "hc_cn-south-1",
	}})
	runToTerminal("model-dns-idempotent", []portalInput{})
	mu.Lock()
	if dnsCreates != 1 {
		mu.Unlock()
		t.Fatalf("expected DNSBind idempotency (still 1 IaaS call), got %d", dnsCreates)
	}
	mu.Unlock()

	// B. HWC VPC + Subnet + Idempotency
	saveModel("model-hwc-net", []portalInput{
		{"stepName": "vpc", "stepType": "createVPCHWC", "vpcName": "ent-vpc", "cidr": "10.20.0.0/16", "hwProjectId": "hw-proj-1", "regions": "cn-south-1"},
		{"stepName": "subnet", "stepType": "createSubNetHWC", "subNetName": "ent-sub", "cidr": "10.20.1.0/24", "gatewayIp": "10.20.1.1", "hwProjectId": "hw-proj-1", "regions": "cn-south-1"},
	})
	runToTerminal("model-hwc-net", []portalInput{{"key": "enterpriseId", "type": "string", "value": "ent-hwc-01"}})
	runToTerminal("model-hwc-net", []portalInput{{"key": "enterpriseId", "type": "string", "value": "ent-hwc-01"}})
	mu.Lock()
	if hwcVPCCalls != 1 || hwcSubnetCalls != 1 {
		mu.Unlock()
		t.Fatalf("HWC network idempotency failed: vpc=%d subnet=%d", hwcVPCCalls, hwcSubnetCalls)
	}
	mu.Unlock()

	// C. Script (scriptParams + string-array exportParams) + SendAPI (Java X-SERVER-SIGN + quoted path + bare outParam)
	saveModel("model-script-sendapi-parity", []portalInput{
		{
			"stepName": "script-parity", "stepType": "script", "scriptType": "sh",
			"execUser": "appuser", "script": scriptBody, "hostInfos": "${hosts}",
			"scriptParams": []portalInput{{"key": "ENV_TAG", "value": "prod-98"}},
			"exportParams": []any{"RESULT"},
		},
		{
			"stepName": "sendapi-parity", "stepType": "sendAPI", "apiType": "POST",
			"apiUrl": srv.URL + "/legacy-api/check", "body": `{"ver":"${RESULT}"}`,
			"apigSign": true, "apigSignKey": "legacy-hmac-secret",
			"successCode": "200", "outParam": "quotedVer::data.'meta.info'.ver,bareOut",
		},
	})
	runToTerminal("model-script-sendapi-parity", []portalInput{{
		"key": "hosts", "type": "hosts",
		"value": []portalInput{{"hostName": "e4x-host-1", "ip": "192.0.2.51"}},
	}})

	mu.Lock()
	st, nonce, sig := sendAPISignTime, sendAPINonce, sendAPISign
	mu.Unlock()
	if st == "" || len(nonce) != 32 || len(sig) != 64 {
		t.Fatalf("legacy X-SERVER-SIGN headers missing/invalid: time=%q nonce=%q sig=%q", st, nonce, sig)
	}
	mac := hmac.New(sha256.New, []byte("legacy-hmac-secret"))
	_, _ = mac.Write([]byte(st + "|" + nonce))
	if want := hex.EncodeToString(mac.Sum(nil)); sig != want {
		t.Fatalf("legacy X-SERVER-SIGN mismatch: got %s want %s", sig, want)
	}
}
