package execution_test

import (
	"errors"
	"slices"
	"testing"

	"hiops/internal/execution"
)

func TestRetrySelectedScopePostgres(t *testing.T) {
	for _, mode := range []string{"by key", "by id", "target already owned", "child still running", "missing target update", "blocked child"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			step := func(key string, deps ...string) execution.StepSpec {
				st := admissionRequest(t, []string{"host-" + key}).Steps[0]
				st.Key = key
				st.DependsOn = deps
				return st
			}
			// Deliberately use reverse topological order. Only root -> child ->
			// leaf can resume. The join still needs the cancelled sibling.
			s, run := failedProbeRun(t, step("leaf", "child"), step("join", "root", "peer"), step("child", "root", "done"),
				step("peer"), step("done"), step("root"))
			retrySQL(t, s, `UPDATE exec_steps SET status=CASE step_key WHEN 'root' THEN 'failed' WHEN 'done' THEN 'succeeded' ELSE 'cancelled' END WHERE run_id=$1`, run.ID)
			retrySQL(t, s, `UPDATE exec_targets t SET status=s.status,external_ref=CASE WHEN s.step_key IN ('peer','child') THEN s.step_key||'-job' ELSE '' END
 FROM exec_steps s WHERE s.id=t.step_id AND s.run_id=$1`, run.ID)
			retrySQL(t, s, `CREATE TABLE retry_updates (name text);
 CREATE FUNCTION count_updates() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN INSERT INTO retry_updates VALUES(TG_TABLE_NAME); RETURN NULL; END $$;
 CREATE TRIGGER count_steps AFTER UPDATE OF status ON exec_steps FOR EACH STATEMENT EXECUTE FUNCTION count_updates();
 CREATE TRIGGER count_targets AFTER UPDATE OF status ON exec_targets FOR EACH STATEMENT EXECUTE FUNCTION count_updates()`)
			if mode == "missing target update" {
				retrySQL(t, s, `CREATE FUNCTION omit_target() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF OLD.target_key='host-leaf' THEN RETURN NULL; END IF; RETURN NEW; END $$;
 CREATE TRIGGER omit_target BEFORE UPDATE ON exec_targets FOR EACH ROW EXECUTE FUNCTION omit_target()`)
			}
			if mode == "target already owned" {
				retrySQL(t, s, "INSERT INTO exec_runs(id,environment_id,kind) VALUES ('another',$1,'template')", run.EnvID)
				tx, err := s.DB.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback()
				if err := execution.AcquireTargetLocksTx(ctx, tx, run.EnvID, "another", []execution.TargetLockKey{{
					ServiceName: run.ServiceName, TargetKey: "host-leaf",
				}}); err != nil {
					t.Fatal(err)
				}
				if err := tx.Commit(); err != nil {
					t.Fatal(err)
				}
			}

			var queried []string
			s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, qHook: func(q execution.QueryRequest) (execution.QueryResult, error) {
				queried = append(queried, q.ExternalRef)
				return execution.QueryResult{Done: mode != "child still running", Status: execution.StatusFailed}, nil
			}})
			selector := "root"
			if mode == "by id" {
				selector = run.Steps[5].ID
			}
			if mode == "blocked child" {
				selector = "child"
			}
			retried, err := s.RetryRun(ctx, run.EnvID, run.ID, execution.ResolutionInput{ActorID: "operator", StepID: selector})
			var locks, writes, events int
			if qerr := s.DB.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM exec_target_locks WHERE run_id=$1),
 (SELECT count(*) FROM retry_updates),(SELECT count(*) FROM exec_events WHERE run_id=$1 AND event_type='run.retried')`, run.ID).Scan(&locks, &writes, &events); qerr != nil {
				t.Fatal(qerr)
			}
			if mode != "by key" && mode != "by id" {
				if err == nil || mode == "target already owned" && !errors.Is(err, execution.ErrTargetLocked) || locks+writes+events != 0 {
					t.Fatalf("invalid retry changed state: err=%v locks=%d writes=%d events=%d", err, locks, writes, events)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(queried, []string{"child-job"}) || locks != 3 || writes != 2 || events != 1 {
				t.Errorf("inconsistent selection: queries=%v locks=%d writes=%d events=%d", queried, locks, writes, events)
			}
			for _, st := range retried.Steps {
				want := execution.StatusPending
				switch st.StepKey {
				case "peer", "join":
					want = execution.StatusCancelled
				case "done":
					want = execution.StatusSucceeded
				}
				tgt := st.Targets[0]
				if st.Status != want || tgt.Status != want || st.StepKey == "peer" && tgt.ExternalRef != "peer-job" || want == execution.StatusPending && tgt.ExternalRef != "" {
					t.Errorf("step=%s state=%s target=%s ref=%q want=%s", st.StepKey, st.Status, tgt.Status, tgt.ExternalRef, want)
				}
			}
		})
	}
}
