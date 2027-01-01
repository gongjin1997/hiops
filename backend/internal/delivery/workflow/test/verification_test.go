package workflow_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/workflow"
	"hiops/internal/execution"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

func seedCheckVersion(t testing.TB, h *sampleproduct.ClusterHarness) {
	t.Helper()
	planExec(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256,status)
 VALUES ('checks','sample','1.0',repeat('1',64),'ready'), ('no-checks','sample','1.1',repeat('2',64),'ready');
 INSERT INTO delivery_version_services(id,version_id,service_name,checks)
 VALUES ('web','checks','web','[{"name":"存活","kind":"process","execution":"node","target":"web","timeoutSeconds":10}]'),
 ('worker','checks','worker','[]'), ('unchecked','no-checks','web','[]')`)
}

func prepareVerification(t *testing.T, h *sampleproduct.ClusterHarness, name string, configured bool) (string, string) {
	t.Helper()
	id, path := readyAcceptance(t, h, name)
	planExec(t, h.DB, `UPDATE delivery_v2_projects SET status='planned',current_step='execute' WHERE id=$1`, id)
	planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET check_status='pending',target_key='host:'||id,
 to_version_id=CASE WHEN $2 THEN 'checks' ELSE 'no-checks' END,to_version=CASE WHEN $2 THEN '1.0' ELSE '1.1' END WHERE project_id=$1`, id, configured)
	return id, path + "/actions/verify"
}

func TestDeliveryVerifyEligibilityPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedCheckVersion(t, h)
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"draft", false}, {"no-digest", false}, {"no-items", false}, {"unfinished", false},
		{"skipped", false}, {"waived", true}, {"planned-skip", false}, {"check-only", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, path := prepareVerification(t, h, tc.name, false)
			switch tc.name {
			case "draft":
				planExec(t, h.DB, "UPDATE delivery_v2_projects SET status='draft' WHERE id=$1", id)
			case "no-digest":
				planExec(t, h.DB, "UPDATE delivery_v2_projects SET plan_digest='' WHERE id=$1", id)
			case "no-items":
				planExec(t, h.DB, "DELETE FROM delivery_v2_plan_items WHERE project_id=$1", id)
			case "unfinished":
				planExec(t, h.DB, "UPDATE delivery_v2_plan_items SET action='install',execution_status='pending' WHERE project_id=$1", id)
			case "skipped", "waived", "planned-skip":
				planExec(t, h.DB, "UPDATE delivery_v2_projects SET scenario='deploy',current_step='verify' WHERE id=$1", id)
				planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET execution_status='skipped',
 action=CASE WHEN $2 THEN 'skip' ELSE 'install' END, waived=$3 WHERE project_id=$1`, id, tc.name == "planned-skip", tc.name == "waived")
			}
			var p workflow.Project
			h.API("GET", strings.TrimSuffix(path, "/actions/verify"), nil, 200, &p)
			if (tc.name == "unfinished" || tc.name == "no-items") && slices.Contains(p.AllowedActions, "start") {
				t.Errorf("invalid check-only plan can start: %v", p.AllowedActions)
			}
			if slices.Contains(p.AllowedActions, "verify") != tc.want {
				t.Errorf("actions=%v want verify=%t", p.AllowedActions, tc.want)
			}
			before := planState(t, h)
			resp := h.DoRaw("POST", path, map[string]any{}, nil)
			resp.Body.Close()
			if tc.want {
				if resp.StatusCode != 200 {
					t.Errorf("verify status=%d", resp.StatusCode)
				}
				if tc.name == "waived" {
					h.API("GET", strings.TrimSuffix(path, "/actions/verify"), nil, 200, &p)
					if len(p.PlanItems) != 1 || !p.PlanItems[0].Waived || !p.Summary.CanAccept {
						t.Error("verification discarded a deployment waiver")
					}
				}
			} else if resp.StatusCode != 409 || before != planState(t, h) {
				t.Errorf("verify status=%d changed=%t", resp.StatusCode, before != planState(t, h))
			}
		})
	}
}

func TestDeliveryVerifyAtomicPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedCheckVersion(t, h)
	for _, configured := range []bool{false, true} {
		for _, tc := range []struct{ op, table string }{
			{"UPDATE", "delivery_v2_projects"},
			{"UPDATE", "delivery_v2_plan_items"},
			{"INSERT", "delivery_v2_events"},
			{"INSERT", "audit_env_events"},
		} {
			name := fmt.Sprintf("configured-%t/%s", configured, tc.table)
			t.Run(name, func(t *testing.T) {
				_, path := prepareVerification(t, h, name, configured)
				before := planState(t, h)
				defer testkit.SkipWrite(t, h.DB, tc.op, tc.table)()
				resp := h.DoRaw(http.MethodPost, path, map[string]any{}, nil)
				defer resp.Body.Close()
				if resp.StatusCode != 500 || planState(t, h) != before {
					t.Fatalf("verify status=%d unchanged=%v", resp.StatusCode, planState(t, h) == before)
				}
			})
		}
	}
}

func TestDeliveryVerifySnapshotBindingPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedCheckVersion(t, h)
	for _, binding := range []string{"frozen", "verify", "step"} {
		t.Run(binding, func(t *testing.T) {
			id, path := prepareVerification(t, h, binding, false)
			switch binding {
			case "frozen":
				planExec(t, h.DB, "UPDATE delivery_v2_projects SET plan_frozen=true WHERE id=$1", id)
			case "verify":
				planExec(t, h.DB, "INSERT INTO exec_runs(id,environment_id,kind,source_ref,status) VALUES($1,$2,'delivery_verify',$1,'succeeded')", id, h.EnvID)
				planExec(t, h.DB, "UPDATE delivery_v2_projects SET verify_run_id=id WHERE id=$1", id)
			case "step":
				planExec(t, h.DB, "UPDATE delivery_v2_plan_items SET execution_step_id='step' WHERE project_id=$1", id)
			}
			p, err := h.Server.Workflows.GetProject(t.Context(), h.EnvID, id)
			if err != nil || slices.Contains(p.AllowedActions, "verify") || slices.Contains(p.AllowedActions, "start") {
				t.Errorf("missing snapshot should block verification: %v %v", p.AllowedActions, err)
			}
			step := findNode(p.StepTree, "execute")
			if step == nil || step.Status != workflow.StepStatusBlocked || step.GateReason == "" {
				t.Errorf("missing explanation for an unavailable check: %+v", step)
			}
			before := planState(t, h)
			h.API("POST", path, map[string]any{}, 422, nil)
			h.API("POST", strings.TrimSuffix(path, "verify")+"start", map[string]any{}, 409, nil)
			if before != planState(t, h) {
				t.Error("replaced original execution parameters during verification")
			}
		})
	}
}

func TestDeliveryVerifyBatchPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedCheckVersion(t, h)
	for _, configured := range []bool{false, true} {
		t.Run(fmt.Sprintf("configured-%t", configured), func(t *testing.T) {
			id, path := prepareVerification(t, h, t.Name(), false)
			var first workflow.Project
			h.API("POST", path, map[string]any{}, 200, &first)
			if first.ParamSnapshotID == "" {
				t.Fatal("first verification did not freeze parameters")
			}
			if configured {
				planExec(t, h.DB, "UPDATE delivery_v2_plan_items SET to_version_id='checks',to_version='1.0' WHERE project_id=$1", id)
			}
			planExec(t, h.DB, `INSERT INTO exec_runs(id,environment_id,kind,source_ref,status) VALUES($1,$2,'delivery_verify',$1,'succeeded')`, id, h.EnvID)
			planExec(t, h.DB, `UPDATE delivery_v2_projects SET verify_run_id=id WHERE id=$1`, id)
			planExec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,service_name,target_key,seq,action,to_version_id,to_version,execution_status)
 SELECT $1||'-'||n::text,$1,$2,'worker','host:'||n::text,n,CASE n WHEN 1 THEN 'skip' WHEN 2 THEN 'remove' ELSE 'check' END,'checks','1.0',
 CASE WHEN n=2 THEN 'succeeded' ELSE 'skipped' END
 FROM generate_series(1,96) n`, id, h.EnvID)
			planExec(t, h.DB, `CREATE OR REPLACE FUNCTION count_verify_updates() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN INSERT INTO verify_updates SELECT count(*) FROM changed; RETURN NULL; END $$;
 CREATE TABLE IF NOT EXISTS verify_updates (n int);
 CREATE TRIGGER verify_update AFTER UPDATE ON delivery_v2_plan_items REFERENCING NEW TABLE AS changed
 FOR EACH STATEMENT EXECUTE FUNCTION count_verify_updates()`)
			defer planExec(t, h.DB, "DROP TRIGGER verify_update ON delivery_v2_plan_items")
			wantStatus, wantCode, unconfigured, running := workflow.StatusPendingAcceptance, 200, 95, 0
			if configured {
				wantStatus, wantCode, unconfigured, running = workflow.StatusVerifying, 202, 94, 1
			}
			var proj workflow.Project
			h.API("POST", path, map[string]any{}, wantCode, &proj)
			var commands, affected, removed, skipped, missing, checking, events, audits int
			if err := h.DB.QueryRowContext(t.Context(), `SELECT
 (SELECT count(*) FROM verify_updates),(SELECT sum(n) FROM verify_updates),
 count(*) FILTER (WHERE action='remove' AND check_status='skipped'),
 count(*) FILTER (WHERE action='skip' AND check_status='pending'),
 count(*) FILTER (WHERE check_status='unconfigured' AND check_details->>'message'<>''),
 count(*) FILTER (WHERE check_status='running'
   AND (check_details-'startedAt')='{"totalChecks":1,"checks":[]}'::jsonb
   AND (check_details->>'startedAt')::timestamptz <= statement_timestamp()),
 (SELECT count(*) FROM delivery_v2_events WHERE project_id=$1 AND
   ((event_type='verify.started' AND payload->>'verifyRunId'=$2 AND payload->>'stepCount'='1') OR
    (event_type='verify.completed' AND payload->>'passed'='0' AND payload->>'skipped'='2'
     AND payload->>'waived'='0' AND payload->>'pending'='0' AND payload->>'unconfigured'='95'))),
 (SELECT count(*) FROM audit_env_events WHERE resource_id=$1 AND action='delivery.project.verify' AND outcome='success')
 FROM delivery_v2_plan_items WHERE project_id=$1`, id, proj.VerifyRunID).Scan(&commands, &affected, &removed, &skipped, &missing, &checking, &events, &audits); err != nil {
				t.Fatal(err)
			}
			planExec(t, h.DB, "DELETE FROM verify_updates")
			if proj.Status != wantStatus || (proj.VerifyRunID != "") != configured || proj.VerifyRunID == id || proj.ParamSnapshotID != first.ParamSnapshotID ||
				proj.Summary.ChecksSkipped != 2 || proj.Summary.ChecksPassed != 0 || proj.Summary.ChecksPending != running ||
				commands != 1 || affected != 96 || removed != 1 || skipped != 1 || missing != unconfigured || checking != running || events != 1 || audits != 2 {
				t.Fatalf("status=%s commands=%d items=%d removed=%d skipped=%d unconfigured=%d running=%d events=%d audits=%d", proj.Status, commands, affected, removed, skipped, missing, checking, events, audits)
			}
		})
	}
}

