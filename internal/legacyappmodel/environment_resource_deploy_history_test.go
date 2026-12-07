package legacyappmodel

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestHistoricalEnvironmentDeploymentUsesOriginalOrderGroup(t *testing.T) {
	const app, order, jobID = "fixture-app", "fixture-init-order", "fixture-app-job"
	type fixture struct {
		name, bodyApp, jobApp, group, owner, template, parent, jobStatus string
		independentGroup                                                 bool
		wantOrder, wantTask                                              string
	}
	for _, tc := range []fixture{
		{name: "original same order group success", bodyApp: app, jobApp: app, group: order, wantOrder: "success", wantTask: "success"},
		{name: "original same order group failure", bodyApp: app, jobApp: app, group: order, jobStatus: "fail", wantOrder: "fail", wantTask: "fail"},
		{name: "old ungrouped retained", bodyApp: app, jobApp: app, wantOrder: "success", wantTask: "success"},
		{name: "independent group", bodyApp: app, jobApp: app, group: "other-group"},
		{name: "same ID independent run", bodyApp: app, jobApp: app, group: order, independentGroup: true},
		{name: "same ID nested job", bodyApp: app, jobApp: app, group: order, parent: "parent"},
		{name: "foreign model app", bodyApp: "other-app", jobApp: "other-app", group: order},
		{name: "source app and claimed app conflict", bodyApp: "other-app", jobApp: app, group: order},
		{name: "different order", bodyApp: app, jobApp: app, group: order, owner: "other-order"},
		{name: "different template", bodyApp: app, jobApp: app, group: order, template: "other-template"},
		{name: "receipt still running", bodyApp: app, jobApp: app, group: order, jobStatus: "running"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := modelDB(t)
			put := func(family, id string, doc document) {
				t.Helper()
				raw, err := json.Marshal(doc)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec("INSERT INTO liveops_deployment_doc(family,id,payload) VALUES($1,$2,$3)", family, id, raw); err != nil {
					t.Fatal(err)
				}
			}
			put(resourceOrderFamily, order, document{"appId": app, "executor": environmentResourceExecutor, "historicalResourceOrder": true, "status": "running", "providerPhase": "requires-environment-deployment"})
			for _, row := range []struct{ id, kind, phase string }{
				{"fixture-init-step", "initEnv", "agent-confirmed"},
				{"fixture-master-step", "reportMaster", "master-confirmed"},
			} {
				put(resourceTaskFamily, row.id, document{"appId": app, "opsId": order, "executor": environmentResourceExecutor, "taskType": row.kind, "status": "success", "providerPhase": row.phase})
			}
			const template, deployID = "fixture-template", "fixture-init-deploy"
			put(resourceTaskFamily, deployID, document{"appId": app, "opsId": order, "executor": environmentResourceExecutor, "taskType": "deployApp", "status": "running", "execBody": document{
				"appid": tc.bodyApp, "appModuleId": template, "job_id": jobID,
			}})
			job := document{"jobId": jobID, "appId": tc.jobApp, "opsId": order, "amId": template, "status": "success"}
			for key, value := range map[string]string{"parentId": tc.parent, "groupId": tc.group, "opsId": tc.owner, "amId": tc.template, "status": tc.jobStatus} {
				if value != "" {
					job[key] = value
				}
			}
			put(modelJobFamily, jobID, job)
			if tc.independentGroup {
				put(modelGroupJobFamily, order, document{"appId": app, "jobName": "fixture-run", "groupMembers": []document{{"jobId": jobID}}})
			}
			wantOrder, wantTask := tc.wantOrder, tc.wantTask
			if wantOrder == "" {
				wantOrder, wantTask = "running", "running"
			}
			for range 2 {
				worker := service{db: db}
				if err := worker.refreshEnvironmentDeployments(t.Context(), app, order); err != nil {
					t.Fatal(err)
				}
				for _, row := range []struct{ family, id, want string }{
					{resourceOrderFamily, order, wantOrder},
					{resourceTaskFamily, deployID, wantTask},
				} {
					var actual string
					if err := db.QueryRow("SELECT payload->>'status' FROM liveops_deployment_doc WHERE family=$1 AND id=$2", row.family, row.id).Scan(&actual); err != nil {
						t.Fatal(err)
					}
					if !strings.EqualFold(actual, row.want) {
						t.Errorf("%s/%s state %q, want %q", row.family, row.id, actual, row.want)
					}
				}
			}
			var jobs int
			if err := db.QueryRow("SELECT count(*) FROM liveops_deployment_doc WHERE family=$1", modelJobFamily).Scan(&jobs); err != nil || jobs != 1 {
				t.Fatal("historical environment receipt generated a new job", jobs, err)
			}
		})
	}
}
