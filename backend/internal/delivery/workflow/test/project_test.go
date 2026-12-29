package workflow_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/testkit/sampleproduct"
)

// Deliberately suppress one write without returning a database error. The
// command must not acknowledge or audit a partial business transition.
func omitProjectWrite(t *testing.T, db *sql.DB, operation, table string) func() {
	t.Helper()
	planExec(t, db, `CREATE OR REPLACE FUNCTION ignore_delivery_change() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RETURN NULL; END $$;
 CREATE TRIGGER ignore_change BEFORE `+operation+` ON `+table+` FOR EACH ROW EXECUTE FUNCTION ignore_delivery_change()`)
	return func() { planExec(t, db, "DROP TRIGGER ignore_change ON "+table) }
}

func TestDeliveryProjectWriteAtomicPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx := t.Context()
	path := "/api/v1/environments/" + h.EnvID + "/delivery/projects"
	create := map[string]any{"name": "首个调测", "scenario": workflow.ScenarioDialingTest, "product": "sample"}
	state := func(t *testing.T, projects, events, creates int) {
		t.Helper()
		var p, e int
		if err := h.DB.QueryRowContext(ctx, `SELECT
      (SELECT count(*) FROM delivery_v2_projects WHERE environment_id=$1),
      (SELECT count(*) FROM delivery_v2_events WHERE environment_id=$1 AND event_type='project.created')`, h.EnvID).Scan(&p, &e); err != nil {
			t.Fatal(err)
		}
		a := countProjectAudit(t, h.DB, h.EnvID, "delivery.project.create")
		if p != projects || e != events || a != creates {
			t.Fatalf("drafts=%d events=%d audits=%d", p, e, a)
		}
	}
	for _, table := range []string{"delivery_v2_projects", "delivery_v2_events", "audit_env_events"} {
		t.Run("create/"+table, func(t *testing.T) {
			defer omitProjectWrite(t, h.DB, "INSERT", table)()
			resp := h.DoRaw("POST", path, create, nil)
			defer resp.Body.Close()
			if resp.StatusCode != 500 {
				t.Errorf("create returned %d", resp.StatusCode)
			}
			state(t, 0, 0, 0)
		})
	}
	var draft workflow.Project
	h.API("POST", path, create, 201, &draft)
	state(t, 1, 1, 1)
	path += "/" + draft.ID
	patch := map[string]any{"description": "修改说明", "selectedServices": []string{"web"}}
	for _, tc := range []struct{ op, table string }{{"UPDATE", "delivery_v2_projects"}, {"INSERT", "audit_env_events"}} {
		t.Run("edit/"+tc.table, func(t *testing.T) {
			defer omitProjectWrite(t, h.DB, tc.op, tc.table)()
			resp := h.DoRaw("PATCH", path, patch, nil)
			defer resp.Body.Close()
			var untouched bool
			if err := h.DB.QueryRowContext(ctx, `SELECT description='' AND cardinality(selected_services)=0 FROM delivery_v2_projects WHERE id=$1`, draft.ID).Scan(&untouched); err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != 500 || !untouched || countProjectAudit(t, h.DB, h.EnvID, "delivery.project.update") != 0 {
				t.Fatalf("edit status=%d unchanged=%t", resp.StatusCode, untouched)
			}
		})
	}
	h.API("PATCH", path, patch, 200, &draft)
	if draft.Description != "修改说明" || len(draft.SelectedServices) != 1 || draft.SelectedServices[0] != "web" || countProjectAudit(t, h.DB, h.EnvID, "delivery.project.update") != 1 {
		t.Fatal("draft update and audit not both present")
	}
}

func TestDeliveryProjectWriteConnectionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	svc := h.Server.Workflows
	h.DB.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	for _, env := range []string{h.EnvID, "different"} {
		if _, err := svc.VerifyProject(ctx, env, "missing", "operator", "operator", "user"); !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("missing project: %v", err)
		}
		if err := h.DB.PingContext(ctx); err != nil {
			t.Fatalf("connection retained after failed lock: %v", err)
		}
	}
}

func TestDeliveryProjectLockedEditPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	svc := h.Server.Workflows
	for _, mode := range []string{"preserve selection", "frozen", "abandoned"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			planExec(t, h.DB, `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,current_step) VALUES ($1,$2,$1,'sample','dialingTest','draft','scene_confirm')`, mode, h.EnvID)
			tx, err := h.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(ctx, `UPDATE delivery_v2_projects SET selected_services=ARRAY['api'],plan_frozen=$2,status=CASE WHEN $3 THEN 'abandoned' ELSE 'draft' END WHERE id=$1`, mode, mode == "frozen", mode == "abandoned"); err != nil {
				t.Fatal(err)
			}
			before := countProjectAudit(t, h.DB, h.EnvID, "delivery.project.update")
			result := make(chan error, 1)
			go func() {
				text := "只改说明"
				_, err := svc.UpdateProjectConfig(ctx, h.EnvID, mode, workflow.UpdateProjectConfigRequest{Description: &text}, "operator", "operator", "user")
				result <- err
			}()
			waitForLockWaiterOnTable(t, h.DB, "delivery_v2_projects", 8*time.Second)
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			err = <-result
			var description string
			var selected bool
			if e := h.DB.QueryRowContext(ctx, `SELECT description,selected_services=ARRAY['api'] FROM delivery_v2_projects WHERE id=$1`, mode).Scan(&description, &selected); e != nil {
				t.Fatal(e)
			}
			writes := countProjectAudit(t, h.DB, h.EnvID, "delivery.project.update") - before
			if mode == "preserve selection" {
				if err != nil || !selected || description != "只改说明" || writes != 1 {
					t.Fatalf("concurrent edit lost selection=%v description=%q writes=%d err=%v", !selected, description, writes, err)
				}
				return
			}
			gate, ok := errors.AsType[*workflow.GateError](err)
			if !ok || gate.Status != http.StatusConflict || !selected || description != "" || writes != 0 {
				t.Fatalf("changed project received edit: preserved=%t description=%q writes=%d err=%v", selected, description, writes, err)
			}
		})
	}
}

func TestProjectVersionIdentityPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID + "/delivery/projects"
	planExec(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256,status) VALUES
 ('p-ready','orders','1.0','orders-1','ready'),
 ('p-pending','orders','2.0','orders-2','importing'),
 ('p-next','orders','3.0','orders-3','ready'),
 ('p-other','different-product','4.0','orders-4','ready')`)
	for _, tc := range []struct{ target, product string }{
		{"p-ready", "catalog"}, {"p-pending", "orders"}, {"p-other", "orders"}, {"missing", "orders"},
	} {
		t.Run(tc.target, func(t *testing.T) {
			before := countProjectAudit(t, h.DB, h.EnvID, "delivery.project.create")
			body := map[string]any{"name": "拒绝创建-" + tc.target, "scenario": "deploy", "targetVersionId": tc.target, "product": tc.product}
			resp := h.DoRaw(http.MethodPost, base, body, nil)
			defer resp.Body.Close()
			var count int
			if err := h.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM delivery_v2_projects WHERE environment_id=$1 AND name=$2`, h.EnvID, body["name"]).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != 422 || count != 0 || countProjectAudit(t, h.DB, h.EnvID, "delivery.project.create") != before {
				t.Fatalf("status=%d projects=%d", resp.StatusCode, count)
			}
		})
	}
	for _, tc := range []struct{ target, ver string }{{"p-ready", "1.0"}, {"p-next", "3.0"}} {
		var project workflow.Project
		h.API(http.MethodPost, base, map[string]any{"name": "自动选择-" + tc.target, "scenario": "deploy", "targetVersionId": tc.target}, 201, &project)
		if project.Product != "orders" || project.TargetVersionID != tc.target || project.TargetVersion != tc.ver {
			t.Fatal("missing product or version")
		}
		planExec(t, h.DB, `UPDATE delivery_v2_projects SET product='different' WHERE id=$1`, project.ID)
		resp := h.DoRaw(http.MethodPost, base+"/"+project.ID+"/actions/plan", map[string]any{}, nil)
		resp.Body.Close()
		if resp.StatusCode != 409 {
			t.Errorf("stale project plan status=%d", resp.StatusCode)
		}
	}
}

func TestProjectCreateConcurrentDisablePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	planExec(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256) VALUES('before-disable','orders','1.0','orders-1')`)
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE delivery_product_versions SET disabled_at=now() WHERE id='before-disable'`); err != nil {
		t.Fatal(err)
	}
	svc := h.Server.Workflows
	created := make(chan error, 1)
	go func() {
		_, err := svc.CreateProject(ctx, h.EnvID, workflow.CreateProjectRequest{Name: "停用前创建", Scenario: workflow.ScenarioDeploy, TargetVersionID: "before-disable"}, "operator", "operator", "user")
		created <- err
	}()
	waitForLockWaiterOnTable(t, h.DB, "delivery_product_versions", 8*time.Second)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	err = <-created
	if err == nil || countProjectAudit(t, h.DB, h.EnvID, "delivery.project.create") != 0 {
		t.Fatal("concurrently disabled version admitted")
	}
}

// Freeze a reader after the project header and publish a replan while it
// waits. Either snapshot is usable; a header from one with the other's
// targets or waivers could offer an action against the wrong attempt.
// 先让读事务读到工程头，再在读取明细前提交并发变更。
func projectAcrossUpdate(t *testing.T, h *sampleproduct.ClusterHarness, id, update string) (workflow.Project, workflow.Project) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	writer, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	if _, err = writer.ExecContext(ctx, "LOCK TABLE delivery_v2_plan_items IN ACCESS EXCLUSIVE MODE; "+update); err != nil {
		t.Fatal(err)
	}
	type result struct {
		p   workflow.Project
		err error
	}
	read := func() result { p, err := h.Server.Workflows.GetProject(ctx, h.EnvID, id); return result{p, err} }
	first := make(chan result, 1)
	go func() { first <- read() }()
	waitForLockWaiterOnTable(t, h.DB, "delivery_v2_plan_items", 12*time.Second)
	if err := writer.Commit(); err != nil {
		t.Fatal(err)
	}
	before, after := <-first, read()
	if before.err != nil || after.err != nil {
		t.Fatal(before.err, after.err)
	}
	return before.p, after.p
}

func TestDeliveryProjectPrecheckSnapshotPostgres(t *testing.T) {
	f := newPlanRegistry(t, false)
	f.plan(t, "/plan")
	f.stageAdmission(t)
	before, after := projectAcrossUpdate(t, f.h, f.project.ID, `UPDATE delivery_precheck_runs SET created_at=now()-interval '2 days'`)
	id := f.versions[0].ID
	if !before.PrecheckPassed[id] || after.PrecheckPassed[id] || len(after.PrecheckPassed) != len(before.PrecheckPassed) ||
		!slices.Contains(before.AllowedActions, "start") || slices.Contains(after.AllowedActions, "start") {
		t.Errorf("precheck snapshot before=%v after=%v", before.PrecheckPassed, after.PrecheckPassed)
	}
}

func TestDeliveryProjectSnapshotPostgres(t *testing.T) {
	h, _, _ := callbackFixture(t)
	planExec(t, h.DB, `UPDATE delivery_v2_projects SET status='failed',plan_digest='old' WHERE id='p';
    UPDATE delivery_v2_plan_items SET execution_status='failed' WHERE id='i'`)
	before, after := projectAcrossUpdate(t, h, "p", `UPDATE delivery_v2_projects SET status='planned',execution_run_id='',plan_digest='new' WHERE id='p';
        UPDATE delivery_v2_plan_items SET execution_status='pending',execution_id='',execution_step_id='' WHERE id='i'`)
	check := func(p workflow.Project, digest, status, item, run string) {
		t.Helper()
		if len(p.PlanItems) != 1 {
			t.Fatalf("items=%d", len(p.PlanItems))
		}
		it := p.PlanItems[0]
		if p.Status != status || p.PlanDigest != digest || it.ExecutionStatus != item || it.ExecutionID != run || p.ExecutionRunID != run {
			t.Errorf("header=%s/%s/%s item=%s/%s want %s/%s/%s/%s", p.PlanDigest, p.Status, p.ExecutionRunID, it.ExecutionID, it.ExecutionStatus, digest, status, run, item)
		}
	}
	check(before, "old", "failed", "failed", "r")
	check(after, "new", "planned", "pending", "")
}
func TestDeliveryRemovalAtomicPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	svc, ctx := h.Server.Workflows, t.Context()
	confirm := func(id string) error {
		_, err := svc.ConfirmItemRemoved(ctx, h.EnvID, id, workflow.ActionRequest{PlanItemID: id, Reason: "机房下线"}, "tester", "操作员", "user")
		return err
	}
	seed := func(t *testing.T, id string) {
		t.Helper()
		planExec(t, h.DB, `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,current_step,plan_frozen)
 VALUES($1,$2,$1,'sample','upgrade','running','deploy_run',true)`, id, h.EnvID)
		planExec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,service_name,target_key,action,from_version,to_version,to_version_id,artifact_digest,execution_status)
 VALUES($1,$1,$2,'svc',$1,'remove','v1','v1','one','digest','pending_manual_confirm')`, id, h.EnvID)
		planExec(t, h.DB, `INSERT INTO delivery_live_inventory(environment_id,service_name,target_key,product,version,version_id,artifact_digest)
 VALUES($2,'svc',$1,'sample','v1','one','digest')`, id, h.EnvID)
	}
	read := func(t *testing.T, id string, done bool) {
		t.Helper()
		var state, step, item string
		var live, archive, events int
		if err := h.DB.QueryRowContext(ctx, `SELECT p.status,p.current_step,i.execution_status,
 (SELECT count(*) FROM delivery_live_inventory WHERE environment_id=$2 AND target_key=$1),
 (SELECT count(*) FROM delivery_live_inventory_events WHERE environment_id=$2 AND target_key=$1 AND source_kind='delivery_remove'),
 (SELECT count(*) FROM delivery_v2_events WHERE environment_id=$2 AND project_id=$1 AND event_type='item.removed_confirmed')
 FROM delivery_v2_projects p JOIN delivery_v2_plan_items i ON p.id=i.project_id WHERE p.id=$1 AND p.environment_id=$2`, id, h.EnvID).Scan(&state, &step, &item, &live, &archive, &events); err != nil {
			t.Fatal(err)
		}
		var audit int
		if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM audit_env_events
 WHERE environment_id=$1 AND resource_id=$2 AND action='delivery.item.confirm_removed'`, h.EnvID, id).Scan(&audit); err != nil {
			t.Fatal(err)
		}
		if done {
			if state != workflow.StatusPendingAcceptance || step != "verify" || item != "succeeded" || live != 0 || archive != 1 || events != 1 || audit != 1 {
				t.Fatalf("incomplete confirmation: %s/%s/%s live=%d archive=%d events=%d audit=%d", state, step, item, live, archive, events, audit)
			}
		} else if state != workflow.StatusRunning || step != "deploy_run" || item != workflow.ExecStatusPendingManualConfirm || live != 1 || archive != 0 || events != 0 || audit != 0 {
			t.Fatalf("partial removal: %s/%s/%s live=%d archive=%d events=%d audit=%d", state, step, item, live, archive, events, audit)
		}
	}
	for _, tc := range []struct{ op, table string }{
		{"UPDATE", "delivery_v2_plan_items"}, {"INSERT", "delivery_live_inventory_events"}, {"DELETE", "delivery_live_inventory"},
		{"UPDATE", "delivery_v2_projects"}, {"INSERT", "delivery_v2_events"}, {"INSERT", "audit_env_events"},
	} {
		t.Run(tc.table, func(t *testing.T) {
			seed(t, tc.table)
			defer omitProjectWrite(t, h.DB, tc.op, tc.table)()
			if err := confirm(tc.table); err == nil {
				t.Error("accepted suppressed write")
			}
			read(t, tc.table, false)
		})
	}
	t.Run("foreign item", func(t *testing.T) {
		seed(t, "foreign")
		planExec(t, h.DB, "UPDATE delivery_v2_plan_items SET environment_id='other' WHERE id='foreign'")
		if err := confirm("foreign"); err == nil {
			t.Error("accepted another environment's item")
		}
		read(t, "foreign", false)
	})
	t.Run("stale confirmation", func(t *testing.T) {
		const id = "manual"
		seed(t, id)
		planExec(t, h.DB, "UPDATE delivery_v2_plan_items SET attempt_count=2 WHERE id=$1", id)
		path := "/api/v1/environments/" + h.EnvID + "/delivery/projects/" + id + "/actions/confirm-removed"
		for field, value := range map[string]any{"stepKey": "verify", "expectedExecutionRunId": "old", "expectedVerifyRunId": "old", "expectedAttemptCount": 0} {
			resp := h.DoRaw(http.MethodPost, path, map[string]any{"planItemId": id, field: value}, nil)
			resp.Body.Close()
			if resp.StatusCode != http.StatusConflict {
				t.Errorf("stale %s got %d", field, resp.StatusCode)
			}
			read(t, id, false)
		}
		body := map[string]any{"planItemId": id, "stepKey": "deploy_run", "expectedExecutionRunId": "", "expectedVerifyRunId": "", "expectedAttemptCount": 2}
		for range 2 {
			resp := h.DoRaw(http.MethodPost, path, body, nil)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("matching snapshot got %d", resp.StatusCode)
			}
			read(t, id, true)
		}
	})
	t.Run("replay", func(t *testing.T) {
		seed(t, "replay")
		for range 2 {
			if err := confirm("replay"); err != nil {
				t.Fatal(err)
			}
			read(t, "replay", true)
		}
	})
}

func TestDeliveryWaiverAtomicPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx, svc := t.Context(), h.Server.Workflows
	seed := func(t *testing.T, id, execution, check string) {
		t.Helper()
		planExec(t, h.DB, `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,current_step)
 VALUES($1,$2,$1,'sample','deploy','failed','deploy_run')`, id, h.EnvID)
		planExec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,service_name,target_key,action,execution_status,check_status)
 VALUES($1,$1,$2,'svc','node','install',$3,$4)`, id, h.EnvID, execution, check)
	}
	apply := func(id, mode, reason string) error {
		_, err := svc.SkipOrWaiveItem(ctx, h.EnvID, id, mode, workflow.ActionRequest{PlanItemID: id, Reason: reason}, "tester", "操作员", "user")
		return err
	}
	read := func(t *testing.T, id, mode string, done bool) {
		t.Helper()
		var waived bool
		var reason string
		var waivers, events, audits int
		if err := h.DB.QueryRowContext(ctx, `SELECT waived,waive_reason,
 (SELECT count(*) FROM delivery_v2_step_waivers WHERE project_id=$1 AND environment_id=$2 AND plan_item_id=$1),
 (SELECT count(*) FROM delivery_v2_events WHERE project_id=$1 AND environment_id=$2 AND event_type='item.'||$3),
 (SELECT count(*) FROM audit_env_events WHERE environment_id=$2 AND resource_id=$1 AND action='delivery.item.'||$3)
 FROM delivery_v2_plan_items WHERE id=$1`, id, h.EnvID, mode).Scan(&waived, &reason, &waivers, &events, &audits); err != nil {
			t.Fatal(err)
		}
		want, wantReason := 0, ""
		if done {
			want, wantReason = 1, "首次说明"
		}
		if waived != done || reason != wantReason || waivers != want || events != want || audits != want {
			t.Fatalf("waived=%t reason=%q waivers=%d events=%d audits=%d want=%d", waived, reason, waivers, events, audits, want)
		}
	}
	for _, mode := range []string{"skip", "waive"} {
		for _, tc := range []struct{ op, table string }{
			{"UPDATE", "delivery_v2_plan_items"}, {"INSERT", "delivery_v2_step_waivers"}, {"INSERT", "delivery_v2_events"}, {"INSERT", "audit_env_events"},
		} {
			id := mode + tc.table
			t.Run(id, func(t *testing.T) {
				seed(t, id, "failed", "pending")
				defer omitProjectWrite(t, h.DB, tc.op, tc.table)()
				if err := apply(id, mode, "首次说明"); err == nil {
					t.Error("accepted suppressed write")
				}
				read(t, id, mode, false)
			})
		}
		for _, state := range []string{"execution", "check", "foreign"} {
			if mode == "skip" && state == "check" {
				continue
			}
			id := mode + state
			t.Run(id, func(t *testing.T) {
				if state == "check" {
					seed(t, id, "succeeded", "failed")
				} else {
					seed(t, id, "failed", "pending")
				}
				if state == "foreign" {
					planExec(t, h.DB, "UPDATE delivery_v2_plan_items SET environment_id='other' WHERE id=$1", id)
					if err := apply(id, mode, "首次说明"); err == nil {
						t.Error("accepted another environment's item")
					}
					read(t, id, mode, false)
					return
				}
				path := "/api/v1/environments/" + h.EnvID + "/delivery/projects/" + id + "/actions/" + mode
				for _, field := range []string{"stepKey", "expectedExecutionRunId", "expectedVerifyRunId"} {
					resp := h.DoRaw(http.MethodPost, path, map[string]string{"planItemId": id, field: "stale"}, nil)
					resp.Body.Close()
					if resp.StatusCode != http.StatusConflict {
						t.Fatalf("stale %s got %d", field, resp.StatusCode)
					}
					read(t, id, mode, false)
				}
				planExec(t, h.DB, "UPDATE delivery_v2_plan_items SET attempt_count=2 WHERE id=$1", id)
				body := map[string]any{"planItemId": id, "reason": "首次说明", "stepKey": "deploy_run", "expectedExecutionRunId": "", "expectedVerifyRunId": ""}
				for _, old := range []int{0, 1} {
					body["expectedAttemptCount"] = old
					resp := h.DoRaw(http.MethodPost, path, body, nil)
					resp.Body.Close()
					if resp.StatusCode != http.StatusConflict {
						t.Fatalf("same run, stale attempt %d got %d", old, resp.StatusCode)
					}
					read(t, id, mode, false)
				}
				body["expectedAttemptCount"] = 2
				h.API(http.MethodPost, path, body, http.StatusOK, nil)
				read(t, id, mode, true)
				if err := apply(id, mode, "重放不能覆盖"); err != nil {
					t.Fatal(err)
				}
				read(t, id, mode, true)
			})
		}
	}
}

func TestDeliverySkipDependenciesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx, svc := t.Context(), h.Server.Workflows
	// Store the chain in reverse order. A second target of the same service
	// must carry the same warning, but only one service name is returned.
	planExec(t, h.DB, `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,current_step)
 VALUES('p',$1,'test','sample','deploy','planned','plan')`, h.EnvID)
	planExec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,seq,service_name,target_key,action,depends_on,reason)
 SELECT 'item-'||n,'p',$1,240-n,'svc-'||n,'node-'||n,'install',ARRAY['svc-'||(n-1)],'原提示'
 FROM generate_series(0,240)n`, h.EnvID)
	planExec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,seq,service_name,target_key,action,depends_on,reason)
 VALUES('dup','p',$1,241,'svc-1','node-x','install',ARRAY['svc-0'],''),
 ('other','p',$1,242,'isolated','node','install','{}',''),
 ('foreign','p','other',243,'foreign','node','install',ARRAY['svc-0'],'')`, h.EnvID)
	apply := func() (workflow.Project, error) {
		return svc.SkipOrWaiveItem(ctx, h.EnvID, "p", "skip", workflow.ActionRequest{PlanItemID: "item-0", Reason: "已确认"}, "tester", "操作员", "user")
	}
	planExec(t, h.DB, `CREATE FUNCTION omit_dependent() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF NEW.id='item-200' THEN RETURN NULL; END IF; RETURN NEW; END $$;
 CREATE TRIGGER omit_dependent BEFORE UPDATE ON delivery_v2_plan_items FOR EACH ROW EXECUTE FUNCTION omit_dependent()`)
	if _, err := apply(); err == nil {
		t.Fatal("accepted a missing dependency warning")
	}
	var changed int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_v2_plan_items WHERE waived OR reason LIKE '%依赖%'`).Scan(&changed); err != nil || changed != 0 {
		t.Fatalf("changed=%d err=%v", changed, err)
	}
	planExec(t, h.DB, "DROP TRIGGER omit_dependent ON delivery_v2_plan_items")
	trackReceiptWrites(t, h.DB)
	project, err := apply()
	if err != nil {
		t.Fatal(err)
	}
	names := project.AffectedDownstreamServices
	if len(names) != 240 || names[0] != "svc-240" || names[239] != "svc-1" {
		t.Fatalf("services=%d, expected 240 in plan order", len(names))
	}
	if _, err := apply(); err != nil {
		t.Fatal(err)
	}
	var ok bool
	if err := h.DB.QueryRowContext(ctx, `SELECT
 (SELECT count(*)=240 FROM delivery_v2_plan_items WHERE reason='原提示；依赖的服务已跳过（svc-0）') AND
 (SELECT reason='依赖的服务已跳过（svc-0）' FROM delivery_v2_plan_items WHERE id='dup') AND
 (SELECT bool_and(reason='') FROM delivery_v2_plan_items WHERE id IN ('other','foreign')) AND
 (SELECT sum(n)=242 AND count(*)<=2 FROM receipt_writes WHERE name='delivery_v2_plan_items') AND
 (SELECT count(*)=1 AND bool_and(jsonb_array_length(payload->'affectedDownstreamServices')=240)
 FROM delivery_v2_events WHERE event_type='item.skip' AND project_id='p')`).Scan(&ok); err != nil || !ok {
		t.Fatalf("warnings, write count or event mismatch: ok=%t err=%v", ok, err)
	}
}

func TestDeliverySkipEligibilityPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx, svc := t.Context(), h.Server.Workflows
	id, path := readyAcceptance(t, h, "跳过状态")
	planExec(t, h.DB, "UPDATE delivery_v2_projects SET scenario='deploy',current_step='deploy_run' WHERE id=$1", id)
	for _, tc := range []struct {
		project, status string
		waived, want    bool
	}{
		{"planned", "pending", false, true},
		{"stopped", "cancelled", false, true},
		{"stopped", "canceled", false, false},
		{"stopped", "success", false, false},
		{"stopped", "succeeded", false, false},
		{"stopped", "pending", false, true},
		{"failed", "pending", false, true},
		{"failed", "cancelled", false, true},
		{"stopped", "cancelled", true, false},
		{"failed", "failed", false, true},
		{"failed", "failed", true, false},
		{"pending_acceptance", "succeeded", false, false},
		{"running", "pending", false, false},
		{"stopped", "manual_intervention", false, false},
		{"failed", "unconfirmed", false, false},
	} {
		t.Run(tc.project+"/"+tc.status, func(t *testing.T) {
			planExec(t, h.DB, "UPDATE delivery_v2_projects SET status=$2 WHERE id=$1", id, tc.project)
			planExec(t, h.DB, "UPDATE delivery_v2_plan_items SET action='install',execution_status=$2,waived=$3,check_status='pending' WHERE id=$1", id, tc.status, tc.waived)
			p, err := svc.GetProject(ctx, h.EnvID, id)
			if err != nil {
				t.Fatal(err)
			}
			if slices.Contains(p.AllowedActions, "skip") != tc.want {
				t.Errorf("skip want=%t got actions=%v", tc.want, p.AllowedActions)
			}
			if slices.Contains(p.AllowedActions, "waive") != (tc.status == "failed" && !tc.waived) {
				t.Errorf("wrong waive action for %s: %v", tc.status, p.AllowedActions)
			}
			retry := (tc.project == "failed" || tc.project == "stopped") && tc.want
			if slices.Contains(p.AllowedActions, "retry") != retry {
				t.Errorf("retry want=%t got actions=%v", retry, p.AllowedActions)
			}
			if p.PlanItems[0].ExecutionStatus != tc.status {
				t.Errorf("unexpected status conversion: %q => %q", tc.status, p.PlanItems[0].ExecutionStatus)
			}
			if tc.status == "canceled" || tc.status == "success" {
				if p.Summary.SucceededItems != 0 || p.Summary.CancelledItems != 0 || p.Summary.CanAccept {
					t.Errorf("unknown status counted as a final result: %+v", p.Summary)
				}
			}
			if tc.status == "cancelled" && !tc.waived {
				if p.PlanItems[0].ExecutionStatus != "cancelled" || p.Summary.FailedItems != 0 || p.Summary.CancelledItems != 1 ||
					p.Summary.CanAccept || !strings.Contains(p.Summary.AcceptBlocker, "已取消") || strings.Contains(p.Summary.AcceptBlocker, "豁免") {
					t.Errorf("cancelled item cannot be treated as failed or waivable: %+v", p.Summary)
				}
				for _, key := range []string{"execute", "deploy_run"} {
					step := findNode(p.StepTree, key)
					if step == nil || step.Status != workflow.StepStatusBlocked || !strings.Contains(step.GateReason, "已取消") || strings.Contains(step.GateReason, "失败") || strings.Contains(step.GateReason, "豁免") {
						t.Errorf("%s: misleading cancellation status %+v", key, step)
					}
				}
			}
			want := http.StatusConflict
			if tc.want {
				want = http.StatusOK
			}
			resp := h.DoRaw(http.MethodPost, path+"/actions/skip", map[string]string{"planItemId": id}, nil)
			resp.Body.Close()
			if resp.StatusCode != want {
				t.Errorf("skip command status=%d want=%d", resp.StatusCode, want)
			}
		})
	}
}

