package platform

import (
	"bytes"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"liveops/internal/legacyappmodel"
	"liveops/internal/legacydelivery"
)

func TestECREngineeringOriginPostgres(t *testing.T) {
	for _, input := range []struct {
		name, kind                                           string
		group, directGroup, revoked, foreignApp, missingSite bool
	}{
		{name: "single", kind: "single"},
		{name: "batch", kind: "batch"},
		{name: "engineering-running-group", kind: "single", group: true},
		{name: "direct-running-group", group: true, directGroup: true},
		{name: "origin-revoked", kind: "single", revoked: true},
		{name: "cross-application", kind: "single", foreignApp: true},
		{name: "without-site", kind: "batch", missingSite: true},
	} {
		t.Run(input.name, func(t *testing.T) {
			ctx := t.Context()
			const env, app, remoteID = "main", "main", "fixture-engineer-repo"
			const cloudProject, cloudAccount, region, partition = "fixture-project", "fixture-account", "fixture-region", "fixture-partition"
			const operationKey = "Bearer synthetic-engineering-runtime"
			var creates, queries atomic.Int32
			actorID := make(chan string, 1)
			runtime := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				actor := <-actorID
				actorID <- actor
				if r.Method != http.MethodPost || r.URL.RequestURI() != "/runtime" || r.Header.Get("Authorization") != operationKey ||
					r.Header.Get("appid") != app || r.Header.Get("userid") != actor ||
					r.Header.Get("project_id") != cloudProject || r.Header.Get("account_id") != cloudAccount {
					t.Error("Runtime received an incorrect engineering identity")
				}
				switch r.Header.Get("appKey") {
				case "create-repository":
					creates.Add(1)
					attempt, err := hex.DecodeString(r.Header.Get("X-LiveOps-Request-ID"))
					var payload portalInput
					decode := json.NewDecoder(r.Body).Decode(&payload)
					data := mapField(payload, "data")
					attrs := mapField(data, "attributes")
					if err != nil || len(attempt) != 16 || decode != nil || r.Header.Get("repo_id") != "" ||
						len(attrs) != 6 || data["type"] != "repo" || attrs["repoName"] != "fixture-repository" ||
						attrs["hedsRegionCode"] != region || attrs["hedsPartitionCode"] != partition || attrs["readonly"] != true {
						t.Error("Runtime create was not linked to exactly the resolved model and durable attempt")
					}
					_, _ = io.WriteString(w, `{"data":{"attributes":{"repoId":"`+remoteID+`"}}}`)
				case "query-repository":
					queries.Add(1)
					body, err := io.ReadAll(r.Body)
					if err != nil || string(body) != "{}" || r.Header.Get("repo_id") != remoteID || r.Header.Get("X-LiveOps-Request-ID") != "" {
						t.Error("Runtime query did not use the accepted repository number")
					}
					_, _ = io.WriteString(w, `{"data":{"attributes":{"status":"ready"}}}`)
				default:
					t.Error("unregistered Runtime operation")
				}
			}))
			defer runtime.Close()
			options := Options{Delivery: legacydelivery.Options{CredentialKey: strings.Repeat("e7", 32)}}
			if !input.missingSite {
				pool := x509.NewCertPool()
				pool.AddCert(runtime.Certificate())
				site, err := legacyappmodel.NewECRProvider(env, legacyappmodel.ECRProviderConfig{
					LocalApp: app, Endpoint: runtime.URL + "/runtime", CreateKey: "create-repository", QueryKey: "query-repository",
					Authorization: operationKey, ProjectID: cloudProject, AccountID: cloudAccount, Region: region, Partition: partition,
				}, pool)
				if err != nil {
					t.Fatal(err)
				}
				options.ECRProviders = map[string]*legacyappmodel.ECRProvider{env: site}
			}
			s, h := projectionServer(t, options)
			admin := loginProjectionUser(t, h, "admin")
			actor := grantProjectionUser(t, h, admin, env, "engineering-ecr-operator", "operator")
			actorID <- actor.ID
			owner := loginProjectionUser(t, h, actor.Username)
			post := func(path string, payload any, cookie *http.Cookie, status int) portalInput {
				t.Helper()
				var response portalInput
				body, err := json.Marshal(payload)
				if err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body)).WithContext(ctx)
				req.Header.Set("Content-Type", "application/json")
				req.AddCookie(cookie)
				out := httptest.NewRecorder()
				h.ServeHTTP(out, req)
				if out.Code != status || json.Unmarshal(out.Body.Bytes(), &response) != nil {
					t.Fatalf("%s: HTTP %d, want HTTP %d: %s", path, out.Code, status, out.Body)
				}
				return response
			}
			success := func(path string, payload any) portalInput {
				t.Helper()
				reply := post(path, payload, owner, http.StatusOK)
				if !recSuccess(reply) {
					t.Fatalf("%s rejected fixture: %v", path, reply)
				}
				return reply
			}
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := s.DB.ExecContext(ctx, query, args...); err != nil {
					t.Fatal(err)
				}
			}
			admissionRoute := engineeringAPI + "/start/deploy/" + input.kind
			if input.directGroup {
				admissionRoute = legacyappmodel.GroupPrefix + "/deploy"
			}
			var revokeOrigin func()
			if input.revoked {
				policy := func(path string, req portalInput) portalInput {
					t.Helper()
					reply := post(testSystemEnvironments+"/"+env+"/policies/"+path, req, admin, http.StatusOK)
					if reply["status"] != "0000" {
						t.Fatalf("system management %s: %v", path, reply)
					}
					return reply
				}
				role := policy("rolesmanager", portalInput{"roleCode": "ecr.fixture", "roleName": "Fixture ECR"})["id"]
				permission := policy("permmanager", portalInput{"permCode": "ecr.fixture.engineering", "permName": "Fixture engineering"})["id"]
				policy("authManager/add", portalInput{"uriPattern": admissionRoute, "method": "POST", "permId": permission})
				policy("rolepermmanager/updatePermListForRole", portalInput{"id": role, "rolePermList": []portalInput{{"permId": permission}}})
				policy("userrolemanager", portalInput{"roleId": role, "userId": actor.ID})
				revokeOrigin = func() {
					policy("rolepermmanager/updatePermListForRole", portalInput{"id": role, "rolePermList": []portalInput{}})
					post(admissionRoute, portalInput{}, owner, http.StatusForbidden)
				}
			}

			model := portalText(success(legacyappmodel.Prefix+"/save", portalInput{
				"amName": "Engineering ECR fixture", "amVersion": "1", "amType": "app", "share": "N",
				"steps": []portalInput{{"stepType": "createECR", "stepName": "Create repository", "projectId": cloudProject, "accountId": cloudAccount,
					"repoName": "fixture-repository", "hedsRegionCode": region, "hedsPartitionCode": partition,
					"readonly": true, "repoType": "private", "repoDesc": "fixture", "outParam": "repo", "timeOut": 120},
					{"stepType": "startStep", "stepName": "Successor"}},
			}), "data")
			template := model
			if input.group {
				if template = portalText(success(legacyappmodel.GroupPrefix+"/save", portalInput{"groupName": "Engineering ECR group", "groupVersion": "1",
					"serviceName": "fixture", "microService": "fixture", "amMembers": []portalInput{{"amId": model, "aliaName": "fixture"}}}), "data"); template == "" {
					rows, _ := success(legacyappmodel.GroupPrefix+"/query", portalInput{"groupName": "Engineering ECR group"})["data"].([]any)
					if len(rows) != 1 {
						t.Fatalf("group fixture missing: %+v", rows)
					}
					template = portalText(rows[0].(map[string]any), "id")
				}
			}
			if template == "" {
				t.Fatal("saved fixture was not identified")
			}

			const service = "engineering-ecr-service"
			var job, groupID, itemState string
			if input.directGroup {
				data := mapField(success(admissionRoute, portalInput{"groupId": template, "jobName": "ECR group run", "timeout": 120}), "data")
				groupID = portalText(data, "id")
				children, _ := data["groupMembers"].([]any)
				if len(children) != 1 {
					t.Fatalf("group has no admitted child: %v", data)
				}
				job = portalText(children[0].(map[string]any), "jobId")
			} else {
				const project = "engineering-ecr-fixture"
				params := portalInput{"id": template, "appid": app, "serviceConfig": []portalInput{}}
				if input.foreignApp {
					params["appid"] = "different-application"
				}
				if input.group {
					params["templateType"] = "groupModel"
				}
				exec("INSERT INTO legacy_deploy_project(id,name,version) VALUES($1,'Fixture','1')", project)
				exec(`INSERT INTO legacy_deploy_service_log(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter)
 VALUES($1,$2,$3,$1,$1,$4,'appDeploy','M3',1,'suspend',$5)`, service, project, template, app, marshalEngineering(params))
				route := admissionRoute + "?projectId=" + project + "&deployLevel=M3"
				var body any
				if input.kind == "single" {
					route += "&id=" + service
				} else {
					body = []string{service}
				}
				accepted := post(route, body, owner, http.StatusOK)
				if !input.foreignApp && !recSuccess(accepted) {
					t.Fatalf("engineering admission returned %v", accepted)
				}
				if recSuccess(accepted) {
					if worked, err := s.processEngineering(ctx); !worked || err != nil {
						t.Fatalf("engineering input did not reach its real worker: processed=%t err=%v", worked, err)
					}
					var detail string
					err := s.DB.QueryRowContext(ctx, `SELECT state,coalesce(receipt->>'jobId',''),coalesce(receipt->>'id',''),detail
 FROM liveops_engineering_items WHERE service=$1`, service).Scan(&itemState, &job, &groupID, &detail)
					if err != nil {
						t.Fatal(err)
					}
					if input.foreignApp || input.missingSite {
						if itemState != "fail" || job != "" || groupID != "" {
							t.Fatalf("ineligible engineering item was admitted: %s %s %s (%s)", itemState, job, groupID, detail)
						}
					} else if itemState != "watch" || job == "" && groupID == "" {
						t.Fatalf("engineering worker did not admit graph: %s %s %s (%s)", itemState, job, groupID, detail)
					}
				}
				if groupID != "" {
					if err := s.DB.QueryRowContext(ctx, `SELECT payload#>>'{groupMembers,0,jobId}' FROM liveops_deployment_doc
 WHERE family='dp_appmodelgroupjob_t' AND id=$1`, groupID).Scan(&job); err != nil {
						t.Fatal(err)
					}
				}
			}

			countReceipts := func() int {
				t.Helper()
				var n int
				if err := s.DB.QueryRowContext(ctx, "SELECT count(*) FROM liveops_appmodel_csb_stack_receipt").Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			if creates.Load() != 0 || queries.Load() != 0 || countReceipts() != 0 {
				t.Fatal("engineering admission started a remote operation")
			}
			if input.foreignApp || input.missingSite {
				var n int
				if err := s.DB.QueryRowContext(ctx, "SELECT count(*) FROM liveops_appmodel_runtime_work").Scan(&n); err != nil || n != 0 {
					t.Fatalf("ineligible engineering item left private work: count=%d err=%v", n, err)
				}
				return
			}
			var storedActor, storedAction, storedApp, binding string
			err := s.DB.QueryRowContext(ctx, "SELECT actor,action,app_id,binding FROM liveops_appmodel_runtime_work WHERE job_id=$1", job).
				Scan(&storedActor, &storedAction, &storedApp, &binding)
			if err != nil || storedActor != actor.ID || storedAction != admissionRoute || storedApp != app || !strings.HasPrefix(binding, "ecr-repository:") {
				t.Fatalf("model graph lost its original engineering identity: %s %s %s %s %v", job, storedAction, storedApp, binding, err)
			}

			expected := "success"
			if revokeOrigin != nil {
				revokeOrigin()
				expected = "fail"
			}
			var state string
			for range 14 {
				exec(`UPDATE liveops_deployment_doc SET payload=payload-'controlCheckedAt'-'configCheckAfter'
 WHERE id IN ($1,$2) OR (family='dp_appmodel_task_t' AND payload->>'jobId'=$1)`, job, groupID)
				if err := s.ReconcileLegacyAppDeploy(ctx); err != nil {
					t.Fatal(err)
				}
				if err := s.DB.QueryRowContext(ctx, "SELECT payload->>'status' FROM liveops_deployment_doc WHERE family='dp_appmodel_job_t' AND id=$1", job).Scan(&state); err != nil {
					t.Fatal(err)
				}
				if state == expected {
					break
				}
			}
			if state != expected {
				t.Fatalf("model graph=%s, want %s (remote writes/reads=%d/%d)", state, expected, creates.Load(), queries.Load())
			}
			if !input.directGroup {
				for range 5 {
					exec("UPDATE liveops_engineering_items SET due=clock_timestamp() WHERE service=$1", service)
					if _, err := s.processEngineering(ctx); err != nil {
						t.Fatal(err)
					}
					var finalJob, finalGroup, runState, logState string
					err = s.DB.QueryRowContext(ctx, `SELECT i.state,r.state,l.status,coalesce(i.receipt->>'jobId',''),coalesce(i.receipt->>'id','')
 FROM liveops_engineering_items i JOIN liveops_engineering_runs r ON i.run_id=r.id JOIN legacy_deploy_service_log l ON l.id=i.service WHERE i.service=$1`, service).
						Scan(&itemState, &runState, &logState, &finalJob, &finalGroup)
					if err != nil || groupID != "" && finalGroup != groupID || groupID == "" && finalJob != job {
						t.Fatalf("engineering lost the original graph receipt: %s %s %v", finalJob, finalGroup, err)
					}
					if itemState == expected && runState == expected && logState == expected {
						break
					}
				}
				if itemState != expected {
					t.Fatalf("engineering item remained %s after model %s", itemState, expected)
				}
			}
			if expected == "fail" {
				if creates.Load() != 0 || queries.Load() != 0 || countReceipts() != 0 {
					t.Fatal("revoked origin produced a remote operation or private receipt")
				}
				return
			}
			var receiptID, providerStatus, taskState string
			err = s.DB.QueryRowContext(ctx, `SELECT c.remote_id,c.provider_status,d.payload->>'status'
 FROM liveops_appmodel_csb_stack_receipt c JOIN liveops_deployment_doc d ON d.id=c.task_id AND d.family='dp_appmodel_task_t'
 WHERE c.job_id=$1 AND c.app_id=$2 AND c.state='success' AND d.payload->>'taskType'='createECR'`, job, app).
				Scan(&receiptID, &providerStatus, &taskState)
			if err != nil || countReceipts() != 1 || receiptID != remoteID || providerStatus != "ready" || taskState != "success" ||
				creates.Load() != 1 || queries.Load() != 1 {
				t.Fatalf("terminal engineering result was not bound to one true create and query: %s %s %s (%d/%d) %v",
					receiptID, providerStatus, taskState, creates.Load(), queries.Load(), err)
			}
		})
	}
}