func BenchmarkDeliveryVerifyPostgres(b *testing.B) {
	h := sampleproduct.NewClusterHarness(b, 0)
	seedCheckVersion(b, h)
	ctx := b.Context()
	svc := h.Server.Workflows
	for _, n := range []int{1, 100, 1000} {
		name := fmt.Sprintf("verify-%d", n)
		if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,current_step,plan_digest)
 VALUES($1,$2,$1,'sample',$3,'planned','execute','plan')`, name, h.EnvID, workflow.ScenarioDialingTest); err != nil {
			b.Fatal(err)
		}
		if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,service_name,target_key,seq,action,to_version_id,to_version)
 SELECT $1||'-'||n::text,$1,$2,'worker','host:'||n::text,n,'check','checks','1.0'
 FROM generate_series(1,$3::int) n`, name, h.EnvID, n); err != nil {
			b.Fatal(err)
		}
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				project, err := svc.VerifyProject(ctx, h.EnvID, name, planOperator("operator"), workflow.ActionRequest{})
				if err != nil || project.Status != workflow.StatusPendingAcceptance || len(project.PlanItems) != n {
					b.Fatalf("verify %d items=%d status=%s err=%v", n, len(project.PlanItems), project.Status, err)
				}
			}
		})
	}
}

// A missing or unreadable service definition is different from a service
// deliberately imported with an empty check list.
func TestDeliveryVerifySourcesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedCheckVersion(t, h)
	planExec(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256,status)
 VALUES ('another','shop','1.0',repeat('1',64),'ready'),
 ('pending','sample','2.0',repeat('2',64),'importing'),
 ('other','different-product','3.0',repeat('3',64),'ready'),
 ('broken','sample','4.0',repeat('4',64),'ready'),
 ('absent','sample','5.0',repeat('5',64),'ready'),
 ('malformed','sample','6.0',repeat('6',64),'ready');
 INSERT INTO delivery_version_services(id,version_id,service_name,checks)
 SELECT id,id,'web',CASE id WHEN 'broken' THEN '{}'::jsonb WHEN 'malformed' THEN 'null'::jsonb ELSE '[]'::jsonb END
 FROM delivery_product_versions WHERE id IN ('another','pending','other','broken','malformed')`)
	for i, tc := range []struct{ id, version string }{
		{"", "1.0"}, {"checks", ""}, {"", ""}, {"missing", "1.0"}, {"another", "1.0"}, {"pending", "2.0"}, {"other", "3.0"},
		{"broken", "4.0"}, {"absent", "5.0"}, {"malformed", "6.0"}, {"checks", "wrong"},
	} {
		t.Run(fmt.Sprintf("source-%d", i), func(t *testing.T) {
			id, path := prepareVerification(t, h, t.Name(), false)
			planExec(t, h.DB, `UPDATE delivery_v2_projects SET target_version_id='checks' WHERE id=$1`, id)
			planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET to_version_id=$2,to_version=$3 WHERE project_id=$1`, id, tc.id, tc.version)
			before := planState(t, h)
			resp := h.DoRaw(http.MethodPost, path, map[string]any{}, nil)
			defer resp.Body.Close()
			if resp.StatusCode != 422 || planState(t, h) != before {
				t.Fatalf("status=%d unchanged=%v", resp.StatusCode, planState(t, h) == before)
			}
		})
	}
}

func TestDeliveryVerifyVersionBindingPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedCheckVersion(t, h)
	// Do not borrow another connection while holding the project lock.
	h.DB.SetMaxOpenConns(1)
	id, _ := prepareVerification(t, h, "按计划指定版本调测", true)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	p, err := h.Server.Workflows.VerifyProject(ctx, h.EnvID, id, planOperator("operator"), workflow.ActionRequest{})
	if err != nil || p.Status != workflow.StatusVerifying {
		t.Fatalf("version binding status=%s err=%v", p.Status, err)
	}
	var versionID string
	if err := h.DB.QueryRowContext(ctx, `SELECT input_json->>'versionId' FROM exec_steps WHERE run_id=$1`, p.VerifyRunID).Scan(&versionID); err != nil || versionID != "checks" {
		t.Fatalf("resolved id=%q err=%v", versionID, err)
	}
	// Names are unique per product. A stale ID cannot switch to a matching name.
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256,status)
 VALUES('duplicate','sample','1.0',repeat('7',64),'ready')`); err == nil {
		t.Fatal("duplicate version within product")
	}
}

// A rolling upgrade or a rollback can leave several versions of one
// service in the same project. Match checks and replica counts per target.
func TestDeliveryVerifyGroupsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedCheckVersion(t, h)
	id, path := prepareVerification(t, h, "混合版本调测", true)
	planExec(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256,status,connections)
 VALUES ('second','sample','2.0',repeat('2',64),'ready',
 '[{"name":"newdb","type":"postgres"}]')`)
	planExec(t, h.DB, `UPDATE delivery_product_versions SET disabled_at=now() WHERE id='checks';
 INSERT INTO delivery_version_services(id,version_id,service_name,checks,connection_name)
 VALUES ('new-web','second','web',
 '[{"name":"新版存活","kind":"process","execution":"node","target":"web-v2"},{"name":"新版备用","kind":"process","execution":"node","target":"backup"}]',
 'newdb')`)
	planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET target_key='host:first',replicas=1 WHERE project_id=$1`, id)
	planExec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,service_name,target_key,target_kind,seq,action,to_version_id,to_version,replicas)
 VALUES ('two',$1,$2,'web','host:two','host',1,'check','second','2.0',1),
 ('three',$1,$2,'web','host:three','host',2,'check','second','2.0',1),
 ('four',$1,$2,'web','container:group','container',3,'check','checks','1.0',4),
 ('worker-target',$1,$2,'worker','host:worker','host',4,'check','checks','1.0',1)`, id, h.EnvID)
	var p workflow.Project
	h.API(http.MethodPost, path, map[string]any{}, 202, &p)
	var steps, total, first, second, container, idle int
	if err := h.DB.QueryRowContext(t.Context(), `SELECT count(DISTINCT s.id),count(*),
 count(*) FILTER (WHERE t.target_key='host:first' AND input_json->>'versionId'='checks' AND input_json->>'expectedReplicas'='1'
 AND input_json->'check'->>'name'='存活' AND NOT input_json?'connection'),
 count(*) FILTER (WHERE t.target_key IN ('host:two','host:three') AND input_json->>'versionId'='second' AND input_json->>'version'='2.0'
 AND input_json->>'totalChecks'='2' AND input_json->'connection'->>'name'='newdb'
 AND input_json->'check'->>'name'=CASE WHEN input_json->>'checkIndex'='0' THEN '新版存活' ELSE '新版备用' END),
 count(*) FILTER (WHERE t.target_key='container:group' AND input_json->>'versionId'='checks' AND input_json->>'expectedReplicas'='4'),
 (SELECT count(*) FROM delivery_v2_plan_items WHERE project_id=$2 AND service_name='worker' AND check_status='unconfigured')
 FROM exec_steps s JOIN exec_targets t ON s.id=t.step_id AND t.run_id=s.run_id
 JOIN delivery_v2_plan_items i ON i.project_id=$2 AND i.target_key=t.target_key AND i.service_name=t.service_name
 AND i.check_details->>'totalChecks'=s.input_json->>'totalChecks'
 AND i.target_kind=t.target_kind AND s.input_json->>'targetKind'=t.target_kind AND s.input_json->>'product'='sample'
 WHERE s.run_id=$1`, p.VerifyRunID, id).Scan(&steps, &total, &first, &second, &container, &idle); err != nil {
		t.Fatal(err)
	}
	if steps != 4 || total != 6 || first != 1 || second != 4 || container != 1 || idle != 1 {
		t.Fatalf("steps=%d targets=%d first=%d second=%d container=%d unconfigured=%d", steps, total, first, second, container, idle)
	}
}