func seedAdvance(t *testing.T, h *sampleproduct.ClusterHarness, id, scenario, step string) string {
	t.Helper()
	planExec(t, h.DB, `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,current_step,plan_digest)
 VALUES ($1,$2,$1,'sample',$3,'planned',$4,'plan')`, id, h.EnvID, scenario, step)
	planExec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,service_name,target_key,action,execution_status,check_status,to_version_id,to_version)
 VALUES ($1,$1,$2,'web','host:'||$1,'check','skipped','passed','no-checks','1.1')`, id, h.EnvID)
	return "/api/v1/environments/" + h.EnvID + "/delivery/projects/" + id + "/actions/next"
}

func TestDeliveryAdvancePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedCheckVersion(t, h)
	for _, table := range []string{"delivery_v2_projects", "delivery_v2_events", "audit_env_events"} {
		t.Run(table, func(t *testing.T) {
			path := seedAdvance(t, h, table, workflow.ScenarioDeploy, "scene_confirm")
			op := "INSERT"
			if table == "delivery_v2_projects" {
				op = "UPDATE"
			}
			defer omitProjectWrite(t, h.DB, op, table)()
			before := planState(t, h)
			resp := h.DoRaw(http.MethodPost, path, map[string]string{}, nil)
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusInternalServerError || before != planState(t, h) {
				t.Errorf("omitted %s: http=%d changed=%t", table, resp.StatusCode, before != planState(t, h))
			}
		})
	}
	for _, tc := range []struct {
		id, scenario, step, expect, next string
		code                             int
	}{
		{"deploy", workflow.ScenarioDeploy, "scene_confirm", "", "prepare", 200},
		{"dial", workflow.ScenarioDialingTest, "scene_confirm", "scene_confirm", "execute", 200},
		{"verify", workflow.ScenarioDeploy, "verify", "execute", "accept", 200},
		{"dialing", workflow.ScenarioDialingTest, "execute", "execute", "accept", 200},
		{"dialing-verify", workflow.ScenarioDialingTest, "verify", "execute", "", 409},
		{"dialing-deploy", workflow.ScenarioDialingTest, "deploy_run", "execute", "", 409},
		{"prepare-child", workflow.ScenarioDeploy, "precheck", "prepare", "", 422},
		{"upgrade-child", workflow.ScenarioUpgrade, "deploy_run", "deploy_run", "accept", 200},
		{"sibling", workflow.ScenarioUpgrade, "deploy_run", "verify", "", 409},
		{"missing", workflow.ScenarioDialingTest, "execute", "execute", "", 422},
		{"deploy-missing", workflow.ScenarioDeploy, "verify", "verify", "", 422},
		{"live", workflow.ScenarioDialingTest, "execute", "execute", "", 409},
		{"blocked", workflow.ScenarioDeploy, "prepare", "", "", 422},
		{"stale", workflow.ScenarioDeploy, "scene_confirm", "prepare", "", 409},
		{"unknown", workflow.ScenarioDeploy, "old-step", "", "", 409},
		{"last", workflow.ScenarioDialingTest, "accept", "", "", 409},
	} {
		t.Run(tc.id, func(t *testing.T) {
			path := seedAdvance(t, h, tc.id, tc.scenario, tc.step)
			if tc.id == "deploy" {
				planExec(t, h.DB, `UPDATE delivery_v2_projects SET target_version_id='no-checks',target_version='1.1' WHERE id=$1`, tc.id)
			}
			if tc.id == "deploy-missing" {
				planExec(t, h.DB, "UPDATE delivery_v2_projects SET plan_frozen=true WHERE id=$1", tc.id)
			}
			if tc.id == "live" || tc.id == "missing" {
				if tc.id == "live" {
					// Satisfy the snapshot gate before exercising the terminal run lock.
					p, err := h.Server.Workflows.VerifyProject(t.Context(), h.EnvID, tc.id, "tester", "核对人", "user")
					if err != nil || p.ParamSnapshotID == "" {
						t.Fatal("no frozen verification input", err)
					}
				}
				planExec(t, h.DB, "UPDATE delivery_v2_projects SET current_step='execute',verify_run_id=$1 WHERE id=$1", tc.id)
				planExec(t, h.DB, "INSERT INTO exec_runs(id,environment_id,source_ref,kind,status) VALUES($1,$2,$1,'delivery_verify','running')", tc.id, h.EnvID)
			}
			var detail workflow.Project
			h.API(http.MethodGet, strings.TrimSuffix(path, "/actions/next"), nil, 200, &detail)
			// A stale step sent by a caller does not disable the current action.
			if want := tc.code == 200 || tc.id == "stale" || tc.id == "sibling"; slices.Contains(detail.AllowedActions, "next") != want {
				t.Errorf("step=%s actions=%v want next=%t", detail.CurrentStep, detail.AllowedActions, want)
			}
			if tc.id == "live" {
				for _, key := range []string{"verify", "accept", "abandon", "start", "retry", "replan"} {
					if slices.Contains(detail.AllowedActions, key) {
						t.Errorf("unsettled verification still offers %s", key)
					}
				}
				if detail.Summary.CanAccept || detail.Summary.AcceptBlocker == "" {
					t.Error("missing acceptance blocker for active verification")
				}
			}
			before := planState(t, h)
			req := map[string]string{}
			if tc.expect != "" {
				req["stepKey"] = tc.expect
			}
			if tc.code != 200 {
				resp := h.DoRaw(http.MethodPost, path, req, nil)
				defer resp.Body.Close()
				if resp.StatusCode != tc.code || before != planState(t, h) {
					t.Errorf("http=%d want=%d changed=%t", resp.StatusCode, tc.code, before != planState(t, h))
				}
				return
			}
			var out workflow.Project
			h.API(http.MethodPost, path, req, tc.code, &out)
			if tc.id == "deploy" {
				var fresh workflow.Project
				h.API(http.MethodGet, strings.TrimSuffix(path, "/actions/next"), nil, 200, &fresh)
				if !maps.Equal(fresh.PrecheckPassed, map[string]bool{"no-checks": false}) || !maps.Equal(fresh.PrecheckPassed, out.PrecheckPassed) {
					t.Errorf("next and detail precheck differ: next=%v detail=%v", out.PrecheckPassed, fresh.PrecheckPassed)
				}
			}
			var events, audits int
			err := h.DB.QueryRowContext(t.Context(), `SELECT
 (SELECT count(*) FROM delivery_v2_events WHERE environment_id=$1 AND project_id=$2 AND event_type='step.advanced' AND step_key=$3),
 (SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND resource_id=$2 AND action='delivery.project.next')`,
				h.EnvID, tc.id, tc.next).Scan(&events, &audits)
			if err != nil || events != 1 || audits != 1 || out.CurrentStep != tc.next {
				t.Errorf("step=%s want=%s events=%d audits=%d err=%v", out.CurrentStep, tc.next, events, audits, err)
			}
		})
	}
}

// Two writers can leave the step key unchanged while invalidating the
// evidence that allowed a transition. Freeze the writer at the row lock.
func TestDeliveryAdvanceConcurrentPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedCheckVersion(t, h)
	for _, tc := range []struct{ id, query string }{
		{"status", "UPDATE delivery_v2_projects SET status='verifying' WHERE id=$1"},
		{"review", "UPDATE delivery_v2_plan_items SET check_status='failed' WHERE id=$1"},
		{"replace", "UPDATE delivery_v2_plan_items SET id='replacement' WHERE id=$1"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			path := seedAdvance(t, h, tc.id, workflow.ScenarioDialingTest, "execute")
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			tx, err := h.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err = tx.ExecContext(ctx, `SELECT id FROM delivery_v2_projects WHERE id=$1 FOR UPDATE`, tc.id); err != nil {
				t.Fatal(err)
			}
			done := make(chan int, 1)
			go func() {
				resp := h.DoRaw(http.MethodPost, path, map[string]string{}, nil)
				resp.Body.Close()
				done <- resp.StatusCode
			}()
			waitForLockWaiterOnTable(t, h.DB, "delivery_v2_projects", 8*time.Second)
			if _, err = tx.ExecContext(ctx, tc.query, tc.id); err != nil {
				t.Fatal(err)
			}
			if err = tx.Commit(); err != nil {
				t.Fatal(err)
			}
			select {
			case code := <-done:
				if code != http.StatusConflict {
					t.Errorf("changed gate: http=%d", code)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			var step string
			var events int
			err = h.DB.QueryRowContext(ctx, `SELECT current_step,(SELECT count(*) FROM delivery_v2_events WHERE project_id=$1)
 FROM delivery_v2_projects WHERE id=$1`, tc.id).Scan(&step, &events)
			if err != nil || step != "execute" || events != 0 || countProjectAudit(t, h.DB, h.EnvID, "delivery.project.next") != 0 {
				t.Errorf("stale advance changed step=%s events=%d err=%v", step, events, err)
			}
		})
	}
}

func TestDeliveryPlanSpecDigest(t *testing.T) {
	digest := func(spec map[string]string) string {
		return workflow.ComputePlanDigest("sample", workflow.ScenarioDeploy, "v1", []workflow.PlanItem{{
			PlanInput: workflow.PlanInput{
				ServiceName: "api",
				TargetKey:   "node-1",
				Seq:         1,
				Spec:        spec,
			},
		}})
	}
	empty := digest(map[string]string{})
	if digest(nil) != empty {
		t.Error("omitting an empty spec on the wire changed the stored digest")
	}
	if digest(map[string]string{"cpu": "1"}) == empty || digest(map[string]string{"cpu": "1"}) == digest(map[string]string{"cpu": "2"}) {
		t.Error("changing an effective resource spec must change the plan digest")
	}
}

func TestDeliveryPlanInputs(t *testing.T) {
	var it workflow.PlanItem
	it.ServiceName, it.TargetKey, it.Action = "api", "host", "install"
	it.DependsOn = []string{"api-db", "config"}
	it.ArtifactRef, it.ScriptName = "app", "setup"
	digest := func(item workflow.PlanItem) string {
		return workflow.ComputePlanDigest("erp", workflow.ScenarioDeploy, "v1", []workflow.PlanItem{item})
	}
	want := digest(it)
	for name, edit := range map[string]func(*workflow.PlanItem){
		"dependencies": func(x *workflow.PlanItem) { x.DependsOn = []string{"api-db"} },
		"script":       func(x *workflow.PlanItem) { x.ScriptName = "other" },
		"artifact":     func(x *workflow.PlanItem) { x.ArtifactRef = "worker" },
		"reinstall":    func(x *workflow.PlanItem) { x.Reinstall = true },
	} {
		changed := it
		edit(&changed)
		if digest(changed) == want {
			t.Errorf("plan did not reflect changed %s", name)
		}
	}
	it.ExecutionStatus, it.TemplateVersion, it.Reason = "succeeded", "display", "report"
	it.DependsOn = []string{"config", "api-db"}
	if digest(it) != want || it.DependsOn[0] != "config" {
		t.Error("a receipt, display metadata or dependency ordering changed the plan or input")
	}
}

// A broken live manifest must not silently turn into a generic host service.
func TestPlanVersionReadFailurePostgres(t *testing.T) {
	f := newPlanRegistry(t, false)
	f.plan(t, "/plan")
	planExec(t, f.h.DB, "UPDATE delivery_version_services SET checks='{}' WHERE version_id=$1", f.versions[2].ID)
	f.expectRollback(t, "/actions/replan", nil, 500)
}

func TestDeliveryPlanPersistencePostgres(t *testing.T) {
	f := newPlanRegistry(t, false)
	h := f.h
	f.plan(t, "/plan")
	planExec(t, h.DB, `CREATE FUNCTION omit_plan_row() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RETURN NULL; END $$`)
	for _, action := range []string{"/plan", "/actions/replan"} {
		for _, tc := range []struct{ name, trigger, table string }{
			{"item", "INSERT ON delivery_v2_plan_items FOR EACH ROW WHEN (NEW.seq=2)", "delivery_v2_plan_items"},
			{"project", "UPDATE OF plan_digest ON delivery_v2_projects FOR EACH ROW", "delivery_v2_projects"},
			{"deletion", "DELETE ON delivery_v2_plan_items FOR EACH ROW WHEN (OLD.target_key='obsolete')", "delivery_v2_plan_items"},
		} {
			t.Run(action+"/"+tc.name, func(t *testing.T) {
				if tc.name == "deletion" {
					// A missing delete must be detected even when there is no
					// unique-key conflict with the replacement items.
					planExec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,environment_id,project_id,seq,service_name,target_key,action)
 VALUES('obsolete',$1,$2,99,'old','obsolete','skip')`, h.EnvID, f.project.ID)
					defer planExec(t, h.DB, "DELETE FROM delivery_v2_plan_items WHERE project_id=$1 AND id='obsolete'", f.project.ID)
				}
				planExec(t, h.DB, "CREATE TRIGGER omit_plan BEFORE "+tc.trigger+" EXECUTE FUNCTION omit_plan_row()")
				defer planExec(t, h.DB, "DROP TRIGGER omit_plan ON "+tc.table)
				f.expectRollback(t, action, nil, 500)
			})
		}
	}
	planExec(t, h.DB, `INSERT INTO delivery_live_inventory
 (environment_id,product,service_name,target_key,target_kind,version,version_id,previous_version,previous_version_id)
 SELECT environment_id,product,service_name,'bulk-'||n||E'\\t组',target_kind,version,version_id,previous_version,previous_version_id
 FROM delivery_live_inventory CROSS JOIN generate_series(1,62) n WHERE environment_id=$1 AND target_key='lab-a'`, h.EnvID)
	planExec(t, h.DB, `CREATE TABLE plan_statement_count(n int);
 CREATE FUNCTION count_plan_writes() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN INSERT INTO plan_statement_count VALUES(1); RETURN NULL; END $$;
 CREATE TRIGGER count_plan AFTER INSERT ON delivery_v2_plan_items FOR EACH STATEMENT EXECUTE FUNCTION count_plan_writes()`)
	for i, action := range []string{"/plan", "/actions/replan"} {
		var saved workflow.DeliveryPlan
		h.API("POST", f.path+action, map[string]any{}, 200, &saved)
		stored, err := h.Server.Workflows.GetPlan(t.Context(), h.EnvID, f.project.ID)
		if err != nil || len(stored.Items) != 64 || len(saved.Items) != 64 || saved.PlanDigest != workflow.ComputePlanDigest(stored.Product, stored.Scenario, stored.TargetVersionID, stored.Items) {
			t.Fatalf("saved=%d stored=%d err=%v", len(saved.Items), len(stored.Items), err)
		}
		for j, it := range stored.Items {
			if it.ID != saved.Items[j].ID || it.TargetKey != saved.Items[j].TargetKey || it.Seq != j+1 || it.ScriptName != saved.Items[j].ScriptName {
				t.Fatalf("row %d did not survive persistence", j)
			}
		}
		var count int
		if err := h.DB.QueryRowContext(t.Context(), "SELECT count(*) FROM plan_statement_count").Scan(&count); err != nil || count != i+1 {
			t.Errorf("insert statements=%d want=%d err=%v", count, i+1, err)
		}
	}
}

