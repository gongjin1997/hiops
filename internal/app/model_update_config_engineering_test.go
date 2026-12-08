package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/configcenter"
	"hiops/internal/delivery"
	"hiops/internal/deploy"
	"hiops/internal/store"
)

func TestModelUpdateConfigEngineeringPermissionsPostgres(t *testing.T) {
	const config = configcenter.DeploymentConfigUpdatePath
	for _, action := range []string{engineeringAPI + "/start/deploy/single", deploy.GroupPrefix + "/deploy"} {
		for _, target := range []string{"config", "origin"} {
			t.Run(action[strings.LastIndexByte(action, '/')+1:]+"-"+target, func(t *testing.T) {
				ctx := t.Context()
				const app = "main"
				s, h := projectionServer(t, Options{Delivery: delivery.Options{CredentialKey: strings.Repeat("71", 32)}})
				admin := loginProjectionUser(t, h, "admin")
				actor := grantProjectionUser(t, h, admin, "main", "update-config-fixture-operator", "operator")
				owner := loginProjectionUser(t, h, actor.Username)
				post := func(route string, input any, session *http.Cookie, status int) portalInput {
					t.Helper()
					payload, err := json.Marshal(input)
					if err != nil {
						t.Fatal(err)
					}
					req := httptest.NewRequest(http.MethodPost, route, bytes.NewReader(payload)).WithContext(ctx)
					req.Header.Set("Content-Type", "application/json")
					req.AddCookie(session)
					out := httptest.NewRecorder()
					h.ServeHTTP(out, req)
					var rep portalInput
					if err := json.Unmarshal(out.Body.Bytes(), &rep); out.Code != status || err != nil {
						t.Fatalf("%s: HTTP %d, want %d: %s (%v)", route, out.Code, status, out.Body, err)
					}
					return rep
				}
				success := func(route string, body any, session *http.Cookie) portalInput {
					t.Helper()
					rep := post(route, body, session, http.StatusOK)
					if !recSuccess(rep) {
						t.Fatalf("%s: %v", route, rep)
					}
					return rep
				}
				policy := func(path string, body portalInput) portalInput {
					t.Helper()
					rep := post(testSystemEnvironments+"/main/policies/"+path, body, admin, http.StatusOK)
					if rep["status"] != "0000" {
						t.Fatalf("system management %s: %v", path, rep)
					}
					return rep
				}
				role := policy("rolesmanager", portalInput{"roleCode": "update.config.fixture", "roleName": "Fixture config"})["id"]
				perms := map[string]any{}
				for _, p := range []struct{ key, route string }{{"origin", action}, {"config", config}} {
					perm := policy("permmanager", portalInput{"permCode": "update.config.fixture." + p.key, "permName": "Fixture " + p.key})["id"]
					policy("authManager/add", portalInput{"uriPattern": p.route, "method": "POST", "permId": perm})
					perms[p.key] = perm
				}
				grant := func(revoked string) {
					t.Helper()
					var list = make([]portalInput, 0, 2)
					for _, key := range []string{"origin", "config"} {
						if key != revoked {
							list = append(list, portalInput{"permId": perms[key]})
						}
					}
					policy("rolepermmanager/updatePermListForRole", portalInput{"id": role, "rolePermList": list})
				}
				grant("")
				policy("userrolemanager", portalInput{"roleId": role, "userId": actor.ID})
				const labelName = "FixtureUpdateLabel"
				success(configcenter.ManagerPrefix+"/addLabelConfig", portalInput{
					"labelName": labelName, "attribute": "fixture", "configs": []portalInput{
						{"name": "Current display name", "key": "fixtureKey", "type": "string", "value": "original-fixture"},
					},
				}, admin)
				var pid string
				err := s.DB.QueryRowContext(ctx, "SELECT p.id FROM legacy_config_center_docs p JOIN legacy_config_center_docs l ON l.id=p.payload->>'confId' WHERE p.kind='ops_configparams_t' AND l.kind='ops_configlabel_t' AND l.payload->>'labelName'=$1", labelName).Scan(&pid)
				if err != nil || pid == "" {
					t.Fatalf("no owned fixture setting: %v", err)
				}
				assertValue := func(value string) {
					t.Helper()
					var stored string
					if err := s.DB.QueryRowContext(ctx, "SELECT payload->>'value' FROM legacy_config_center_docs WHERE kind='ops_configparams_t' AND id=$1", pid).Scan(&stored); err != nil || stored != value {
						t.Fatalf("fixture config was not %q: got %q, %v", value, stored, err)
					}
				}
				template := portalText(success(deploy.Prefix+"/save", portalInput{
					"amName": "Engineering configuration fixture", "amVersion": "1", "amType": "app", "share": "N",
					"steps": []portalInput{
						{"stepType": "updateConfig", "stepName": "Set configuration", "configs": []portalInput{
							{"pid": pid, "key": "fixtureKey", "name": "Previous display name", "type": "string", "value": "updated-fixture"},
						}},
						{"stepType": "startStep", "stepName": "Successor"},
					},
				}, owner), "data")
				isEngineering := strings.HasPrefix(action, engineeringAPI)
				group := ""
				exec := func(q string, args ...any) {
					t.Helper()
					if _, err := s.DB.ExecContext(ctx, q, args...); err != nil {
						t.Fatal(err)
					}
				}
				if isEngineering {
					exec("INSERT INTO legacy_deploy_project(id,name,version) VALUES('update-config-fixture','Fixture','1')")
				} else {
					cfg := success(deploy.GroupPrefix+"/save", portalInput{
						"groupName": "Fixture update group", "groupVersion": "1", "serviceName": "Fixture", "microService": "Fixture",
						"amMembers": []portalInput{{"amId": template, "aliaName": "member"}},
					}, owner)
					group = portalText(cfg, "data")
					if group == "" {
						filter := success(deploy.GroupPrefix+"/query", portalInput{"groupName": "Fixture update group"}, owner)
						group = portalText(filter["data"].([]any)[0].(map[string]any), "id")
					}
				}
				submit := func(n int) string {
					t.Helper()
					name := fmt.Sprintf("fixture-update-%d", n)
					var id string
					if isEngineering {
						exec("INSERT INTO legacy_deploy_service_log(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter) VALUES($1,'update-config-fixture',$2,$1,$1,$3,'appDeploy','M3',1,'suspend',$4)",
							name, template, app, marshalEngineering(portalInput{"id": template, "appid": app}))
						success(action+"?projectId=update-config-fixture&deployLevel=M3&id="+name, nil, owner)
						if done, err := s.processEngineering(ctx); !done || err != nil {
							t.Fatalf("engine worker: %t %v", done, err)
						}
						err := s.DB.QueryRowContext(ctx, "SELECT receipt->>'jobId' FROM "+store.LegacyTablePrefix+"engineering_items WHERE service=$1 AND state='watch'", name).Scan(&id)
						if err != nil {
							var detail string
							_ = s.DB.QueryRowContext(ctx, "SELECT detail FROM "+store.LegacyTablePrefix+"engineering_items WHERE service=$1", name).Scan(&detail)
							t.Fatalf("engine did not admit private job: %v %s", err, detail)
						}
					} else {
						out := success(action, portalInput{"groupId": group, "jobName": name, "timeout": 120}, owner)
						children := out["data"].(map[string]any)["groupMembers"].([]any)
						id = portalText(children[0].(map[string]any), "jobId")
					}
					var actualActor, actualApp, actualAction, binding string
					err := s.DB.QueryRowContext(ctx, "SELECT actor,app_id,action,binding FROM "+store.LegacyTablePrefix+"appmodel_runtime_work WHERE job_id=$1", id).Scan(&actualActor, &actualApp, &actualAction, &binding)
					if err != nil || actualActor != actor.ID || actualApp != app || actualAction != action || !strings.HasPrefix(binding, "model-update-config:") {
						t.Fatalf("private job has wrong request identity: %v %s %s", err, actualAction, binding)
					}
					return id
				}
				step := func(job, typ string) string {
					t.Helper()
					var state string
					if err := s.DB.QueryRowContext(ctx, "SELECT payload->>'status' FROM "+store.LegacyTablePrefix+"deployment_doc WHERE family='dp_appmodel_task_t' AND payload->>'jobId'=$1 AND payload->>'taskType'=$2", job, typ).Scan(&state); err != nil {
						t.Fatal(err)
					}
					return state
				}
				reconcile := func(job, expected string) {
					t.Helper()
					for range 10 {
						exec("UPDATE "+store.LegacyTablePrefix+"deployment_doc SET payload=payload-'controlCheckedAt' WHERE family='dp_appmodel_job_t' AND id=$1", job)
						if err := s.ReconcileLegacyAppDeploy(ctx); err != nil {
							t.Fatal(err)
						}
						if step(job, "updateConfig") == expected {
							return
						}
					}
					t.Fatalf("updateConfig did not reach %s, got %s", expected, step(job, "updateConfig"))
				}
				first := submit(1)
				assertValue("original-fixture")
				grant(target)
				if target == "config" {
					post(config, portalInput{"configs": []portalInput{{"pid": pid, "value": "blocked-fixture"}}}, owner, 403)
				} else {
					post(action, portalInput{}, owner, 403)
				}
				reconcile(first, "fail")
				assertValue("original-fixture")
				if state := step(first, "startStep"); state != "create" {
					t.Fatalf("failure released successor: %q", state)
				}
				grant("")
				if isEngineering {
					for range 4 {
						if _, err := s.processEngineering(ctx); err != nil {
							t.Fatal(err)
						}
					}
				}
				second := submit(2)
				reconcile(second, "success")
				assertValue("updated-fixture")
				if step(first, "updateConfig") != "fail" || step(first, "startStep") != "create" || step(second, "startStep") != "success" {
					t.Fatal("restored authorization did not isolate old and new graph outcomes")
				}
			})
		}
	}
}
