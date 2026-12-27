package workflow_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"testing"
	"time"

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
      (SELECT count(*) FROM delivery_v2_projects WHERE env_id=$1),
      (SELECT count(*) FROM delivery_v2_events WHERE env_id=$1 AND event_type='project.created')`, h.EnvID).Scan(&p, &e); err != nil {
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
			if err := h.DB.QueryRowContext(ctx, `SELECT description='' AND selected_services='[]'::jsonb FROM delivery_v2_projects WHERE id=$1`, draft.ID).Scan(&untouched); err != nil {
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

func TestDeliveryProjectLockedEditPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	svc := h.Server.WorkflowService()
	for _, mode := range []string{"preserve selection", "frozen", "abandoned"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			planExec(t, h.DB, `INSERT INTO delivery_v2_projects(id,env_id,name,product,scenario,status,current_step) VALUES ($1,$2,$1,'sample','dialingTest','draft','scene_confirm')`, mode, h.EnvID)
			tx, err := h.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(ctx, `UPDATE delivery_v2_projects SET selected_services='["api"]',plan_frozen=$2,status=CASE WHEN $3 THEN 'abandoned' ELSE 'draft' END WHERE id=$1`, mode, mode == "frozen", mode == "abandoned"); err != nil {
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
			if e := h.DB.QueryRowContext(ctx, `SELECT description,selected_services='["api"]'::jsonb FROM delivery_v2_projects WHERE id=$1`, mode).Scan(&description, &selected); e != nil {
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