func TestDeliveryDialingSkipPostgres(t *testing.T) {
	f := newPlanRegistry(t, false)
	h := f.h
	plan := makeRegressionPlan(t, h, f.versions[2], "调测时跳过一个目标", workflow.ScenarioDialingTest, "lab")
	first := findPlanItem(t, plan.Items, "lab", "lab-a")
	if first.Action != workflow.ActionCheck || first.ExecutionStatus != "skipped" || first.CheckStatus != "pending" {
		t.Fatalf("bad check-only plan: %+v", first)
	}
	base := "/api/v1/environments/" + h.EnvID + "/delivery/projects/" + plan.ProjectID
	var p workflow.Project
	h.API("GET", base, nil, 200, &p)
	if !slices.Contains(findPlanItem(t, p.PlanItems, "lab", "lab-a").AllowedActions, "skip") || slices.Contains(p.AllowedActions, "skip") {
		t.Errorf("pending check absent from allowed actions: %v", p.AllowedActions)
	}
	for _, reason := range []string{"仅本次计划免检", "重复提交"} {
		h.API("POST", base+"/actions/skip", map[string]string{"planItemId": first.ID, "reason": reason}, 200, &p)
		it := findPlanItem(t, p.PlanItems, "lab", "lab-a")
		if !it.Waived || it.WaiveReason != "仅本次计划免检" || it.CheckStatus != "skipped" || len(p.Waivers) != 1 ||
			p.Summary.ChecksPending != 1 || p.Summary.ChecksPassed != 0 || p.Summary.ChecksSkipped != 1 || p.Summary.ChecksWaived != 0 {
			t.Errorf("skip did not settle just the requested check: status=%s waived=%t decisions=%d summary=%+v", it.CheckStatus, it.Waived, len(p.Waivers), p.Summary)
		}
	}
	out, err := h.Server.Workflows.VerifyProject(t.Context(), h.EnvID, p.ID, planOperator("tester"), workflow.ActionRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != workflow.StatusPendingAcceptance || !out.Summary.CanAccept || out.Summary.ChecksPassed != 0 || out.Summary.ChecksUnconfig != 1 ||
		out.Summary.ChecksSkipped != 1 || out.Summary.ChecksWaived != 0 || slices.ContainsFunc(out.PlanItems, func(it workflow.PlanItem) bool { return slices.Contains(it.AllowedActions, "skip") }) ||
		findPlanItem(t, out.PlanItems, "lab", "lab-a").CheckStatus != "skipped" || findPlanItem(t, out.PlanItems, "lab", "lab-b").CheckStatus != "unconfigured" {
		t.Fatalf("wrong check results: status=%s summary=%+v", out.Status, out.Summary)
	}
}

func TestDeliveryVerifyManualSkipPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedCheckVersion(t, h)
	id, _ := prepareVerification(t, h, "手工跳过", true)
	svc, ctx := h.Server.Workflows, t.Context()
	planExec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,service_name,target_key,seq,action,to_version_id,to_version,execution_status,check_status,waived)
 VALUES('second',$1,$2,'web','node-b',2,'check','checks','1.0','skipped','pending',false),
 ('waived',$1,$2,'web','node-c',3,'check','checks','1.0','skipped','waived',true),
 ('reviewed',$1,$2,'web','node-d',4,'check','checks','1.0','skipped','waived',true)`, id, h.EnvID)
	// The plan row is authoritative. Neither a stale skip event nor an
	// absent event can turn a check waiver into a permanent exclusion.
	planExec(t, h.DB, `INSERT INTO delivery_v2_events(project_id,environment_id,event_type,payload) VALUES
 ($1,$2,'item.skip','{"planItemId":"reviewed"}')`, id, h.EnvID)
	if _, err := svc.SkipOrWaiveItem(ctx, h.EnvID, id, "skip", workflow.ActionRequest{PlanItemID: id, Reason: "本次跳过"}, "tester", "核对人", "user"); err != nil {
		t.Fatal(err)
	}
	project, err := svc.VerifyProject(ctx, h.EnvID, id, planOperator("tester"), workflow.ActionRequest{})
	if err != nil {
		t.Fatal(err)
	}
	run, err := h.Server.Execution.GetRun(ctx, h.EnvID, project.VerifyRunID)
	if err != nil || len(run.Steps) != 1 {
		t.Fatalf("wanted one active step, got %+v err=%v", project.Summary, err)
	}
	var targets []string
	for _, target := range run.Steps[0].Targets {
		targets = append(targets, target.TargetKey)
	}
	slices.Sort(targets)
	if !slices.Equal(targets, []string{"node-b", "node-c", "node-d"}) {
		t.Fatalf("active targets %v", targets)
	}
	var preserved bool
	if err := h.DB.QueryRowContext(ctx, `SELECT execution_status='skipped' AND check_status='skipped' AND waived AND waive_reason='本次跳过'
 FROM delivery_v2_plan_items WHERE id=$1`, id).Scan(&preserved); err != nil || !preserved {
		t.Fatalf("skip preserved=%t err=%v", preserved, err)
	}
}

// A previous exception can be for the install or for a previous check.
// It cannot approve a failure which has not happened yet.
func TestDeliveryVerifyWaiverScopePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedCheckVersion(t, h)
	svc, ctx := h.Server.Workflows, t.Context()
	for _, mode := range []string{"execution", "check", "dialing"} {
		t.Run(mode, func(t *testing.T) {
			id, _ := prepareVerification(t, h, mode, true)
			if mode == "execution" {
				planExec(t, h.DB, "UPDATE delivery_v2_projects SET scenario='deploy',status='failed' WHERE id=$1", id)
				planExec(t, h.DB, "UPDATE delivery_v2_plan_items SET action='install',execution_status='failed' WHERE id=$1", id)
			} else {
				planExec(t, h.DB, "UPDATE delivery_v2_plan_items SET check_status='failed' WHERE id=$1", id)
				if mode == "dialing" {
					// ScenarioDialingTest omits deployment, not the following checks.
					planExec(t, h.DB, "UPDATE delivery_v2_plan_items SET execution_status='skipped' WHERE id=$1", id)
				}
			}
			waive := func(reason string) workflow.Project {
				t.Helper()
				project, err := svc.SkipOrWaiveItem(ctx, h.EnvID, id, "waive", workflow.ActionRequest{PlanItemID: id, Reason: reason}, "tester", "核对人", "user")
				if err != nil {
					t.Fatal(err)
				}
				return project
			}
			waive("已有决定")
			if replay, err := svc.SkipOrWaiveItem(ctx, h.EnvID, id, "waive", workflow.ActionRequest{PlanItemID: id, Reason: "重复确认"}, "tester", "核对人", "user"); err != nil || len(replay.Waivers) != 1 {
				t.Errorf("replayed decision has %d records, err=%v", len(replay.Waivers), err)
			}
			project, err := svc.VerifyProject(ctx, h.EnvID, id, planOperator("tester"), workflow.ActionRequest{})
			if err != nil {
				t.Fatal(err)
			}
			verifyStep := "execute"
			if mode == "execution" {
				verifyStep = "verify"
			}
			if project.CurrentStep != verifyStep || findNode(project.StepTree, project.CurrentStep) == nil {
				t.Errorf("active verification not on step tree: got %q want %q", project.CurrentStep, verifyStep)
			}
			run, err := h.Server.Execution.GetRun(ctx, h.EnvID, project.VerifyRunID)
			if err != nil || len(run.Steps) != 1 || len(run.Steps[0].Targets) != 1 {
				t.Fatalf("no verification: %v", err)
			}
			run.Status = execution.StatusSucceededWithWarnings
			step := &run.Steps[0]
			tgt := &step.Targets[0]
			tgt.Status, tgt.ErrorMessage = execution.StatusFailed, "本次未通过"
			tx, err := h.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(ctx, "UPDATE exec_runs SET status=$2,finished_at=now() WHERE id=$1", run.ID, run.Status); err != nil {
				t.Fatal(err)
			}
			if err := svc.ApplyTargetResultsTx(ctx, tx, run, []execution.TerminalTarget{{Step: step, Target: tgt}}); err != nil {
				t.Fatal(err)
			}
			if err := svc.ApplyRunTerminalTx(ctx, tx, run); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			project, err = svc.GetProject(ctx, h.EnvID, id)
			if err != nil {
				t.Fatal(err)
			}
			if project.Status != workflow.StatusVerifyFailed || project.Summary.CanAccept || project.Summary.ChecksFailed != 1 || !slices.Contains(project.PlanItems[0].AllowedActions, "waive") || len(project.Waivers) != 1 || project.PlanItems[0].Waived != (mode == "execution") {
				t.Fatalf("old %s decision covered new failure: status=%s summary=%+v actions=%v", mode, project.Status, project.Summary, project.AllowedActions)
			}
			if project.CurrentStep != verifyStep || !slices.Contains(project.AllowedActions, "verify") {
				t.Errorf("failed check cannot reopen: step=%q actions=%v", project.CurrentStep, project.AllowedActions)
			}
			var matching int
			if err := h.DB.QueryRowContext(ctx, `SELECT count(DISTINCT event_type) FROM delivery_v2_events
 WHERE environment_id=$1 AND project_id=$2 AND event_type IN ('verify.started','item.updated','verify.completed') AND step_key=$3`,
				h.EnvID, id, verifyStep).Scan(&matching); err != nil || matching != 3 {
				t.Errorf("expected three event types on %s: got %d err=%v", verifyStep, matching, err)
			}
			path := "/api/v1/environments/" + h.EnvID + "/delivery/projects/" + id + "/actions/waive"
			for _, old := range []map[string]string{
				{"expectedVerifyRunId": ""},
				{"expectedVerifyRunId": "older"},
				{"expectedExecutionRunId": "older", "expectedVerifyRunId": run.ID},
			} {
				old["planItemId"] = id
				before := planState(t, h)
				resp := h.DoRaw(http.MethodPost, path, old, nil)
				resp.Body.Close()
				if resp.StatusCode != http.StatusConflict || planState(t, h) != before {
					t.Fatalf("stale decision got %d or changed state", resp.StatusCode)
				}
			}
			executionRunID := project.ExecutionRunID
			project = workflow.Project{}
			h.API(http.MethodPost, path, map[string]string{
				"expectedVerifyRunId": run.ID, "expectedExecutionRunId": executionRunID,
				"planItemId": id, "stepKey": verifyStep, "reason": "本次调测单独确认",
			}, http.StatusOK, &project)
			if project.Status != workflow.StatusPendingAcceptance || project.CurrentStep != "accept" {
				t.Errorf("all checks accounted for, got %s/%s", project.Status, project.CurrentStep)
			}
			if !project.Summary.CanAccept || project.Summary.ChecksPassed != 0 || project.Summary.ChecksWaived != 1 ||
				project.PlanItems[0].CheckStatus != "waived" || len(project.Waivers) != 2 || project.Waivers[0].Reason != "已有决定" || project.Waivers[1].Reason != "本次调测单独确认" {
				t.Fatalf("missing separate decisions: summary=%+v waivers=%+v", project.Summary, project.Waivers)
			}
		})
	}
}

func TestDeliveryCheckWaiverDecisionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	id, path := readyAcceptance(t, h, "逐项处理检查失败")
	planExec(t, h.DB, "UPDATE delivery_v2_projects SET status='verify_failed',current_step='verify' WHERE id=$1", id)
	planExec(t, h.DB, "UPDATE delivery_v2_plan_items SET execution_status='skipped',check_status='failed',waived=true WHERE id=$1", id)
	planExec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,service_name,target_key,action,execution_status,check_status,waived)
 VALUES('second',$1,$2,'worker','host:second','check','skipped','failed',true)`, id, h.EnvID)
	var p workflow.Project
	h.API("GET", path, nil, 200, &p)
	if p.Summary.CanAccept || p.Summary.ChecksFailed != 2 || slices.ContainsFunc(p.PlanItems, func(it workflow.PlanItem) bool { return !slices.Contains(it.AllowedActions, "waive") }) {
		t.Errorf("generic waiver overrode failures: %+v", p.Summary)
	}
	decide := func(item string, status int) workflow.Project {
		t.Helper()
		var out workflow.Project
		h.API("POST", path+"/actions/waive", map[string]any{"planItemId": item, "reason": "已现场核实"}, status, &out)
		return out
	}
	p = decide(id, 200)
	if p.Status != workflow.StatusVerifyFailed || p.Summary.CanAccept || p.Summary.ChecksFailed != 1 ||
		p.Summary.ChecksWaived != 1 || p.Summary.ChecksPassed != 0 || len(p.Waivers) != 1 {
		t.Errorf("partial decision closed verification: status=%s summary=%+v", p.Status, p.Summary)
	}
	before := planState(t, h)
	restore := testkit.SkipWrite(t, h.DB, "UPDATE", "delivery_v2_projects")
	decide("second", 500)
	restore()
	if before != planState(t, h) {
		t.Fatal("failed final transition partially committed the decision")
	}
	p = decide("second", 200)
	if p.Status != workflow.StatusPendingAcceptance || p.CurrentStep != "accept" || !p.Summary.CanAccept || p.Summary.ChecksFailed != 0 ||
		p.Summary.ChecksWaived != 2 || p.Summary.ChecksPassed != 0 || len(p.Waivers) != 2 {
		t.Fatalf("incomplete final decision: status=%s summary=%+v", p.Status, p.Summary)
	}
	if step := findNode(p.StepTree, "execute"); step == nil || !step.GateSatisfied || step.GateReason != "" {
		t.Fatalf("stale failure after last waiver: %+v", step)
	}
}

func TestDeliveryStartNoDeployPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedCheckVersion(t, h)
	for _, mode := range []string{"configured", "unconfigured", "skip-all"} {
		t.Run(mode, func(t *testing.T) {
			seed := func(t *testing.T) (string, string) {
				t.Helper()
				id, _ := prepareVerification(t, h, t.Name(), mode == "configured")
				if mode == "skip-all" {
					planExec(t, h.DB, "UPDATE delivery_v2_projects SET scenario='rollback' WHERE id=$1", id)
					planExec(t, h.DB, "UPDATE delivery_v2_plan_items SET action='skip',execution_status='skipped',check_status='skipped' WHERE project_id=$1", id)
				}
				action := "verify"
				if mode == "skip-all" {
					action = "start"
				}
				return id, "/api/v1/environments/" + h.EnvID + "/delivery/projects/" + id + "/actions/" + action
			}
			for _, tc := range []struct{ op, table string }{
				{"UPDATE", "delivery_v2_projects"},
				{"INSERT", "delivery_v2_events"},
				{"INSERT", "audit_env_events"},
			} {
				t.Run(tc.table, func(t *testing.T) {
					_, path := seed(t)
					before := planState(t, h)
					defer testkit.SkipWrite(t, h.DB, tc.op, tc.table)()
					resp := h.DoRaw(http.MethodPost, path, map[string]any{}, nil)
					defer resp.Body.Close()
					if resp.StatusCode != 500 || planState(t, h) != before {
						t.Fatalf("start returned %d, unchanged=%v", resp.StatusCode, planState(t, h) == before)
					}
				})
			}
			if mode == "configured" {
				t.Run("lost-check-definition", func(t *testing.T) {
					id, path := seed(t)
					planExec(t, h.DB, "UPDATE delivery_v2_plan_items SET to_version_id='missing' WHERE project_id=$1", id)
					before := planState(t, h)
					h.API(http.MethodPost, path, map[string]any{}, 422, nil)
					if planState(t, h) != before {
						t.Fatal("failed validation froze the plan")
					}
				})
			}
			id, path := seed(t)
			var started workflow.Project
			code := http.StatusAccepted
			if mode == "unconfigured" {
				code = http.StatusOK
			}
			h.API(http.MethodPost, path, map[string]any{}, code, &started)
			wantStatus, event, action := workflow.StatusPendingAcceptance, "verify.completed", "delivery.project.verify"
			if mode == "configured" {
				wantStatus, event = workflow.StatusVerifying, "verify.started"
			} else if mode == "skip-all" {
				event, action = "execution.terminal", "delivery.project.start"
			}
			if !started.PlanFrozen || started.Status != wantStatus || started.ParamSnapshotID == "" || (started.VerifyRunID != "") != (mode == "configured") || started.ExecutionRunID != "" || len(started.PlanItems) != 1 ||
				workflow.ComputePlanDigest(started.Product, started.Scenario, started.TargetVersionID, started.PlanItems) != started.PlanDigest {
				t.Fatalf("unexpected start status=%s frozen=%t items=%d", started.Status, started.PlanFrozen, len(started.PlanItems))
			}
			var events, audits, snapshots int
			if err := h.DB.QueryRowContext(t.Context(), `SELECT
 (SELECT count(*) FROM delivery_v2_events WHERE project_id=$1 AND event_type=$2),
 (SELECT count(*) FROM audit_env_events WHERE resource_id=$1 AND action=$3 AND outcome='success'),
 (SELECT count(*) FROM delivery_v2_param_snapshots WHERE project_id=$1)`, id, event, action).Scan(&events, &audits, &snapshots); err != nil || events != 1 || audits != 1 || snapshots != 1 {
				t.Errorf("events=%d audits=%d snapshots=%d err=%v", events, audits, snapshots, err)
			}
		})
	}
}

func TestStandaloneVerificationCommandPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedCheckVersion(t, h)
	id, path := prepareVerification(t, h, "生产检查", false)
	project := strings.TrimSuffix(path, "/actions/verify")
	var p workflow.Project
	h.API("GET", project, nil, 200, &p)
	if slices.Contains(p.AllowedActions, "start") || !slices.Contains(p.AllowedActions, "verify") || p.ExecutionRevision == "" {
		t.Errorf("expected one check action and revision, got %v %s", p.AllowedActions, p.ExecutionRevision)
	}
	before := planState(t, h)
	h.API("POST", project+"/actions/start", map[string]any{}, 409, nil)
	planExec(t, h.DB, `UPDATE env_environments SET environment_class='production',name='生产区' WHERE id=$1`, h.EnvID)
	h.API("POST", path, map[string]any{"confirmEnvironment": "其他环境"}, 422, nil)
	h.API("POST", path, map[string]any{"confirmEnvironment": "生产区", "expectedExecutionRevision": strings.Repeat("c", 64)}, 409, nil)
	if before != planState(t, h) {
		t.Fatal("rejected check wrote plan state")
	}
	var verified workflow.Project
	h.API("POST", path, map[string]any{"confirmEnvironment": "生产区", "expectedExecutionRevision": p.ExecutionRevision}, 200, &verified)
	if verified.ID != id || !verified.PlanFrozen || verified.ParamSnapshotID == "" || verified.ExecutionRunID != "" || slices.Contains(verified.AllowedActions, "start") {
		t.Error("incorrect verification binding")
	}
	if verified.ExecutionRevision != "" || slices.Contains(verified.AllowedActions, "verify") || verified.Summary == nil || verified.Summary.ChecksUnconfig != 1 || !verified.Summary.CanAccept {
		t.Fatalf("empty follow-up check offered: %+v", verified.Summary)
	}
	before = planState(t, h)
	h.API("POST", path, map[string]any{}, 409, nil)
	if before != planState(t, h) {
		t.Fatal("empty recheck replaced its original parameters")
	}
}

