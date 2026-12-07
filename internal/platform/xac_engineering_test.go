package platform

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"liveops/internal/legacyappmodel"
	"liveops/internal/legacydelivery"
)

func TestXACEngineeringOriginPostgres(t *testing.T) {
	for _, scenario := range []string{"verified", "revoked-during-validation"} {
		t.Run(scenario, func(t *testing.T) {
			const project, app, env = "main", "engineering-xac-app", "engineering-target"
			const action = engineeringAPI + "/start/deploy/single"
			const stack, template = "engineering-stack", "resource \"engineering_fixture\" {}"
			const remoteID, output = "engineering-receipt-1", "engineering-private-output"
			const operationToken = "engineering-loopback-token"

			// Each network round trip publishes its identity through normal HTTP.
			// The test revokes membership inside the execution-time validation,
			// after the engineering and model planning transactions committed.
			var checks, creates, queries atomic.Int32
			var onValidation func()
			actorID := make(chan string, 1)
			gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				expectedActor := <-actorID
				actorID <- expectedActor
				var hic map[string]string
				if err := json.Unmarshal([]byte(r.Header.Get("X-HIC-Info")), &hic); err != nil || len(hic) != 3 ||
					hic["appid"] != app || hic["env"] != env || hic["userid"] != expectedActor ||
					r.Header.Get("appid") != app || r.Header.Get("userid") != expectedActor ||
					r.Header.Get("Authorization") != operationToken || r.URL.Path != "/runtime" {
					t.Error("engineering request lost its original actor or registered application and target environment")
				}
				switch r.Header.Get("appKey") {
				case "validate", "create":
					op := r.Header.Get("appKey")
					var envelope portalInput
					err := json.NewDecoder(r.Body).Decode(&envelope)
					data := mapField(envelope, "data")
					attrs := mapField(data, "attributes")
					rendered, decodeErr := base64.StdEncoding.DecodeString(portalText(attrs, "template_body"))
					if err != nil || decodeErr != nil || r.Method != http.MethodPost || len(data) != 2 ||
						!strings.HasPrefix(string(rendered), template+"\n") ||
						!strings.Contains(string(rendered), "output \"result\" {\n  sensitive = true \n  value = engineering_fixture.value\n}\n") {
						t.Error("invalid original engineering XAC template envelope")
					}
					if op == "validate" {
						n := checks.Add(1)
						if portalText(data, "type") != "template" || len(attrs) != 1 ||
							r.Header.Get("X-LiveOps-Request-ID") != "" || r.Header.Get("jobId") != "" {
							t.Error("validation carried fields that belong to another operation")
						}
						if n == 2 && onValidation != nil {
							onValidation()
						}
						fmt.Fprint(w, `{"data":{"attributes":{"is_legal":true}}}`)
						return
					}
					creates.Add(1)
					attempt := r.Header.Get("X-LiveOps-Request-ID")
					if raw, err := hex.DecodeString(attempt); err != nil || len(raw) != 16 ||
						portalText(data, "type") != "stack" || portalText(attrs, "stack_name") != stack ||
						len(attrs) != 2 || r.Header.Get("jobId") != "" {
						t.Error("engineering create lost its exact physical stack or durable attempt")
					}
					fmt.Fprintf(w, `{"data":{"attributes":{"job_id":%q}}}`, remoteID)
				case "query":
					queries.Add(1)
					body, err := io.ReadAll(r.Body)
					if err != nil || len(body) != 0 || r.Method != http.MethodGet || r.Header.Get("jobId") != remoteID ||
						r.Header.Get("X-LiveOps-Request-ID") != "" {
						t.Error("engineering query did not use the original accepted receipt")
					}
					message := fmt.Sprintf(`{"type":"outputs","outputs":{"result":{"value":%q},"undeclared":{"value":"engineering-undeclared-output"}}}`, output)
					fmt.Fprintf(w, `{"code":"200","data":{"data":{"attributes":{"job_id":%q,"stack_name":%q,"appid":%q,"env":%q,"status":"3","msg":%q}}}}`,
						remoteID, stack, app, env, message)
				default:
					t.Errorf("unexpected engineering Runtime operation %q", r.Header.Get("appKey"))
				}
			}))
			defer gateway.Close()

			digest := sha256.Sum256([]byte(template))
			registered, err := legacyappmodel.NewXACProvider(project, legacyappmodel.XACProviderConfig{
				Endpoint: gateway.URL + "/runtime", LocalApp: app, TargetEnvironment: env,
				Authorization: operationToken, Method: http.MethodGet, ValidateKey: "validate", CreateKey: "create", QueryKey: "query",
				Targets: []legacyappmodel.XACTarget{{StackName: stack, TemplateSHA256: hex.EncodeToString(digest[:]),
					Outputs: []legacyappmodel.CSBStackParameter{{Key: "result", Value: "engineering_fixture.value"}}}},
			}, gateway.Client().Transport)
			if err != nil {
				t.Fatal(err)
			}
			s, h := projectionServer(t, Options{LegacyAppID: app, Delivery: legacydelivery.Options{CredentialKey: strings.Repeat("6a", 32)},
				XACProviders: map[string]*legacyappmodel.XACProvider{project: registered}})
			admin := loginProjectionUser(t, h, "admin")
			actor := grantProjectionUser(t, h, admin, project, "engineering-xac-owner", "admin")
			owner := loginProjectionUser(t, h, actor.Username)
			if scenario == "revoked-during-validation" {
				onValidation = func() {
					identityRequest(t, h, http.MethodPut, testSystemEnvironments+"/"+project+"/members/"+actor.ID,
						portalInput{"role": "viewer"}, admin, 200, nil)
				}
			}
			actorID <- actor.ID

			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := s.DB.ExecContext(t.Context(), query, args...); err != nil {
					t.Fatal(err)
				}
			}
			var saved portalInput
			identityRequest(t, h, http.MethodPost, legacyappmodel.Prefix+"/save", portalInput{
				"amName": "工程 XAC 验收", "amVersion": "1", "amType": "app", "share": "N",
				"steps": []portalInput{{"stepType": "xacDeploy", "stepName": "部署 XAC", "appid": app, "env": env, "stackName": stack,
					"templateBody": template, "outPuts": []portalInput{{"key": "result", "value": "engineering_fixture.value"}}, "timeOut": 120},
					{"stepType": "startStep", "stepName": "后继"}},
			}, owner, 200, &saved)
			model := portalText(saved, "data")
			if !recSuccess(saved) || model == "" || checks.Load() != 1 {
				t.Fatalf("original model save did not verify the registered template: %+v", saved)
			}
			exec("INSERT INTO legacy_deploy_project(id,name,version) VALUES('xac-engineering','工程','1')")
			parameters, err := json.Marshal(portalInput{"id": model, "appid": app, "serviceConfig": []portalInput{}})
			if err != nil {
				t.Fatal(err)
			}
			exec(`INSERT INTO legacy_deploy_service_log(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter)
 VALUES('xac-service','xac-engineering',$1,'应用','应用',$2,'appDeploy','M3',1,'suspend',$3)`, model, app, string(parameters))
			var accepted portalInput
			identityRequest(t, h, http.MethodPost, action+"?projectId=xac-engineering&deployLevel=M3&id=xac-service", nil, owner, 200, &accepted)
			if !recSuccess(accepted) {
				t.Fatalf("original engineering route rejected a registered XAC model: %+v", accepted)
			}
			if worked, err := s.processEngineering(t.Context()); err != nil || !worked {
				t.Fatalf("engineering queue did not admit XAC model: %t %v", worked, err)
			}
			var job, state, plugin, origin, who, workApp, ownerBinding, itemApp string
			err = s.DB.QueryRowContext(t.Context(), `SELECT d.id,i.state,d.payload->>'pluginType',w.action,w.actor,w.app_id,w.binding,i.receipt->>'appId'
 FROM liveops_engineering_items i JOIN liveops_deployment_doc d ON d.id=i.receipt->>'jobId' AND d.family='dp_appmodel_job_t'
 JOIN liveops_appmodel_runtime_work w ON w.job_id=d.id WHERE i.service='xac-service'`).
				Scan(&job, &state, &plugin, &origin, &who, &workApp, &ownerBinding, &itemApp)
			if err != nil || job == "" || state != "watch" || plugin != "local-model-xac" || origin != action ||
				who != actor.ID || workApp != app || itemApp != app || ownerBinding == "" || creates.Load() != 0 || queries.Load() != 0 {
				t.Fatalf("engineering admission lost its original private authority or sent early: %s %s %s %s %s %s %v",
					job, state, plugin, origin, workApp, itemApp, err)
			}

			expected := "success"
			if scenario == "revoked-during-validation" {
				expected = "fail"
			}
			for range 8 {
				exec(`UPDATE liveops_deployment_doc SET payload=payload-'controlCheckedAt'-'configCheckAfter'
 WHERE id=$1 OR (family='dp_appmodel_task_t' AND payload->>'jobId'=$1)`, job)
				if err := s.ReconcileLegacyAppDeploy(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := s.DB.QueryRowContext(t.Context(), "SELECT payload->>'status' FROM liveops_deployment_doc WHERE family='dp_appmodel_job_t' AND id=$1", job).Scan(&state); err != nil {
					t.Fatal(err)
				}
				if state == expected {
					break
				}
			}
			if state != expected || checks.Load() != 2 {
				t.Fatalf("application job=%s prechecks=%d, expected %s and both read validations", state, checks.Load(), expected)
			}
			exec("UPDATE liveops_engineering_items SET due=clock_timestamp() WHERE service='xac-service'")
			if worked, err := s.processEngineering(t.Context()); err != nil || !worked {
				t.Fatalf("engineering queue did not read the original terminal model result: %t %v", worked, err)
			}
			var finalJob, runState, serviceState string
			err = s.DB.QueryRowContext(t.Context(), `SELECT i.receipt->>'jobId',i.state,r.state,l.status
 FROM liveops_engineering_items i JOIN liveops_engineering_runs r ON r.id=i.run_id
 JOIN legacy_deploy_service_log l ON l.id=i.service WHERE i.service='xac-service'`).
				Scan(&finalJob, &state, &runState, &serviceState)
			if err != nil || finalJob != job || state != expected || runState != expected || serviceState != expected {
				t.Fatalf("engineering result not bound to original model job %s: %s %s %s %s %v", job, finalJob, state, runState, serviceState, err)
			}
			var receipts int
			if err := s.DB.QueryRowContext(t.Context(), "SELECT count(*) FROM liveops_appmodel_csb_stack_receipt WHERE job_id=$1", job).Scan(&receipts); err != nil {
				t.Fatal(err)
			}
			if expected == "fail" {
				if creates.Load() != 0 || queries.Load() != 0 || receipts != 0 {
					t.Fatal("revocation between read validation and write left an external dispatch or receipt")
				}
				return
			}
			var gotRemote, gotStatus, taskStatus string
			err = s.DB.QueryRowContext(t.Context(), `SELECT c.remote_id,c.provider_status,d.payload->>'status'
 FROM liveops_appmodel_csb_stack_receipt c JOIN liveops_deployment_doc d ON d.id=c.task_id AND d.family='dp_appmodel_task_t'
 WHERE c.job_id=$1 AND c.app_id=$2 AND c.state='success' AND d.payload->>'taskType'='xacDeploy'`, job, app).
				Scan(&gotRemote, &gotStatus, &taskStatus)
			if err != nil || receipts != 1 || gotRemote != remoteID || gotStatus != "3" || taskStatus != "success" ||
				creates.Load() != 1 || queries.Load() != 1 {
				t.Fatalf("engineering completed without exactly one linked XAC write and terminal read: %s %s %s, requests=%d/%d: %v",
					gotRemote, gotStatus, taskStatus, creates.Load(), queries.Load(), err)
			}
		})
	}
}
