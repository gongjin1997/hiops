package legacyappmodel

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCSBDeploymentHistoryOriginalWrapper(t *testing.T) {
	cases := []struct {
		name     string
		raw      map[string]any
		wanted   string
		conflict bool
	}{
		{"accepted", map[string]any{"data": `{"code":"200","jobId":"job","private":"drop"}`}, "job", false},
		{"unaccepted", map[string]any{"data": `{"code":"201","jobId":"job"}`}, "", false},
		{"top-level", map[string]any{"jobId": "job"}, "job", false},
		{"hybrid", map[string]any{"data": `{"code":"200","jobId":"job"}`, "jobId": "other"}, "", true},
		{"competing aliases", map[string]any{"data": `{"code":"200","jobId":"job","job_id":"other"}`}, "", true},
		{"duplicate key", map[string]any{"data": `{"code":"200","jobId":"job","jobId":"other"}`}, "", false},
		{"numerical ID", map[string]any{"data": `{"code":"200","jobId":123}`}, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			job, err := wrappedCSBDeploymentJobID(tc.raw)
			if job != tc.wanted || (err != nil) != tc.conflict {
				t.Fatalf("job=%q err=%v", job, err)
			}
		})
	}
}

func TestCSBDeploymentHistoryArchive(t *testing.T) {
	db := modelDB(t)
	ctx := t.Context()
	scope := AppDeployESImportScope{App: "local", SourceApps: []string{"source", "foreign"}}
	hit := func(family, id string, source document) string {
		t.Helper()
		raw, err := json.Marshal(document{"_index": family, "_id": id, "_source": source})
		if err != nil {
			t.Fatal(err)
		}
		return string(raw) + "\n"
	}
	put := func(input string) (AppDeployESImportResult, error) {
		return ImportAppDeployES(ctx, db, scope, strings.NewReader(input))
	}
	order := hit(resourceOrderFamily, "order", document{"appId": "source", "createBy": "actor", "status": "success", "deployAppId": "model", "deployConfId": "label"})
	compute := hit(resourceTaskFamily, "compute", document{"opsId": "order", "taskType": "createEC2", "status": "success",
		"execResult": document{"data": `{"success":true,"result":"supplier-order"}`}})
	stepFields := document{"opsId": "order", "taskType": "deployApp", "status": "fail", "createBy": "actor",
		"execBody": document{"pasStr": "synthetic-private-input"}}
	step := hit(resourceTaskFamily, "deploy", stepFields)
	requirePut := func(input string, imported, existing int) {
		t.Helper()
		result, err := put(input)
		if err != nil || result.Imported != imported || result.Existing != existing {
			t.Fatalf("import=%+v err=%v", result, err)
		}
	}
	mustObserve := func(t *testing.T, status string) {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		parent, err := findDocument(ctx, tx, resourceOrderFamily, "order", "id", scope.App, false)
		if err != nil {
			t.Fatal(err)
		}
		step, err := findDocument(ctx, tx, resourceTaskFamily, "deploy", "taskId", scope.App, false)
		if err != nil {
			t.Fatal(err)
		}
		job, err := historicalCSBDeploymentJob(ctx, tx, scope.App, parent, step)
		if err != nil || job.string("status") != status {
			t.Fatalf("wanted=%q got=%+v err=%v", status, job, err)
		}
		raw, err := json.Marshal(withoutCSBDeploymentImportReference(step))
		if err != nil || strings.Contains(string(raw), "synthetic-private") || strings.Contains(string(raw), historicalCSBDeployCandidate) {
			t.Fatalf("candidate leaked in output: %s, %v", raw, err)
		}
	}
	requirePut(step+compute+order, 3, 0)
	var previous string
	if err := db.QueryRowContext(ctx, `SELECT payload->>'esImportDigest' FROM liveops_deployment_doc WHERE family=$1 AND id='deploy'`, resourceTaskFamily).Scan(&previous); err != nil {
		t.Fatal(err)
	}
	stepFields["execResult"] = document{"data": `{"code":"200","jobId":"job","private":"synthetic-private-reply"}`}
	exact := hit(resourceTaskFamily, "deploy", stepFields)
	// An older projection includes an empty execResult object if the original
	// step has a wrapped result. Reconstruct that exact earlier projection.
	if _, err := db.ExecContext(ctx, `DELETE FROM liveops_deployment_doc WHERE family=$1 AND id='deploy'`, resourceTaskFamily); err != nil {
		t.Fatal(err)
	}
	stepFields["execResult"] = document{"data": `{"code":"201"}`}
	requirePut(hit(resourceTaskFamily, "deploy", stepFields), 1, 0)
	if err := db.QueryRowContext(ctx, `SELECT payload->>'esImportDigest' FROM liveops_deployment_doc WHERE family=$1 AND id='deploy'`, resourceTaskFamily).Scan(&previous); err != nil {
		t.Fatal(err)
	}
	requirePut(exact, 0, 1)
	mustObserve(t, "")
	requirePut(exact, 0, 1)
	var after string
	if err := db.QueryRowContext(ctx, `SELECT payload->>'esImportDigest' FROM liveops_deployment_doc WHERE family=$1 AND id='deploy'`, resourceTaskFamily).Scan(&after); err != nil || after != previous {
		t.Fatalf("projection digest drifted %v", err)
	}
	jobFields := document{"appId": "source", "createBy": "actor", "jobName": "OpenService_system", "pluginType": "saltstack",
		"amId": "model", "regions": "label", "status": "success"}
	requirePut(hit(modelJobFamily, "job", jobFields), 1, 0)
	mustObserve(t, "success")
	const clearStep = "DELETE FROM liveops_deployment_doc WHERE family=$1 AND id='deploy'"
	if _, err := db.ExecContext(ctx, clearStep, resourceTaskFamily); err != nil {
		t.Fatal(err)
	}
	stepFields["execResult"] = document{"code": "200", "jobId": "job"}
	topLevel := hit(resourceTaskFamily, "deploy", stepFields)
	requirePut(topLevel, 1, 0)
	requirePut(topLevel, 0, 1)
	mustObserve(t, "success")
	stepFields["execResult"] = document{"jobId": "different-job", "data": `{"code":"200","jobId":"job"}`}
	if _, err := put(hit(resourceTaskFamily, "deploy", stepFields)); err == nil {
		t.Fatal("mixed legacy result forms did not reject the contradictory job")
	}
	mustObserve(t, "success")
	for _, mutation := range []struct{ key, value string }{
		{"appId", "other-local"}, {"esImportSourceApp", "foreign"}, {"createBy", "other"}, {"amId", "other"},
		{"regions", "other"}, {"jobName", "other"}, {"pluginType", "other"}, {"opsId", "order"}, {"parentId", "other"},
		{"groupId", "other"}, {"environmentId", "other"}, {"jobId", "other"},
	} {
		t.Run(mutation.key, func(t *testing.T) {
			if _, err := db.ExecContext(ctx, `UPDATE liveops_deployment_doc SET payload=payload||jsonb_build_object($2::text,$3::text) WHERE family=$1 AND id='job'`,
				modelJobFamily, mutation.key, mutation.value); err != nil {
				t.Fatal(err)
			}
			mustObserve(t, "")
			if val, ok := jobFields[mutation.key]; ok || mutation.key == "esImportSourceApp" || mutation.key == "jobId" {
				switch mutation.key {
				case "appId":
					val = "local"
				case "esImportSourceApp":
					val = "source"
				case "jobId":
					val = "job"
				}
				if _, err := db.ExecContext(ctx, `UPDATE liveops_deployment_doc SET payload=payload||jsonb_build_object($2::text,$3::text) WHERE family=$1 AND id='job'`,
					modelJobFamily, mutation.key, val); err != nil {
					t.Fatal(err)
				}
			} else if _, err := db.ExecContext(ctx, `UPDATE liveops_deployment_doc SET payload=payload-$2::text WHERE family=$1 AND id='job'`, modelJobFamily, mutation.key); err != nil {
				t.Fatal(err)
			}
		})
	}
	mustObserve(t, "success")
	stepFields["execResult"] = document{"data": `{"code":"200","jobId":"other"}`}
	if _, err := put(hit(resourceTaskFamily, "deploy", stepFields)); err == nil {
		t.Fatal("contradictory second receipt accepted")
	}
	mustObserve(t, "success")
	stepFields["execResult"] = document{"data": `{"code":"200","jobId":"job"}`}
	otherOrder := hit(resourceOrderFamily, "second", document{"appId": "source", "createBy": "actor", "status": "success", "deployAppId": "model", "deployConfId": "label"})
	stepFields["opsId"] = "second"
	requirePut(hit(resourceTaskFamily, "second-deploy", stepFields)+otherOrder, 2, 0)
	mustObserve(t, "")
}
