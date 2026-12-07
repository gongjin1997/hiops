package platform

import (
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"liveops/internal/legacyappmodel"
	"liveops/internal/legacydelivery"
)

func TestECSEngineeringOriginPostgres(t *testing.T) {
	for _, fixture := range []struct {
		name, route string
		missingSite bool
	}{
		{"single", "single", false},
		{"batch", "batch", false},
		{"another environment", "single", true},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			const (
				app          = "main"
				project      = "ecs-engineering-fixture"
				service      = "ecs-service-fixture"
				deploymentID = "fixture-remote-deployment"
				credential   = "target-fixture-auth"
				password     = "Synthetic!EngineeringFixture584"
			)
			var creates, reads atomic.Int32
			var actorID atomic.Value
			gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.TLS == nil || r.Method != http.MethodPost || r.URL.Path != "/iac" || r.URL.RawQuery != "" ||
					r.Header.Get("appid") != app || r.Header.Get("Authorization") != credential || r.Header.Get("userid") != actorID.Load() {
					t.Error("engineering request lost its scoped site or original actor")
				}
				switch r.Header.Get("appKey") {
				case "create-ecs":
					creates.Add(1)
					var body struct {
						Kind, APIVersion string
						Metadata         map[string]any
						Spec             struct {
							Components []struct {
								Name, Type string
								Properties map[string]any
							}
						}
					}
					if json.NewDecoder(r.Body).Decode(&body) != nil || body.Kind != "Application" || body.APIVersion != "v3" ||
						body.Metadata["name"] != "engineering-stack" || body.Metadata["region"] != "fixture-region" || body.Metadata["importexist"] != "false" ||
						len(body.Spec.Components) != 2 {
						t.Error("engineering create did not build the original ECS application")
					}
					for i, component := range body.Spec.Components {
						if i >= 2 || component.Name != []string{"fixture-host-000", "fixture-host-001"}[i] ||
							component.Type != "hcs.ec2" || component.Properties["adminPass"] != password ||
							component.Properties["availability_zone"] != "fixture-az" || component.Properties["vpcid"] != "fixture-vpc" {
							t.Error("engineering create carried the wrong ECS properties")
						}
					}
					_ = json.NewEncoder(w).Encode(portalInput{"data": portalInput{"id": deploymentID}})
				case "query-ecs":
					reads.Add(1)
					var body portalInput
					if json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 0 || r.Header.Get("id") != deploymentID {
						t.Error("engineering check did not query the accepted ECS receipt")
					}
					_ = json.NewEncoder(w).Encode(portalInput{
						"metadata": portalInput{"status": "SUCCESS"},
						"num":      portalInput{"totalNum": 2, "successNum": 2, "importNum": 0},
						"success": portalInput{
							"fixture-host-001": portalInput{"id": "server-fixture-01", "name": "fixture-host-001", "ip": portalInput{"fixture-network": []portalInput{{"addr": "10.42.31.41"}}}},
							"fixture-host-000": portalInput{"id": "server-fixture-00", "name": "fixture-host-000", "ip": portalInput{"fixture-network": []portalInput{{"addr": "10.42.31.40"}}}},
						},
					})
				default:
					t.Error("engineering sent an unregistered ECS operation")
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer gateway.Close()
			trust := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: gateway.Certificate().Raw})
			environment := app
			if fixture.missingSite {
				environment = "second-environment"
			}
			provider, err := legacyappmodel.NewECSProvider(environment, legacyappmodel.ECSProviderConfig{LocalApp: app, Sites: []legacyappmodel.ECSSiteConfig{{
				ID: "fixture-site", Endpoint: gateway.URL + "/iac", CAPEM: string(trust), Authorization: credential,
				CreateKey: "create-ecs", QueryKey: "query-ecs", Account: "fixture-account", Enterprise: "fixture-enterprise", Benefit: "fixture-benefit",
				Region: "fixture-region", AZ: "fixture-az", VPC: "fixture-vpc", Subnet: "fixture-subnet", Images: []string{"fixture-image"},
				Flavors: []string{"fixture-flavor"}, RootVolumes: map[string]legacyappmodel.ECSVolumeLimit{"SSD": {MinGB: 10, MaxGB: 100}},
			}}})
			if err != nil {
				t.Fatal(err)
			}
			s, h := projectionServer(t, Options{
				ECSProviders: map[string]*legacyappmodel.ECSProvider{environment: provider},
				Delivery:     legacydelivery.Options{CredentialKey: strings.Repeat("a3", 32)},
			})
			admin := loginProjectionUser(t, h, "admin")
			viewer := grantProjectionUser(t, h, admin, app, "ecs-engineering-reader", "viewer")
			reader := loginProjectionUser(t, h, viewer.Username)
			operator := grantProjectionUser(t, h, admin, app, "ecs-engineering-operator", "operator")
			owner := loginProjectionUser(t, h, operator.Username)
			actorID.Store(operator.ID)
			var saved portalInput
			model := portalInput{"amName": "Engineering ECS", "amVersion": "1", "amType": "app", "share": "N", "steps": []portalInput{
				{"stepType": "createEcs", "stepName": "Create ECS", "sourceName": "engineering-stack", "name": "fixture-host-",
					"region": "fixture-region", "availability_zone": "fixture-az", "imageRef": "fixture-image", "flavorRef": "fixture-flavor",
					"vpcid": "fixture-vpc", "subnetId": "fixture-subnet", "volumetype": "SSD", "volumeSize": 40,
					"count": 2, "adminPass": password, "outParam": "hosts", "timeOut": 120},
				{"stepType": "startStep", "stepName": "after verified ECS nodes"},
			}}
			identityRequest(t, h, "POST", legacyappmodel.Prefix+"/save", model, owner, http.StatusOK, &saved)
			modelID := portalText(saved, "data")
			if !recSuccess(saved) || modelID == "" {
				t.Fatalf("engineering ECS model save rejected, code %v, message %v", saved["code"], saved["message"])
			}
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := s.DB.ExecContext(t.Context(), query, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec("INSERT INTO legacy_deploy_project(id,name,version) VALUES($1,'fixture','1')", project)
			exec(`INSERT INTO legacy_deploy_service_log(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter)
VALUES($1,$2,$3,$1,$1,$4,'appDeploy','M3',1,'suspend',$5)`, service, project, modelID, app,
				marshalEngineering(portalInput{"id": modelID, "appid": app, "serviceConfig": []portalInput{}}))
			origin := engineeringAPI + "/start/deploy/" + fixture.route
			route := origin + "?projectId=" + project + "&deployLevel=M3"
			var body any
			if fixture.route == "single" {
				route += "&id=" + service
			} else {
				body = []string{service}
			}
			identityRequest(t, h, "POST", route, body, reader, http.StatusForbidden, nil)
			var queued int
			if err := s.DB.QueryRowContext(t.Context(), "SELECT count(*) FROM liveops_engineering_items WHERE service=$1", service).Scan(&queued); err != nil || queued != 0 {
				t.Fatal("a system viewer changed engineering state")
			}
			var reply portalInput
			identityRequest(t, h, "POST", route, body, owner, http.StatusOK, &reply)
			if !recSuccess(reply) {
				t.Fatalf("engineering start did not queue, code %v, message %v", reply["code"], reply["message"])
			}
			if worked, err := s.processEngineering(t.Context()); !worked || err != nil {
				t.Fatal("engineering worker did not consume the queued request", err)
			}
			if fixture.missingSite {
				var admitted bool
				err = s.DB.QueryRowContext(t.Context(), `SELECT EXISTS(SELECT 1 FROM liveops_engineering_items i JOIN liveops_appmodel_runtime_work w ON w.job_id=i.receipt->>'jobId' WHERE i.service=$1)`, service).Scan(&admitted)
				if err != nil || admitted || creates.Load()+reads.Load() != 0 {
					t.Fatal("engineering used an ECS site registered for a different environment", err)
				}
				return
			}
			var job, actor, action, phase string
			err = s.DB.QueryRowContext(t.Context(), `SELECT w.job_id,w.actor,w.action,i.state FROM liveops_engineering_items i
 JOIN liveops_appmodel_runtime_work w ON w.job_id=i.receipt->>'jobId' WHERE i.service=$1`, service).Scan(&job, &actor, &action, &phase)
			if err != nil || actor != operator.ID || action != origin || phase != "watch" || creates.Load() != 0 {
				t.Fatal("admission did not persist the original actor and action before dispatch", phase, err)
			}
			for range 12 {
				exec(`UPDATE liveops_deployment_doc SET payload=payload-'controlCheckedAt'-'configCheckAfter' WHERE id=$1 OR payload->>'jobId'=$1`, job)
				if err := s.ReconcileLegacyAppDeploy(t.Context()); err != nil {
					t.Fatal(err)
				}
				if reads.Load() != 0 {
					break
				}
			}
			if creates.Load() != 1 || reads.Load() == 0 {
				t.Fatalf("engineering did not dispatch and check the registered ECS request, writes=%d reads=%d", creates.Load(), reads.Load())
			}
			var state, receiptID, providerStatus string
			err = s.DB.QueryRowContext(t.Context(), `SELECT state, remote_id, provider_status FROM liveops_appmodel_csb_stack_receipt WHERE job_id=$1`, job).Scan(&state, &receiptID, &providerStatus)
			if err != nil || state != "accepted" || receiptID != deploymentID || providerStatus != "SUCCESS" {
				t.Fatal("engineering completed before nodes independently verified the cloud results", state, err)
			}
			var exposed bool
			err = s.DB.QueryRowContext(t.Context(), `SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc
 WHERE (id=$1 OR id=$2 OR payload->>'jobId'=$1) AND strpos(payload::text,$3)>0)`, job, modelID, password).Scan(&exposed)
			if err != nil || exposed {
				t.Fatal("engineering exposed the ECS opening password in a model or task", err)
			}
		})
	}
}