// A concurrent replan must not mix an old digest with replacement rows.
func TestDeliveryPlanReadSnapshotPostgres(t *testing.T) {
	h, _, _ := callbackFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	svc := h.Server.Workflows
	planExec(t, h.DB, "UPDATE delivery_v2_projects SET plan_digest='old' WHERE id='p'")
	writer, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	if _, err := writer.ExecContext(ctx, `LOCK TABLE delivery_v2_plan_items IN ACCESS EXCLUSIVE MODE;
 UPDATE delivery_v2_projects SET plan_digest='new',plan_frozen=true WHERE id='p';
 UPDATE delivery_v2_plan_items SET service_name='replacement' WHERE id='i'`); err != nil {
		t.Fatal(err)
	}
	type result struct {
		p   workflow.DeliveryPlan
		err error
	}
	done := make(chan result, 1)
	go func() {
		p, err := svc.GetPlan(ctx, h.EnvID, "p")
		done <- result{p, err}
	}()
	waitForLockWaiterOnTable(t, h.DB, "delivery_v2_plan_items", 8*time.Second)
	if err := writer.Commit(); err != nil {
		t.Fatal(err)
	}
	check := func(p workflow.DeliveryPlan, err error, digest, service string, frozen bool) {
		t.Helper()
		if err != nil || len(p.Items) != 1 {
			t.Fatalf("items=%d err=%v", len(p.Items), err)
		}
		if p.PlanDigest != digest || p.Frozen != frozen || p.Items[0].ServiceName != service {
			t.Errorf("digest=%s frozen=%t service=%s, want %s/%t/%s", p.PlanDigest, p.Frozen, p.Items[0].ServiceName, digest, frozen, service)
		}
	}
	before := <-done
	check(before.p, before.err, "old", "svc", false)
	after, err := svc.GetPlan(ctx, h.EnvID, "p")
	check(after, err, "new", "replacement", true)
}

// The parameter gate in a project only depends on declared and saved values.
// In particular, it must never open a second environment connection to look
// for optional form suggestions during a detail read or step transition.
func TestDeliveryProjectParameterReadinessPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx := t.Context()
	svc := *h.Server.Workflows
	siteSvc := *svc.SiteService
	svc.SiteService = &siteSvc
	id, _ := readyAcceptance(t, h, "参数只读")
	planExec(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256)
 VALUES ('readiness','sample','1.0.0','fixture'), ('another','other','1.0','fixture')`)
	planExec(t, h.DB, `INSERT INTO delivery_version_params(id,version_id,param_key,param_type,required,default_value)
 VALUES ('count','readiness','COUNT','integer',true,'2'),('optional','readiness','REGION','string',false,'')`)
	planExec(t, h.DB, `UPDATE delivery_v2_projects SET scenario='deploy',status='planned',current_step='prepare',
 target_version_id='readiness', target_version='1.0.0' WHERE id=$1`, id)
	opens := 0
	siteSvc.OpenEnvDB = func(context.Context, string) (*sql.DB, error) {
		opens++
		return nil, errors.New("unexpected environment lookup")
	}
	h.DB.SetMaxOpenConns(1)
	check := func(valid bool) {
		t.Helper()
		p, err := svc.GetProject(ctx, h.EnvID, id)
		if err != nil {
			t.Fatal(err)
		}
		step := findNode(p.StepTree, "site_plan_params")
		if step == nil || step.GateSatisfied != valid || slices.Contains(p.AllowedActions, "start") {
			t.Fatalf("valid=%v step=%+v actions=%v", valid, step, p.AllowedActions)
		}
	}
	check(true)
	planExec(t, h.DB, `INSERT INTO delivery_site_param_values(id,environment_id,product,scope,service_name,param_key,value_text)
 VALUES('invalid',$1,'sample','environment','','COUNT','not an integer')`, h.EnvID)
	check(false)
	planExec(t, h.DB, `UPDATE delivery_site_param_values SET value_text='8' WHERE id='invalid'`)
	check(true)
	planExec(t, h.DB, `UPDATE delivery_site_param_values SET sensitive=true,value_text='sealed:invalid!' WHERE id='invalid'`)
	check(false)
	planExec(t, h.DB, `UPDATE delivery_site_param_values SET sensitive=false,value_text='8' WHERE id='invalid'`)
	planExec(t, h.DB, `UPDATE delivery_v2_projects SET target_version_id='another' WHERE id=$1`, id)
	check(false)
	if opens != 0 {
		t.Errorf("project gate queried form suggestions %d times", opens)
	}
	// The actual planning form still asks for suggestions.
	if _, err := siteSvc.GetSitePlan(ctx, h.EnvID, "sample", "readiness"); err != nil {
		t.Fatal(err)
	}
	if opens != 1 {
		t.Errorf("expected one lookup for the planning form, got %d", opens)
	}
}

func TestDeliveryScopeResetPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	seedCheckVersion(t, h)
	svc, ctx := h.Server.Workflows, t.Context()
	seed := func(t *testing.T) (string, string) {
		t.Helper()
		id, path := prepareVerification(t, h, t.Name(), false)
		planExec(t, h.DB, `UPDATE delivery_v2_projects SET current_step='execute', selected_services=ARRAY['web','worker'], force_reinstall_services=ARRAY['web'] WHERE id=$1`, id)
		return id, strings.TrimSuffix(path, "/actions/verify")
	}
	selection := map[string]any{"selectedServices": []string{"worker"}}
	for _, field := range []string{"selectedServices", "forceReinstallServices"} {
		t.Run(field, func(t *testing.T) {
			id, path := seed(t)
			prior, err := svc.GetProject(ctx, h.EnvID, id)
			if err != nil || prior.ExecutionRevision == "" || len(prior.PlanItems) != 1 || prior.PlanItems[0].ServiceName != "web" {
				t.Fatal("missing planned scope", err)
			}
			change := selection
			if field == "forceReinstallServices" {
				change = map[string]any{"forceReinstallServices": []string{}}
			}
			var saved workflow.Project
			h.API("PATCH", path, change, 200, &saved)
			if saved.PlanDigest != "" || saved.Status != workflow.StatusDraft || saved.CurrentStep != "scene_confirm" ||
				saved.ExecutionRevision != "" || len(saved.PlanItems) != 0 || saved.Summary.CanAccept || !slices.Contains(saved.AllowedActions, "plan") {
				t.Errorf("previous plan remained active: status=%s step=%s items=%d actions=%v", saved.Status, saved.CurrentStep, len(saved.PlanItems), saved.AllowedActions)
			}
			if field == "selectedServices" && !slices.Equal(saved.SelectedServices, []string{"worker"}) ||
				field == "forceReinstallServices" && len(saved.ForceReinstall) != 0 {
				t.Error("updated scope was not saved")
			}
			var preview workflow.DeliveryPlan
			h.API("GET", path+"/plan", nil, 200, &preview)
			if len(preview.Items) != 0 || preview.PlanDigest != "" {
				t.Error("obsolete preview still visible")
			}
			before := planState(t, h)
			for _, action := range []string{"start", "verify", "accept"} {
				if slices.Contains(saved.AllowedActions, action) {
					t.Errorf("saved scope still advertises %s", action)
				}
				resp := h.DoRaw("POST", path+"/actions/"+action, map[string]any{}, nil)
				resp.Body.Close()
				if resp.StatusCode != 409 || before != planState(t, h) {
					t.Fatalf("obsolete plan command %s returned %d or wrote data", action, resp.StatusCode)
				}
			}
			var events int
			if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_v2_events WHERE project_id=$1 AND event_type='plan.invalidated'
 AND step_key='scene_confirm' AND status='draft' AND payload->>'previousPlanDigest'=$2`, id, prior.PlanDigest).Scan(&events); err != nil || events != 1 {
				t.Fatalf("plan invalidation events=%d err=%v", events, err)
			}
		})
	}
	t.Run("same scope", func(t *testing.T) {
		id, path := seed(t)
		first, err := svc.GetProject(ctx, h.EnvID, id)
		if err != nil {
			t.Fatal(err)
		}
		for _, change := range []map[string]any{
			{"description": "说明修订"},
			{"selectedServices": []string{" worker ", "web", "worker"}, "forceReinstallServices": []string{"web"}},
		} {
			var saved workflow.Project
			h.API("PATCH", path, change, 200, &saved)
			if saved.Status != workflow.StatusPlanned || saved.Description != "说明修订" || saved.ExecutionRevision != first.ExecutionRevision ||
				saved.PlanDigest != first.PlanDigest || len(saved.PlanItems) != 1 || saved.PlanItems[0].ID != first.PlanItems[0].ID {
				t.Fatal("equivalent selection invalidated the plan")
			}
		}
	})
	for _, table := range []string{"delivery_v2_plan_items", "delivery_v2_projects", "delivery_v2_events", "audit_env_events"} {
		t.Run(table, func(t *testing.T) {
			_, path := seed(t)
			op := map[string]string{"delivery_v2_plan_items": "DELETE", "delivery_v2_projects": "UPDATE", "delivery_v2_events": "INSERT", "audit_env_events": "INSERT"}[table]
			before := planState(t, h)
			defer omitProjectWrite(t, h.DB, op, table)()
			resp := h.DoRaw("PATCH", path, selection, nil)
			resp.Body.Close()
			if resp.StatusCode != 500 || before != planState(t, h) {
				t.Errorf("suppressed %s write: HTTP=%d", table, resp.StatusCode)
			}
		})
	}
	for _, mode := range []string{"retained", "attempted", "verifying", "verify_failed", "pending_acceptance", "running", "failed", "stopped", "bound"} {
		t.Run(mode, func(t *testing.T) {
			id, path := seed(t)
			switch mode {
			case "retained":
				planExec(t, h.DB, "UPDATE delivery_v2_plan_items SET action='install',execution_status='succeeded' WHERE project_id=$1", id)
			case "attempted":
				planExec(t, h.DB, "UPDATE delivery_v2_plan_items SET attempt_count=1 WHERE project_id=$1", id)
			case "bound":
				planExec(t, h.DB, "UPDATE delivery_v2_projects SET param_snapshot_id='prior' WHERE id=$1", id)
			default:
				planExec(t, h.DB, "UPDATE delivery_v2_projects SET status=$2 WHERE id=$1", id, mode)
			}
			before := planState(t, h)
			resp := h.DoRaw("PATCH", path, selection, nil)
			resp.Body.Close()
			if resp.StatusCode != 409 || before != planState(t, h) {
				t.Errorf("displaced plan evidence in %s: HTTP=%d", mode, resp.StatusCode)
			}
		})
	}
}

