package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/delivery"
	"hiops/internal/deploy"
	"hiops/internal/store"
)

func TestModelInstallEngineeringOriginPostgres(t *testing.T) {
	for _, outcome := range []string{"authorized-lease", "revoked-before-node-admission", "revoked-after-node-admission"} {
		t.Run(outcome, func(t *testing.T) {
			const project, app = "main", "engineering-minion-app"
			s, h := projectionServer(t, Options{LegacyAppID: app, Delivery: delivery.Options{CredentialKey: strings.Repeat("49", 32)}})
			admin := loginProjectionUser(t, h, "admin")
			actor := grantProjectionUser(t, h, admin, project, "minion-engineering-owner", "admin")
			owner := loginProjectionUser(t, h, actor.Username)
			const node, host, address, master = "engineering-install-node", "engineering-fixture", "192.0.2.71", "192.0.2.72"
			const token = "engineering-install-local-node-fixture"
			exec := func(command string, args ...any) {
				t.Helper()
				if _, err := s.DB.ExecContext(t.Context(), command, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`INSERT INTO nodes(id,project_id,name,environment,address,token_hash) VALUES($1,$2,$3,'staging',$4,$5)`, node, project, host, address, releaseHash([]byte(token)))
			exec(`INSERT INTO `+store.LegacyTablePrefix+`master_configs(endpoint,address,username,secret,properties,creator,updater)
 VALUES('https://192.0.2.72',$1,'fixture','unused'::bytea,'{}','fixture','fixture')`, master)
			postAgent := func(path string, body any) portalInput {
				t.Helper()
				raw, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, bytes.NewReader(raw))
				req.Header.Set("Authorization", "Bearer "+token)
				req.Header.Set("X-Node-ID", node)
				result := httptest.NewRecorder()
				h.ServeHTTP(result, req)
				var response portalInput
				if err := json.Unmarshal(result.Body.Bytes(), &response); result.Code != 200 || err != nil {
					t.Fatalf("agent endpoint %s returned HTTP %d: %s (%v)", path, result.Code, result.Body, err)
				}
				return response
			}
			postAgent(agentproto.ProvisionCandidatePath, agentproto.ProvisionCandidate{Version: "1.0.0", Digest: strings.Repeat("a", 64)})
			var model portalInput
			identityRequest(t, h, http.MethodPost, deploy.Prefix+"/save", portalInput{
				"amName": "工程节点安装", "amVersion": "1", "amType": "app", "share": "N",
				"steps": []portalInput{{"stepType": "installMinion", "stepName": "安装", "masterIp": master,
					"minionIp": address, "minionHostName": host, "outParam": "fixtureHosts", "timeOut": 90},
					{"stepType": "startStep", "stepName": "后继"}},
			}, owner, 200, &model)
			modelID := portalText(model, "data")
			if !recSuccess(model) || modelID == "" {
				t.Fatalf("could not save engineering install model: %+v", model)
			}
			exec(`INSERT INTO legacy_deploy_project(id,name,version) VALUES('minion-engineering','工程','1')`)
			payload, err := json.Marshal(portalInput{"id": modelID, "appid": app, "serviceConfig": []portalInput{}})
			if err != nil {
				t.Fatal(err)
			}
			exec(`INSERT INTO legacy_deploy_service_log(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter)
 VALUES('install-service','minion-engineering',$1,'应用','应用',$2,'appDeploy','M3',1,'suspend',$3)`, modelID, app, string(payload))
			const action = engineeringAPI + "/start/deploy/single"
			var accepted portalInput
			identityRequest(t, h, http.MethodPost, action+"?projectId=minion-engineering&deployLevel=M3&id=install-service", nil, owner, 200, &accepted)
			if !recSuccess(accepted) {
				t.Fatalf("could not queue original engineering operation: %+v", accepted)
			}
			if worked, err := s.processEngineering(t.Context()); !worked || err != nil {
				t.Fatalf("engineering worker did not admit install model: %t %v", worked, err)
			}
			var modelJob, engineeringState, modelState, origin, ownerID, workApp, binding string
			err = s.DB.QueryRow(`SELECT d.id,i.state,d.payload->>'status',w.action,w.actor,w.app_id,w.binding
 FROM `+store.LegacyTablePrefix+`engineering_items i JOIN `+store.LegacyTablePrefix+`deployment_doc d ON d.id=i.receipt->>'jobId' AND d.family='dp_appmodel_job_t'
 JOIN `+store.LegacyTablePrefix+`appmodel_runtime_work w ON w.job_id=d.id WHERE i.service='install-service'`).
				Scan(&modelJob, &engineeringState, &modelState, &origin, &ownerID, &workApp, &binding)
			if err != nil || engineeringState != "watch" || modelState != "create" || origin != action || ownerID != actor.ID || workApp != app || binding == "" {
				t.Fatalf("engineering did not persist the correct private admission: job=%s item=%s state=%s action=%s actor=%s app=%s binding=%t: %v",
					modelJob, engineeringState, modelState, origin, ownerID, workApp, binding != "", err)
			}
			nativeCount := func() int {
				t.Helper()
				var count int
				if err := s.DB.QueryRow(`SELECT count(*) FROM relay_node_agent_installs WHERE node_id=$1`, node).Scan(&count); err != nil {
					t.Fatal(err)
				}
				return count
			}
			revokeInstall := func() {
				t.Helper()
				identityRequest(t, h, http.MethodPut, testSystemEnvironments+"/"+project+"/members/"+actor.ID, portalInput{"role": "operator"}, admin, 200, nil)
			}
			if nativeCount() != 0 {
				t.Fatal("engineering planning dispatched a native installation before graph execution")
			}
			if outcome == "revoked-before-node-admission" {
				revokeInstall()
			}
			if err := s.ReconcileLegacyAppDeploy(t.Context()); err != nil {
				t.Fatal(err)
			}
			if outcome == "revoked-before-node-admission" {
				if nativeCount() != 0 {
					t.Fatal("graph admitted a native installation after permission revocation")
				}
				var state string
				if err := s.DB.QueryRow(`SELECT payload->>'status' FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family='dp_appmodel_task_t' AND payload->>'jobId'=$1 AND payload->>'taskType'='installMinion'`, modelJob).Scan(&state); err != nil || state != "fail" {
					t.Fatalf("install task did not record the revoked admission: %s %v", state, err)
				}
				return
			}
			var target, targetProject, targetApp, parentAction, parentActor, nativeJob, modelTask, queueState string
			err = s.DB.QueryRow(`SELECT c.id,p.payload->>'project',p.payload->>'appid',p.payload->>'modelAction',p.payload->>'createdBy',p.id,p.payload->>'modelTask',q.status
 FROM `+store.LegacyTablePrefix+`deployment_doc p JOIN `+store.LegacyTablePrefix+`deployment_doc c ON c.family='iac_sub_job_t' AND c.payload->>'parentJobId'=p.id
 JOIN relay_node_agent_installs q ON q.id=c.id
 JOIN `+store.LegacyTablePrefix+`appmodel_runtime_work w ON w.job_id=p.payload->>'modelJob' AND w.pending_task=p.payload->>'modelTask' AND w.pending_request IS NOT NULL
 WHERE p.family='iac_job_t' AND p.payload->>'modelJob'=$1 AND p.payload->>'executor'=$2`, modelJob, deploy.IACInstallMinionExecutor).
				Scan(&target, &targetProject, &targetApp, &parentAction, &parentActor, &nativeJob, &modelTask, &queueState)
			if err != nil || targetProject != project || targetApp != app || parentAction != origin || parentActor != ownerID || queueState != "queued" ||
				!strings.HasPrefix(target, deploy.ModelInstallIDPrefix) || !strings.HasPrefix(nativeJob, "model-install-") || modelTask == "" || nativeCount() != 1 {
				t.Fatalf("native job did not retain engineering scope/action and pending task: %s %s %s %s %s %s %s: %v", target, targetProject, targetApp, parentAction, parentActor, modelTask, queueState, err)
			}
			if outcome == "revoked-after-node-admission" {
				revokeInstall()
			}
			claimed := postAgent(agentproto.ProvisionClaimPath, nil)
			if outcome == "revoked-after-node-admission" {
				if claimed["work"] != nil {
					t.Fatal("supervisor received installation after original source authority was revoked")
				}
				var leased bool
				if err := s.DB.QueryRow(`SELECT lease_hash IS NOT NULL FROM relay_node_agent_installs WHERE id=$1`, target).Scan(&leased); err != nil || leased {
					t.Fatalf("revoked supervisor work obtained a lease: %t %v", leased, err)
				}
				return
			}
			work, ok := claimed["work"].(map[string]any)
			if !ok || work["id"] != target {
				t.Fatal("valid supervisor did not lease the original engineering target")
			}
		})
	}
}
