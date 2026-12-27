package engineering_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"hiops/internal/delivery/engineering"
	"hiops/internal/observe"
)

func TestNodeCheckInterruptedRunPostgres(t *testing.T) {
	for _, tc := range []struct {
		name  string
		saved int
	}{
		{"cancel between attempts", 1},
		{"result insert failed", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := checkTargetDB(t)
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			if _, err := db.ExecContext(ctx, `
 CREATE TABLE projects(id text PRIMARY KEY);
 INSERT INTO projects VALUES ('env');
 INSERT INTO cmdb_instances(kind,id,payload) VALUES('cmdb_host_t','asset','{"host_name":"bare","host_innerip":"192.0.2.7"}');`+
				observe.ServiceCheckSchema+`
 INSERT INTO observe_checks(id,project_id,scope_type,name,check_type,executor)
 VALUES('probe','env','periodic','probe','tcp','node')`); err != nil {
				t.Fatal(err)
			}
			svc := &engineering.Service{DB: db, LegacyAppID: func() string { return "env" }}
			def := observe.CheckDefinition{
				ID: "probe", ProjectID: "env", Name: "probe", CheckType: observe.CheckTypeTCP, Executor: observe.ExecutorNode,
				Attempts: 2, IntervalSeconds: 60, TimeoutSeconds: 2,
				Config: observe.CheckConfig{TargetHosts: []string{"bare"}, Host: "localhost", Port: 9000},
			}
			if tc.saved == 0 {
				if _, err := db.ExecContext(ctx, `ALTER TABLE observe_check_results ADD CONSTRAINT reject_result CHECK (target_host<>'bare')`); err != nil {
					t.Fatal(err)
				}
			}
			runCtx, stop := context.WithCancel(ctx)
			defer stop()
			done := make(chan error, 1)
			go func() {
				_, err := svc.RunNodeServiceCheck(runCtx, "env", "scheduler", def, nil, observe.TriggerPeriodic, "periodic")
				done <- err
			}()
			if tc.saved != 0 {
				// Cancel only after the first result is durable, before the second attempt.
				for {
					var saved bool
					if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM observe_check_results)").Scan(&saved); err != nil {
						t.Fatal(err)
					}
					if saved {
						stop()
						break
					}
					select {
					case err := <-done:
						t.Fatalf("finished before the first result: %v", err)
					case <-time.After(10 * time.Millisecond):
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					}
				}
			}
			select {
			case err := <-done:
				if err == nil || tc.saved != 0 && !errors.Is(err, context.Canceled) {
					t.Fatalf("unexpected interruption: %v", err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			var status, summary string
			var finished bool
			var saved, failures int
			if err := db.QueryRowContext(ctx, `SELECT r.status,r.summary,r.finished_at IS NOT NULL,c.consecutive_failures,
 (SELECT count(*) FROM observe_check_results WHERE run_id=r.id)
 FROM observe_check_runs r JOIN observe_checks c ON c.id=r.check_id
 WHERE r.project_id='env' AND r.check_id='probe'`).Scan(&status, &summary, &finished, &failures, &saved); err != nil {
				t.Fatal(err)
			}
			if status != observe.VerdictFailed || !finished || summary == "" || saved != tc.saved || failures != 0 {
				t.Fatalf("interrupted run: status=%q summary=%q finished=%v results=%d failures=%d", status, summary, finished, saved, failures)
			}
		})
	}
}