func TestDeliveryScopeRebuildPostgres(t *testing.T) {
	f := newPlanRegistry(t, false)
	h := f.h
	plan := makeRegressionPlan(t, h, f.versions[2], "保存后重做调测计划", workflow.ScenarioDialingTest)
	path := "/api/v1/environments/" + h.EnvID + "/delivery/projects/" + plan.ProjectID
	read := func() workflow.Project {
		t.Helper()
		var p workflow.Project
		h.API("GET", path, nil, 200, &p)
		return p
	}
	prior := read()
	if prior.ExecutionRevision == "" || len(prior.PlanItems) != 2 {
		t.Fatal("missing first confirmation")
	}
	// The same effective services can be the default today and an explicit subset tomorrow.
	h.API("PATCH", path, map[string]any{"selectedServices": []string{"lab"}}, 200, nil)
	if draft := read(); draft.Status != workflow.StatusDraft || len(draft.PlanItems) != 0 || draft.PlanDigest != "" {
		t.Fatal("explicit scope did not reset the default plan")
	}
	h.API("POST", path+"/plan", map[string]any{}, 200, nil)
	updated := read()
	if updated.ExecutionRevision == "" || prior.ExecutionRevision == updated.ExecutionRevision || prior.PlanDigest != updated.PlanDigest ||
		len(updated.PlanItems) != 2 || !slices.Equal(updated.SelectedServices, []string{"lab"}) {
		t.Fatal("equivalent plans need distinct confirmations")
	}
	start := func(revision string, code int) {
		t.Helper()
		resp := h.DoRaw("POST", path+"/actions/start", map[string]string{"expectedExecutionRevision": revision}, nil)
		resp.Body.Close()
		if resp.StatusCode != code {
			t.Fatalf("start HTTP %d, want %d", resp.StatusCode, code)
		}
	}
	before := planState(t, h)
	start(prior.ExecutionRevision, 409)
	if before != planState(t, h) {
		t.Fatal("obsolete confirmation changed the plan")
	}
	start(updated.ExecutionRevision, 202)
	if active := read(); !active.PlanFrozen || active.Status != workflow.StatusPendingAcceptance {
		t.Fatal("new scope cannot be started")
	}
}

func TestDeliveryReinstallScopePostgres(t *testing.T) {
	f := newPlanRegistry(t, false)
	h, pv := f.h, f.versions[2]
	planExec(t, h.DB, `UPDATE delivery_live_inventory SET artifact_digest=$2 WHERE environment_id=$1 AND target_key='lab-a'`, h.EnvID, version.ComputeServiceComponentDigests(pv)["lab"].Combined)
	planExec(t, h.DB, `INSERT INTO delivery_site_service_bindings(id,environment_id,product,service_name,hosts)
 VALUES('mixed',$1,$2,'lab',ARRAY['lab-a','lab-c'])`, h.EnvID, pv.Product)
	base := "/api/v1/environments/" + h.EnvID + "/delivery/projects"
	var p workflow.Project
	h.API("POST", base, map[string]any{"name": "指定补丁重装", "product": pv.Product, "scenario": "upgrade", "targetVersionId": pv.ID,
		"selectedServices": []string{"lab"}, "forceReinstallServices": []string{" lab ", "lab"}}, 201, &p)
	path := base + "/" + p.ID
	choices := func(want ...string) {
		t.Helper()
		var got workflow.Project
		h.API("GET", path, nil, 200, &got)
		if !slices.Equal(got.ForceReinstall, want) {
			t.Errorf("saved choices %v want %v", got.ForceReinstall, want)
		}
	}
	plan := func(action string, body map[string]any, forced bool) {
		t.Helper()
		var out workflow.DeliveryPlan
		h.API("POST", path+action, body, 200, &out)
		existing := findPlanItem(t, out.Items, "lab", "lab-a")
		added := findPlanItem(t, out.Items, "lab", "lab-c")
		if added.Reinstall || added.Action != workflow.ActionInstall {
			t.Errorf("new host incorrectly marked for upgrade: action=%s reinstall=%t", added.Action, added.Reinstall)
		}
		if forced {
			choices("lab")
			if existing.Action != workflow.ActionUpgrade || !existing.Reinstall || !slices.Equal(out.ReinstallItems, []string{"lab@lab-a"}) {
				t.Errorf("forced plan: action=%s reinstall=%t targets=%v", existing.Action, existing.Reinstall, out.ReinstallItems)
			}
		} else {
			choices()
			if existing.Action != workflow.ActionSkip || existing.Reinstall || len(out.ReinstallItems) != 0 {
				t.Errorf("stale reinstall: action=%s reinstall=%t targets=%v", existing.Action, existing.Reinstall, out.ReinstallItems)
			}
		}
	}
	choices("lab")
	force := map[string]any{"forceReinstallServices": []string{"lab", " lab "}}
	clear := map[string]any{"forceReinstallServices": []string{}}
	plan("/plan", map[string]any{}, true)
	plan("/plan", clear, false)
	plan("/actions/replan", force, true)
	plan("/actions/replan", map[string]any{}, true)
	plan("/actions/replan", clear, false)
	h.API("PATCH", path, force, 200, nil)
	choices("lab")
	// Removing a service from the selection must not revive its previous
	// forced reinstall if it is selected again later.
	h.API("PATCH", path, map[string]any{"selectedServices": []string{"other"}}, 200, nil)
	choices()
	h.API("PATCH", path, map[string]any{"selectedServices": []string{"lab"}}, 200, nil)
	choices()
	plan("/plan", map[string]any{}, false)
}