func TestCheckReasonShowsOnlyFixedWordsAndNumbers(t *testing.T) {
	for message, want := range map[string]string{
		"HTTP 状态码 503 不在期望范围 [200, 299] 内": "返回 503，应在 200 到 299 之间",
		"HTTP 状态码 502 不等于预期 200":           "返回 502，应为 200",
		"HTTP 响应内容未包含期望关键字":                "返回的内容里没有要求的文字",
		"进程实例数不足（匹配 0，要求至少 1）":             "找到 0 个进程，至少要 1 个",
		"容器工作负载 pay 就绪副本数 1 不等于期望值 3":      "就绪 1 个副本，应为 3 个",
		// 地址、脚本输出和网络库的原文都不带出来
		"检查脚本退出码 2（期望 0）：password=SECRET timeout":                                                         "脚本退出码 2，应为 0",
		`HTTP 请求失败：Get "http://10.0.0.8:8080/health?token=SECRET": dial tcp: connect: connection refused`: "连接被拒绝，服务可能没有启动",
		"TCP 连接 10.0.0.8:3306 超时":                                            "等不到回应，超时了",
		"TCP 探活失败: dial tcp: lookup db.internal: no such host":               "域名解析不到",
		"读取 Kubernetes 集群配置失败: secret SECRET":                                "读不到容器集群里的状态",
		"something unexpected at 10.0.0.8 SECRET":                            "",
		"HTTP 请求失败：Get \"http://10.0.0.8/health\": unexpected scheme SECRET": "",
		"": "",
	} {
		if got := workflow.CheckReason(message); got != want {
			t.Errorf("%q 得到 %q，应为 %q", message, got, want)
		}
	}
}
