package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"hiops/internal/delivery"
	"hiops/internal/deploy"
	"hiops/internal/store"
)

func TestModelStackCatalogEngineeringPermissionPostgres(t *testing.T) {
	const project, app = "main", "engineering-catalog-app"
	const action = engineeringAPI + "/start/deploy/single"
	const policy = testSystemEnvironments + "/" + project + "/policies/"
	s, h := projectionServer(t, Options{LegacyAppID: app, Delivery: delivery.Options{CredentialKey: strings.Repeat("71", 32)}})
	admin := loginProjectionUser(t, h, "admin")
	actor := grantProjectionUser(t, h, admin, project, "engineering-catalog-owner", "operator")
	owner := loginProjectionUser(t, h, actor.Username)
	ctx := t.Context()

	post := func(path string, input any, session *http.Cookie, expectedStatus int) portalInput {
		t.Helper()
		var out portalInput
		identityRequest(t, h, http.MethodPost, path, input, session, expectedStatus, &out)
		return out
	}
	adminPolicy := func(path string, input portalInput) portalInput {
		t.Helper()
		out := post(policy+path, input, admin, 200)
		if out["status"] != "0000" {
			t.Fatalf("policy operation %s failed: %v", path, out)
		}
		return out
	}
	role := adminPolicy("rolesmanager", portalInput{"roleCode": "catalog.fixture", "roleName": "Fixture catalog"})["id"]
	permissions := make(map[string]any, 2)
	for _, route := range []string{"addGroup", "addStack"} {
		perm := adminPolicy("permmanager", portalInput{"permCode": "catalog.fixture." + route, "permName": "Fixture " + route})["id"]
		adminPolicy("authManager/add", portalInput{"uriPattern": deploy.StackPrefix + "/" + route, "method": "POST", "permId": perm})
		permissions[route] = perm
	}
	setCatalogGrants := func(revoked string) {
		t.Helper()
		list := make([]portalInput, 0, len(permissions))
		for _, route := range []string{"addGroup", "addStack"} {
			if route != revoked {
				list = append(list, portalInput{"permId": permissions[route]})
			}
		}
		adminPolicy("rolepermmanager/updatePermListForRole", portalInput{"id": role, "rolePermList": list})
	}
	setCatalogGrants("")
	adminPolicy("userrolemanager", portalInput{"roleId": role, "userId": actor.ID})
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := s.DB.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO legacy_deploy_project(id,name,version) VALUES('catalog-engineering','Fixture engineering','1')`)

	var groupIDs []string
	for idx, revoked := range []string{"addGroup", "addStack"} {
		t.Run(revoked, func(t *testing.T) {
			suffix := fmt.Sprint(idx + 1)
			serviceID, groupName := "catalog-entry-"+suffix, "catalog-group-"+suffix
			host, address, port := "catalog-host-"+suffix, "192.0.2.8"+suffix, 8090+idx
			model := post(deploy.Prefix+"/save", portalInput{
				"amName": "Engineering catalog " + suffix, "amVersion": "1", "amType": "app", "share": "N",
				"steps": []portalInput{
					{"stepType": "createStack", "stepName": "Catalog", "hostInfos": "$" + "{catalogHosts}",
						"groupId": "original-placeholder", "groupName": groupName, "port": port,
						"processRule": "fixture-process", "runUser": "fixture-user", "workPath": "/fixture/work", "logPath": "/fixture/log",
						"command": []portalInput{{"name": "Display", "script": "fixture-display-text"}}},
					{"stepType": "startStep", "stepName": "Successor"},
				},
			}, owner, 200)
			modelID := portalText(model, "data")
			if !recSuccess(model) || modelID == "" {
				t.Fatalf("original model save refused the stack definition: %+v", model)
			}
			parameters, err := json.Marshal(portalInput{"id": modelID, "appid": app, "serviceConfig": []portalInput{
				{"key": "catalogHosts", "type": "hosts", "value": []portalInput{{"hostName": host, "ip": address}}},
			}})
			if err != nil {
				t.Fatal(err)
			}
			exec(`INSERT INTO legacy_deploy_service_log
(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter)
VALUES($1,'catalog-engineering',$2,$1,'Fixture model',$3,'appDeploy','M3',1,'suspend',$4)`, serviceID, modelID, app, string(parameters))
			start := post(action+"?projectId=catalog-engineering&deployLevel=M3&id="+serviceID, nil, owner, 200)
			if !recSuccess(start) {
				t.Fatalf("original engineering endpoint did not accept the operator: %+v", start)
			}
			if worked, err := s.processEngineering(ctx); !worked || err != nil {
				t.Fatalf("engineering worker did not admit the catalog model: %t %v", worked, err)
			}
			var jobID, state, origin, admittedActor, admittedApp, binding string
			err = s.DB.QueryRowContext(ctx, `SELECT d.id,i.state,w.action,w.actor,w.app_id,w.binding
FROM `+store.LegacyTablePrefix+`engineering_items i JOIN `+store.LegacyTablePrefix+`deployment_doc d ON d.id=i.receipt->>'jobId' AND d.family='dp_appmodel_job_t'
JOIN `+store.LegacyTablePrefix+`appmodel_runtime_work w ON w.job_id=d.id WHERE i.service=$1`, serviceID).
				Scan(&jobID, &state, &origin, &admittedActor, &admittedApp, &binding)
			if err != nil || jobID == "" || state != "watch" || origin != action ||
				admittedActor != actor.ID || admittedApp != app || !strings.HasPrefix(binding, "stack-catalog:") {
				var detail string
				_ = s.DB.QueryRowContext(ctx, "SELECT detail FROM "+store.LegacyTablePrefix+"engineering_items WHERE service=$1", serviceID).Scan(&detail)
				t.Fatalf("engineering lost the original job identity or failed admission: state=%q origin=%q detail=%q err=%v", state, origin, detail, err)
			}

			checkWrites := func(want int) {
				t.Helper()
				var count int
				if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM `+store.LegacyTablePrefix+`deployment_doc
WHERE (family='dp_stack_group_t' AND (payload->>'modelJobId'=$1 OR payload->>'groupName'=$2))
 OR (family='dp_stack_data_t' AND (payload->>'modelJobId'=$1 OR payload->>'hostName'=$3))`,
					jobID, groupName, host).Scan(&count); err != nil || count != want {
					t.Fatalf("catalog writes=%d, want %d: %v", count, want, err)
				}
			}
			checkWrites(0)
			setCatalogGrants(revoked)
			post(deploy.StackPrefix+"/"+revoked, portalInput{}, owner, 403)
			for _, route := range []string{"addGroup", "addStack"} {
				if route != revoked {
					if got := post(deploy.StackPrefix+"/"+route, portalInput{}, owner, 200); got["code"] != "201" {
						t.Fatalf("empty payload on the retained route should reach ordinary validation: %+v", got)
					}
				}
			}
			if err := s.ReconcileLegacyAppDeploy(ctx); err != nil {
				t.Fatal(err)
			}
			checkWrites(0)
			var taskID, stepState, successor string
			err = s.DB.QueryRowContext(ctx, `SELECT t.id,t.payload->>'status',n.payload->>'status'
FROM `+store.LegacyTablePrefix+`deployment_doc t JOIN `+store.LegacyTablePrefix+`deployment_doc n ON n.family=t.family
 AND n.payload->>'jobId'=t.payload->>'jobId' AND n.payload->>'taskType'='startStep'
WHERE t.family='dp_appmodel_task_t' AND t.payload->>'jobId'=$1 AND t.payload->>'taskType'='createStack'`, jobID).
				Scan(&taskID, &stepState, &successor)
			if err != nil || stepState != "running" || successor != "create" {
				t.Fatalf("revocation released the graph: %s/%s %v", stepState, successor, err)
			}
			setCatalogGrants("")
			for range 4 {
				exec(`UPDATE `+store.LegacyTablePrefix+`deployment_doc SET payload=payload-'controlCheckedAt' WHERE family='dp_appmodel_job_t' AND id=$1`, jobID)
				if err := s.ReconcileLegacyAppDeploy(ctx); err != nil {
					t.Fatal(err)
				}
			}
			checkWrites(2)
			var gid, child, jobLink, templateLink, hostName, ip, portText, loggedStack, loggedState, command string
			err = s.DB.QueryRowContext(ctx, `SELECT g.id,m.id,g.payload->'appStackId'->>0,g.payload->>'appModelId',
 m.payload->>'hostName',m.payload->>'hostIp',m.payload->>'port',l.payload->>'stackId',l.payload->>'status',
 m.payload->'command'->0->>'script'
FROM `+store.LegacyTablePrefix+`deployment_doc g
JOIN `+store.LegacyTablePrefix+`deployment_doc m ON m.family='dp_stack_data_t' AND m.payload->>'groupId'=g.id AND m.payload->>'appId'=$2
JOIN `+store.LegacyTablePrefix+`deployment_doc l ON l.family='dp_appmodel_tasklog_t' AND l.id=m.payload->>'modelHostLogId'
 AND l.payload->>'jobId'=$1 AND l.payload->>'taskId'=$3 AND l.payload->>'appId'=$2
WHERE g.family='dp_stack_group_t' AND g.payload->>'modelJobId'=$1 AND g.payload->>'appId'=$2
 AND g.payload->>'modelTaskId'=$3 AND g.payload->>'createBy'=$4 AND g.payload->>'groupName'=$5`, jobID, app, taskID, actor.ID, groupName).
				Scan(&gid, &child, &jobLink, &templateLink, &hostName, &ip, &portText, &loggedStack, &loggedState, &command)
			if err != nil || gid == "" || child == "" || jobLink != jobID || templateLink != modelID || hostName != host || ip != address ||
				portText != fmt.Sprint(port) || loggedState != "success" || loggedStack != child || command != "fixture-display-text" {
				t.Fatalf("restored grant did not retain the original job, group, member and metadata: group=%q host=%q log=%q %v", gid, hostName, loggedState, err)
			}
			groupIDs = append(groupIDs, gid)

			exec("UPDATE "+store.LegacyTablePrefix+"engineering_items SET due=clock_timestamp() WHERE service=$1", serviceID)
			if worked, err := s.processEngineering(ctx); !worked || err != nil {
				t.Fatalf("engineering did not see the restored job's terminal receipt: %t %v", worked, err)
			}
			var jobLinkFinal, itemState, runState, serviceState, successorState string
			err = s.DB.QueryRowContext(ctx, `SELECT i.receipt->>'jobId',i.state,r.state,l.status,n.payload->>'status'
FROM `+store.LegacyTablePrefix+`engineering_items i JOIN `+store.LegacyTablePrefix+`engineering_runs r ON r.id=i.run_id
JOIN legacy_deploy_service_log l ON l.id=i.service
JOIN `+store.LegacyTablePrefix+`deployment_doc n ON n.family='dp_appmodel_task_t' AND n.payload->>'taskType'='startStep'
 AND n.payload->>'jobId'=i.receipt->>'jobId' WHERE i.service=$1`, serviceID).
				Scan(&jobLinkFinal, &itemState, &runState, &serviceState, &successorState)
			if err != nil || jobLinkFinal != jobID || itemState != "success" || runState != "success" ||
				serviceState != "success" || successorState != "success" {
				t.Fatalf("engineering did not retain the original job through completion: %s %s %s %s %s %v",
					jobLinkFinal, itemState, runState, serviceState, successorState, err)
			}
		})
	}

	other := createProjectionEnvironment(t, h, admin, "Catalog isolation")
	identityRequest(t, h, http.MethodPut, testSystemEnvironments+"/"+other+"/members/"+actor.ID,
		portalInput{"role": "operator"}, admin, 200, nil)
	identityRequest(t, h, http.MethodPost, testNativeAPI+"/session/environment", portalInput{"environmentId": other}, owner, 200, nil)
	for _, groupID := range groupIDs {
		for _, route := range []string{"queryGroup", "queryStack"} {
			result := post(deploy.StackPrefix+"/"+route, portalInput{"groupId": groupID}, owner, 200)
			rows, ok := result["data"].([]any)
			if !recSuccess(result) || !ok || len(rows) != 0 {
				t.Fatalf("selected foreign environment could see %s for group %s", route, groupID)
			}
		}
	}
}