func TestDeliveryReinstallValidationPostgres(t *testing.T) {
	f := newPlanRegistry(t, false)
	h := f.h
	p := makeRegressionPlan(t, h, f.versions[2], "重装范围校验", workflow.ScenarioDialingTest, "lab")
	base := "/api/v1/environments/" + h.EnvID + "/delivery/projects"
	path := base + "/" + p.ProjectID
	for _, tc := range []struct{ method, path, raw string }{
		{"POST", base, `{"name":"无效重装","scenario":"dialingTest","product":"plan-synthetic","forceReinstallServices":[" "]}`},
		{"PATCH", path, `{"forceReinstallServices":["  "]}`},
		{"PATCH", path, `{"forceReinstallServices":null}`},
		{"PATCH", path, `{"forceReinstallServices":["lab",null]}`},
		{"PATCH", path, `{"forceReinstallServices":"lab"}`},
		{"PATCH", path, `{"forceReinstallServices":["outside"]}`},
		{"POST", path + "/plan", `{"forceReinstallServices":["outside"]}`},
		{"POST", path + "/actions/replan", `{"forceReinstallServices":["outside"]}`},
	} {
		before := planState(t, h)
		raw := doWFRequest(t, h, tc.method, tc.path, json.RawMessage(tc.raw), 422)
		assertWFFieldErrors(t, raw, "", "forceReinstallServices")
		if planState(t, h) != before {
			t.Fatal("invalid reinstall choice changed project, plan or audit")
		}
	}
}

func TestDeliveryScopeRevisionPostgres(t *testing.T) {
	f := newPlanRegistry(t, false)
	h := f.h
	f.plan(t, "/plan")
	read := func() workflow.Project {
		t.Helper()
		var p workflow.Project
		h.API("GET", f.path, nil, 200, &p)
		return p
	}
	old := read()
	h.API("PATCH", f.path, map[string]any{
		"expectedProjectUpdatedAt": old.UpdatedAt,
		"description":              "另一人已核对",
	}, 200, nil)
	current := read()
	if current.UpdatedAt.Equal(old.UpdatedAt) || current.PlanDigest != old.PlanDigest || current.Description != "另一人已核对" {
		t.Fatal("editing description lost plan or retained stale revision")
	}
	before := planState(t, h)
	for _, tc := range []struct{ suffix, method string }{
		{"", "PATCH"}, {"/plan", "POST"}, {"/actions/plan", "POST"}, {"/actions/replan", "POST"},
	} {
		t.Run(tc.method+tc.suffix, func(t *testing.T) {
			body := map[string]any{"expectedProjectUpdatedAt": old.UpdatedAt, "forceReinstallServices": []string{"lab"}}
			resp := h.DoRaw(tc.method, f.path+tc.suffix, body, nil)
			resp.Body.Close()
			if resp.StatusCode != 409 || before != planState(t, h) {
				t.Fatalf("stale edit accepted or wrote data: status=%d", resp.StatusCode)
			}
			for _, raw := range []string{
				`{"expectedProjectUpdatedAt":null}`,
				`{"expectedProjectUpdatedAt":false}`,
				`{"expectedProjectUpdatedAt":"not-a-time"}`,
				`{"expectedProjectUpdatedAt":"2026-12-27T11:10:30Z","expectedProjectUpdatedAt":"2026-12-27T11:10:30Z"}`,
			} {
				data := doWFRequest(t, h, tc.method, f.path+tc.suffix, json.RawMessage(raw), 422)
				assertWFFieldErrors(t, data, "", "expectedProjectUpdatedAt")
				if planState(t, h) != before {
					t.Fatal("malformed revision caused side effects")
				}
			}
		})
	}
	if t.Failed() {
		return
	}
	for _, suffix := range []string{"/plan", "/actions/replan"} {
		var q workflow.DeliveryPlan
		h.API("POST", f.path+suffix, map[string]any{"expectedProjectUpdatedAt": current.UpdatedAt}, 200, &q)
		next := read()
		if q.PlanDigest == "" || q.PlanDigest != next.PlanDigest || next.UpdatedAt.Equal(current.UpdatedAt) {
			t.Fatal("fresh edit did not advance revision")
		}
		current = next
	}
}

func TestProjectUpgradeSourcePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID
	planExec(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256,status,upgrade_from)
 VALUES('next','erp','2.0','next-sha','ready',ARRAY['1.0'])`)
	planExec(t, h.DB, `INSERT INTO delivery_live_inventory(environment_id,product,service_name,target_key,version,running_replicas)
 VALUES ($1,'erp','erp-api','host','1.5',1),($1,'crm','crm-api','host','1.0',1),($1,'erp','worker','host','1.0',0)`, h.EnvID)
	check := func(want bool) {
		t.Helper()
		var list version.ProductVersionList
		h.API("GET", base+"/product-versions?product=erp", nil, 200, &list)
		if len(list.Items) != 1 || list.Items[0].UpgradeAllowed == nil || *list.Items[0].UpgradeAllowed != want {
			t.Fatalf("expected upgradeAllowed=%v", want)
		}
	}
	check(false)
	body := map[string]string{"name": "升级", "scenario": "upgrade", "targetVersionId": "next"}
	assertWFFieldErrors(t, doWFRequest(t, h, "POST", base+"/delivery/projects", body, 422), "", "targetVersionId")
	planExec(t, h.DB, `UPDATE delivery_live_inventory SET version='1.0' WHERE environment_id=$1 AND service_name='erp-api'`, h.EnvID)
	check(true)
	planExec(t, h.DB, `UPDATE delivery_live_inventory SET version='1.5' WHERE environment_id=$1 AND service_name='erp-api'`, h.EnvID)
	assertWFFieldErrors(t, doWFRequest(t, h, "POST", base+"/delivery/projects", body, 422), "", "targetVersionId")
	planExec(t, h.DB, `UPDATE delivery_live_inventory SET running_replicas=1 WHERE environment_id=$1 AND service_name='worker'`, h.EnvID)
	h.API("POST", base+"/delivery/projects", body, 201, nil)
}

func TestProjectStoredScopePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	planExec(t, h.DB, `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,current_step)
 VALUES('scope',$1,'scope','sample','deploy','draft','scene_confirm')`, h.EnvID)
	planExec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,service_name,target_key,action)
 VALUES('item','scope',$1,'api','node','install')`, h.EnvID)
	for _, field := range []string{"selected_services", "force_reinstall_services", "depends_on", "diff_categories"} {
		table := "delivery_v2_projects"
		if field == "depends_on" || field == "diff_categories" {
			table = "delivery_v2_plan_items"
		}
		for _, bad := range []string{"null", `["api",false]`, "{api,NULL}", "{{api},{worker}}"} {
			if _, err := h.DB.ExecContext(t.Context(), "UPDATE "+table+" SET "+field+"=$1 WHERE environment_id=$2", bad, h.EnvID); err == nil {
				t.Errorf("%s accepted malformed list %s", field, bad)
			}
		}
	}
	for _, value := range []string{"null", "[]", `{"cpu":false}`, `{"memory":null}`} {
		if _, err := h.DB.ExecContext(t.Context(), "UPDATE delivery_v2_plan_items SET spec=$1 WHERE id='item'", value); err == nil {
			t.Errorf("accepted malformed resource spec %s", value)
		}
	}
	if _, err := h.DB.ExecContext(t.Context(), `UPDATE delivery_v2_projects SET selected_services=ARRAY['api'],force_reinstall_services=ARRAY['worker'] WHERE id='scope'`); err == nil {
		t.Fatal("reinstall outside the saved selection accepted")
	}
}
