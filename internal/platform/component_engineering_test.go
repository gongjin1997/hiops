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

func TestComponentEngineeringOriginPostgres(t *testing.T) { testEngineeringComponent(t, false) }
func TestEKSEngineeringOriginPostgres(t *testing.T)       { testEngineeringComponent(t, true) }
func testEngineeringComponent(t *testing.T, withCluster bool) {
	for _, kind := range []string{"single", "batch"} {
		t.Run(kind, func(t *testing.T) {
			const app = "main"
			var creates, reads, clusterWrites, clusterReads atomic.Int32
			cluster := "test-cluster"
			if withCluster {
				cluster = "assigned-engineering-uid"
			}
			gateway := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("appid") != app || r.Header.Get("userid") == "" || r.Header.Get("Authorization") != "component-credential" {
					t.Error("incorrect engineering gateway identity")
				}
				attrs := portalInput{}
				switch r.Header.Get("appKey") {
				case "apply-cluster":
					var body portalInput
					if !withCluster || json.NewDecoder(r.Body).Decode(&body) != nil || mapField(mapField(mapField(body, "data"), "attributes"), "plan")["cluster_name"] != "engineering-cluster" || r.Header.Get("X-LiveOps-Request-ID") == "" {
						t.Error("invalid cluster create")
					}
					clusterWrites.Add(1)
					attrs["clusterId"] = cluster
				case "list-cluster":
					clusterReads.Add(1)
					list := []portalInput{}
					if clusterWrites.Load() > 0 {
						list = append(list, portalInput{"attributes": portalInput{"clusterName": "engineering-cluster", "clusterId": cluster, "status": "2"}})
					}
					_ = json.NewEncoder(w).Encode(portalInput{"data": list})
					return
				case "create":
					var body portalInput
					if json.NewDecoder(r.Body).Decode(&body) != nil || mapField(mapField(body, "data"), "attributes")["name"] != "engineering-component" || r.Header.Get("clusterId") != cluster {
						t.Error("incorrect engineering component")
					}
					creates.Add(1)
					attrs["jobId"] = "remote-engineering-component"
				case "read":
					if r.Header.Get("jobId") != "remote-engineering-component" {
						t.Error("foreign external job")
					}
					reads.Add(1)
					attrs["status"] = "4"
				default:
					t.Error("unregistered operation")
				}
				_ = json.NewEncoder(w).Encode(portalInput{"data": portalInput{"attributes": attrs}})
			}))
			defer gateway.Close()
			trust := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: gateway.Certificate().Raw})
			registered, err := legacyappmodel.NewComponentProvider(app, legacyappmodel.ComponentProviderConfig{LocalApp: app, Clusters: []legacyappmodel.ComponentClusterConfig{{ID: "test-cluster", Backend: "runtime", HICApp: "fixture-hic", CreateKey: "create", QueryKey: "read", ComponentRuntimeContext: legacyappmodel.ComponentRuntimeContext{Account: "acct", Enterprise: "org"}, ComponentKubeConfig: legacyappmodel.ComponentKubeConfig{Endpoint: gateway.URL, Authorization: "component-credential", CAPEM: string(trust)}}}})
			if err != nil {
				t.Fatal(err)
			}
			options := Options{Delivery: legacydelivery.Options{CredentialKey: strings.Repeat("e7", 32)}, ComponentProviders: map[string]*legacyappmodel.ComponentProvider{app: registered}}
			if withCluster {
				issued, err := legacyappmodel.NewEKSProvider(app, legacyappmodel.EKSProviderConfig{LocalApp: app, Sites: []legacyappmodel.EKSClusterSiteConfig{{ID: "cluster-create", ComponentTarget: "test-cluster", Match: map[string]string{"appid": "cloud-app", "accountid": "acct", "enterpriseid": "org", "benifitAppid": app}, Runtime: &legacyappmodel.EKSRuntimeConfig{Endpoint: gateway.URL, Authorization: "component-credential", CreateKey: "apply-cluster", QueryKey: "list-cluster", CAPEM: string(trust)}}}})
				if err != nil {
					t.Fatal(err)
				}
				options.EKSProviders = map[string]*legacyappmodel.EKSProvider{app: issued}
			}
			s, h := projectionServer(t, options)
			admin := loginProjectionUser(t, h, "admin")
			actor := grantProjectionUser(t, h, admin, app, "component-engineering-user", "operator")
			owner := loginProjectionUser(t, h, actor.Username)
			var saved portalInput
			steps := []portalInput{
				{"stepType": "createComponent", "stepName": "component", "name": "engineering-component", "clusterId": "${cluster}", "imageName": "${image}", "serviceStatus": "disable", "type": "deployment", "instances": 1}, {"stepType": "startStep", "stepName": "after component"},
			}
			if withCluster {
				steps = append([]portalInput{{"stepType": "createEKS", "stepName": "cluster", "outParam": "cluster"}}, steps...)
			}
			identityRequest(t, h, "POST", legacyappmodel.Prefix+"/save", portalInput{"amName": "engineering component", "amVersion": "1", "amType": "app", "share": "N", "steps": steps}, owner, 200, &saved)
			model := portalText(saved, "data")
			if !recSuccess(saved) || model == "" {
				t.Fatal("failed to save template", saved)
			}
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := s.DB.ExecContext(t.Context(), query, args...); err != nil {
					t.Fatal(err)
				}
			}
			const project, service = "component-eng", "component-service"
			exec("INSERT INTO legacy_deploy_project(id,name,version) VALUES($1,'fixture','1')", project)
			params := portalInput{"id": model, "appid": app, "serviceConfig": []portalInput{{"key": "cluster", "type": "string", "value": "test-cluster"}, {"key": "image", "type": "string", "value": "registry.test/app:v1"}}}
			if withCluster {
				values := []portalInput{{"key": "image", "type": "string", "value": "registry.test/app:v1"}, {"key": "cluster", "type": "string", "value": "prior-value"}}
				for _, key := range strings.Fields("appid enterpriseid accountid benifitprojectid category cluster_name cluster_desc cluster_type env_code region_code az_code security_area_code isSupportStorage buy_num flavor_name flavor biz_type_code rootVolumeType dataVolumeType network_type mode kubeProxyMode cpuManagerPolicy created_by") {
					value := "fixture"
					switch key {
					case "appid":
						value = "cloud-app"
					case "enterpriseid":
						value = "org"
					case "accountid":
						value = "acct"
					case "benifitprojectid":
						value = app
					case "cluster_name":
						value = "engineering-cluster"
					}
					values = append(values, portalInput{"key": key, "type": "string", "value": value})
				}
				params["serviceConfig"] = values
			}
			exec(`INSERT INTO legacy_deploy_service_log(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter)
  VALUES($1,$2,$3,$1,$1,$4,'appDeploy','M3',1,'suspend',$5)`, service, project, model, app, marshalEngineering(params))
			origin := engineeringAPI + "/start/deploy/" + kind
			route := origin + "?projectId=" + project + "&deployLevel=M3"
			var body any
			if kind == "single" {
				route += "&id=" + service
			} else {
				body = []string{service}
			}
			var reply portalInput
			identityRequest(t, h, "POST", route, body, owner, 200, &reply)
			if !recSuccess(reply) {
				t.Fatal("engineering start rejected", reply)
			}
			if worked, err := s.processEngineering(t.Context()); !worked || err != nil {
				t.Fatal("engineering worker did not admit component", err)
			}
			var job, originalActor, originalAction, phase string
			err = s.DB.QueryRowContext(t.Context(), `SELECT w.job_id,w.actor,w.action,i.state FROM liveops_engineering_items i JOIN liveops_appmodel_runtime_work w ON w.job_id=i.receipt->>'jobId' WHERE i.service=$1`, service).Scan(&job, &originalActor, &originalAction, &phase)
			if err != nil || phase != "watch" || originalActor != actor.ID || originalAction != origin || creates.Load() != 0 {
				t.Fatal("incorrect admission", phase, err)
			}
			for range 12 {
				exec(`UPDATE liveops_deployment_doc SET payload=payload-'controlCheckedAt'-'configCheckAfter' WHERE id=$1 OR payload->>'jobId'=$1`, job)
				if err = s.ReconcileLegacyAppDeploy(t.Context()); err != nil {
					t.Fatal(err)
				}
				exec("UPDATE liveops_engineering_items SET due=clock_timestamp() WHERE service=$1", service)
				if _, err = s.processEngineering(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err = s.DB.QueryRowContext(t.Context(), "SELECT state FROM liveops_engineering_items WHERE service=$1 AND receipt->>'jobId'=$2", service, job).Scan(&phase); err != nil {
					t.Fatal(err)
				}
				if phase == "success" {
					break
				}
			}
			if withCluster && (clusterWrites.Load() != 1 || clusterReads.Load() != 2) {
				t.Fatal("unexpected engineering cluster traffic", clusterWrites.Load(), clusterReads.Load())
			}
			if phase != "success" || creates.Load() != 1 || reads.Load() != 1 {
				t.Fatal("incorrect component receipt or engineering final state", phase, creates.Load(), reads.Load())
			}
		})
	}
}
