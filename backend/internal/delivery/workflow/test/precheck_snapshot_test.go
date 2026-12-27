package workflow_test

import (
	"context"
	"net/http"
	"testing"
)

// The operator can change parameters after validation but before the project
// lock is acquired. The new values have not passed either rollback precheck.
func TestStartRejectsPostGateParameterEditPostgres(t *testing.T) {
	f := newPlanRegistry(t, false)
	f.plan(t, "/plan")
	f.stageAdmission(t)
	s := f.h.Server.WorkflowService()
	guard := s.VerifyHosts
	defer func() { s.VerifyHosts = guard }()
	s.VerifyHosts = func(ctx context.Context, env string, hosts []string) error {
		if err := guard(ctx, env, hosts); err != nil {
			return err
		}
		_, err := f.h.DB.ExecContext(ctx, `INSERT INTO delivery_site_param_values
 (id,environment_id,product,param_key,value_text) VALUES('edited',$1,$2,'LAB_OPTION','different')`, env, f.project.Product)
		return err
	}
	f.expectRollback(t, "/actions/start", nil, http.StatusUnprocessableEntity)
	var edited bool
	if err := f.h.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM delivery_site_param_values WHERE id='edited')`).Scan(&edited); err != nil || !edited {
		t.Fatalf("expected a committed parameter edit after both prechecks: %v", err)
	}
	s.VerifyHosts = guard
	// A second start must reject the now-stale results too.
	f.expectRollback(t, "/actions/start", nil, http.StatusUnprocessableEntity)
}
