package site_test

import (
	"context"
	"testing"
	"time"

	"hiops/internal/delivery/site"
)

// The plan has read its parameter values when it reaches the certificates.
// Change an integer between validation and the remaining checks. The new
// value must never be covered by a result that validated the original one.
func TestPrecheckParameterSnapshotPostgres(t *testing.T) {
	h, pv, _ := scopedPrecheckPlan(t)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	s := h.Server.SiteService()
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `LOCK TABLE delivery_site_certificates IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	type result struct {
		run site.PrecheckRun
		err error
	}
	done := make(chan result, 1)
	go func() {
		run, err := s.RunProjectPrecheck(ctx, h.EnvID, pv.ID, "d05-proj", "planner", "planner", "user")
		done <- result{run, err}
	}()
	for {
		var reading bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_locks
 WHERE relation='delivery_site_certificates'::regclass AND mode='AccessShareLock' AND NOT granted)`).Scan(&reading); err != nil {
			t.Fatal(err)
		}
		if reading {
			break
		}
		select {
		case early := <-done:
			t.Fatalf("precheck ended before reading certificates: %v", early.err)
		case <-time.After(10 * time.Millisecond):
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	r, err := tx.ExecContext(ctx, `UPDATE delivery_site_param_values SET value_text='invalid-port', updated_at=now()
 WHERE environment_id=$1 AND product=$2 AND param_key='SERVICE_PORT_BASE'`, h.EnvID, pv.Product)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := r.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("expected one edited parameter: %d, %v", n, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	got := <-done
	if got.err != nil {
		t.Fatal(got.err)
	}
	requireParamStatus := func(run site.PrecheckRun, status string) {
		t.Helper()
		for _, item := range run.Items {
			if item.Category == "params_valid" {
				if item.Status != status {
					t.Fatalf("parameter status=%s want %s", item.Status, status)
				}
				return
			}
		}
		t.Fatal("missing parameter check")
	}
	requireParamStatus(got.run, site.PrecheckPassed)
	if ok, violations := s.CheckServicesPrecheckGate(ctx, h.EnvID, pv.ID, []string{"cfg-core"}); ok || len(violations) == 0 || violations[0].Code != "precheck_stale" {
		t.Errorf("a concurrent parameter edit must invalidate the earlier check, gate=%v stale=%v", ok, len(violations) > 0 && violations[0].Code == "precheck_stale")
	}
	fresh, err := s.RunProjectPrecheck(ctx, h.EnvID, pv.ID, "d05-proj", "planner", "planner", "user")
	if err != nil {
		t.Fatal(err)
	}
	requireParamStatus(fresh, site.PrecheckFailed)
	if fresh.InputDigest == got.run.InputDigest || fresh.GateSatisfied {
		t.Fatal("different inputs shared a precheck digest or invalid parameters were accepted")
	}
}
