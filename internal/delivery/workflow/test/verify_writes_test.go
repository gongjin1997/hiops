package workflow_test

import (
	"fmt"
	"net/http"
	"testing"

	"hiops/internal/delivery/workflow"
	"hiops/internal/testkit/sampleproduct"
)

func seedCheckVersion(t *testing.T, h *sampleproduct.ClusterHarness) {
	t.Helper()
	planExec(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256,scope,env_id,format_version,status)
 VALUES ('checks','sample','1.0',repeat('1',64),'platform','',2,'ready');
 INSERT INTO delivery_version_services(id,version_id,service_name,checks)
 VALUES ('web','checks','web','[{"name":"存活","kind":"process","execution":"node","target":"web","timeoutSeconds":10}]'),
 ('worker','checks','worker','[]')`)
}

func prepareVerification(t *testing.T, h *sampleproduct.ClusterHarness, name string, configured bool) (string, string) {
	t.Helper()
	id, path := readyAcceptance(t, h, name)
	planExec(t, h.DB, `UPDATE delivery_v2_projects SET status='planned',current_step='verify' WHERE id=$1`, id)
	planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET check_status='pending',target_key='host:'||id,
 to_version_id=CASE WHEN $2 THEN 'checks' ELSE '' END,to_version=CASE WHEN $2 THEN '1.0' ELSE '' END WHERE project_id=$1`, id, configured)
	return id, path + "/actions/verify"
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
				defer omitProjectWrite(t, h.DB, tc.op, tc.table)()
				resp := h.DoRaw(http.MethodPost, path, map[string]any{}, nil)
				defer resp.Body.Close()
				if resp.StatusCode != 500 || planState(t, h) != before {
					t.Fatalf("verify status=%d unchanged=%v", resp.StatusCode, planState(t, h) == before)
				}
			})
		}
	}
}

func TestDeliveryVerifyBatchPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedCheckVersion(t, h)
	for _, configured := range []bool{false, true} {
		t.Run(fmt.Sprintf("configured-%t", configured), func(t *testing.T) {
			id, path := prepareVerification(t, h, t.Name(), configured)
			planExec(t, h.DB, `INSERT INTO exec_runs(id,env_id,kind,source_ref,status) VALUES($1,$2,'delivery_verify',$1,'succeeded')`, id, h.EnvID)
			planExec(t, h.DB, `UPDATE delivery_v2_projects SET verify_run_id=id WHERE id=$1`, id)
			planExec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,env_id,service_name,target_key,seq,action,to_version_id,to_version)
 SELECT $1||'-'||n::text,$1,$2,'worker','host:'||n::text,n,CASE n WHEN 1 THEN 'skip' WHEN 2 THEN 'remove' ELSE 'check' END,'checks','1.0'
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
			var commands, affected, passed, skipped, missing, checking, events, audits int
			if err := h.DB.QueryRowContext(t.Context(), `SELECT
 (SELECT count(*) FROM verify_updates),(SELECT sum(n) FROM verify_updates),
 count(*) FILTER (WHERE action='remove' AND check_status='passed'),
 count(*) FILTER (WHERE action='skip' AND check_status='pending'),
 count(*) FILTER (WHERE check_status='unconfigured' AND check_details->>'message'<>''),
 count(*) FILTER (WHERE check_status='running' AND check_details='{"checks":[]}'::jsonb),
 (SELECT count(*) FROM delivery_v2_events WHERE project_id=$1 AND
   ((event_type='verify.started' AND payload->>'verifyRunId'=$2 AND payload->>'stepCount'='1') OR
    (event_type='verify.completed' AND payload->>'passed'='1' AND payload->>'unconfigured'='95'))),
 (SELECT count(*) FROM audit_env_events WHERE resource_id=$1 AND action='delivery.project.verify' AND outcome='success')
 FROM delivery_v2_plan_items WHERE project_id=$1`, id, proj.VerifyRunID).Scan(&commands, &affected, &passed, &skipped, &missing, &checking, &events, &audits); err != nil {
				t.Fatal(err)
			}
			planExec(t, h.DB, "DELETE FROM verify_updates")
			if proj.Status != wantStatus || (proj.VerifyRunID != "") != configured || proj.VerifyRunID == id || proj.ParamSnapshotID == "" ||
				commands != 1 || affected != 96 || passed != 1 || skipped != 1 || missing != unconfigured || checking != running || events != 1 || audits != 1 {
				t.Fatalf("status=%s commands=%d items=%d removed=%d skipped=%d unconfigured=%d running=%d events=%d audits=%d", proj.Status, commands, affected, passed, skipped, missing, checking, events, audits)
			}
		})
	}
}

func BenchmarkDeliveryVerifyPostgres(b *testing.B) {
	h := sampleproduct.NewClusterHarness(b, 0)
	ctx := b.Context()
	svc := h.Server.WorkflowService()
	for _, n := range []int{1, 100, 1000} {
		name := fmt.Sprintf("verify-%d", n)
		if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_v2_projects(id,env_id,name,product,scenario,status,current_step,plan_digest)
 VALUES($1,$2,$1,'sample',$3,'planned','verify','plan')`, name, h.EnvID, workflow.ScenarioDialingTest); err != nil {
			b.Fatal(err)
		}
		if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_v2_plan_items(id,project_id,env_id,service_name,target_key,seq,action)
 SELECT $1||'-'||n::text,$1,$2,'worker','host:'||n::text,n,'check'
 FROM generate_series(1,$3::int) n`, name, h.EnvID, n); err != nil {
			b.Fatal(err)
		}
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				project, err := svc.VerifyProject(ctx, h.EnvID, name, "operator", "操作员", "user")
				if err != nil || project.Status != workflow.StatusPendingAcceptance || len(project.PlanItems) != n {
					b.Fatalf("verify %d items=%d status=%s err=%v", n, len(project.PlanItems), project.Status, err)
				}
			}
		})
	}
}
