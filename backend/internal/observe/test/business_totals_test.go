package observe_test

import (
	"math"
	"testing"

	"hiops/internal/observe"
	"hiops/internal/testkit"
)

// The detail limit must not cap the platform total or hide an environment.
func TestBusinessMetricsBeyondDetailLimitPostgres(t *testing.T) {
	db := testkit.Platform(t)
	if _, err := db.Exec(`INSERT INTO env_environments(id,name,deleted_at)
 VALUES ('east','east',NULL),('west','west',NULL),('gone','gone',now());
 INSERT INTO delivery_precheck_runs(id,environment_id,product,version_id,failed_count,created_at)
 SELECT 'e-'||n,'east','app','version-'||n,3,now()-make_interval(secs=>n)
 FROM generate_series(1,105) n;
 INSERT INTO delivery_precheck_runs(id,environment_id,product,version_id,failed_count,created_at)
 VALUES ('w-a','west','a','',4,now()-interval '1 hour'),('w-b','west','b','',8,now()-interval '2 hours'),
 ('ignored','gone','a','',1,now());
 INSERT INTO delivery_precheck_runs(id,environment_id,product,version_id,status,gate_satisfied)
 VALUES ('fixed','east','app','version-5','passed',true);`); err != nil {
		t.Fatal(err)
	}
	svc := observe.Service{DB: db}
	for _, tc := range []struct {
		env         string
		total       int64
		recent      int
		first, last string
		counts      map[string]int64
	}{
		{"", 106, 100, "e-1", "e-101", map[string]int64{"east": 104, "west": 2}},
		{"east", 104, 100, "e-1", "e-101", map[string]int64{"east": 104}},
		{"west", 2, 2, "w-a", "w-b", map[string]int64{"west": 2}},
	} {
		rep, err := svc.QueryBusinessMetrics(t.Context(), tc.env)
		if err != nil {
			t.Fatal(err)
		}
		if rep.FailedPrecheckCount != tc.total || len(rep.FailedPrechecks) != tc.recent || len(rep.EnvironmentQueueBreakdown) != len(tc.counts) {
			t.Errorf("scope %q counted %d failures, %d rows, %d environments, want %d / %d / %d", tc.env, rep.FailedPrecheckCount, len(rep.FailedPrechecks), len(rep.EnvironmentQueueBreakdown), tc.total, tc.recent, len(tc.counts))
			continue
		}
		if rep.FailedPrechecks[0].ID != tc.first || rep.FailedPrechecks[tc.recent-1].ID != tc.last {
			t.Errorf("scope %q: unstable detail order or superseded precheck", tc.env)
		}
		for i, row := range rep.EnvironmentQueueBreakdown {
			if n, ok := tc.counts[row.EnvID]; !ok || n != row.FailedPrecheckCount || i > 0 && rep.EnvironmentQueueBreakdown[i-1].EnvID >= row.EnvID {
				t.Errorf("scope %q: wrong breakdown %+v", tc.env, rep.EnvironmentQueueBreakdown)
			}
		}
	}
}

func TestBusinessMetricsPendingWaitWeightedPostgres(t *testing.T) {
	db := testkit.Platform(t)
	if _, err := db.Exec(`INSERT INTO env_environments(id,name,deleted_at) VALUES ('busy','busy',NULL),('small','small',NULL),('gone','gone',now());
 INSERT INTO exec_runs(id,environment_id,kind,status,created_at)
 SELECT 'run-'||n,'busy','template','pending',now()-interval '10 seconds' FROM generate_series(1,9) n;
 INSERT INTO exec_runs(id,environment_id,kind,status,created_at)
 VALUES ('older','small','template','pending',now()-interval '110 seconds'),
 ('unrelated','busy','template','succeeded',now()-interval '1 hour'),
 ('omitted','gone','template','pending',now()-interval '1 day')`); err != nil {
		t.Fatal(err)
	}
	svc := observe.Service{DB: db}
	v, err := svc.QueryBusinessMetrics(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	if v.PendingExecutions != 10 || len(v.EnvironmentQueueBreakdown) != 2 {
		t.Fatalf("pending/backlog %d / %d", v.PendingExecutions, len(v.EnvironmentQueueBreakdown))
	}
	a, b := v.EnvironmentQueueBreakdown[0], v.EnvironmentQueueBreakdown[1]
	weighted := (9*a.AvgPendingWaitSeconds + b.AvgPendingWaitSeconds) / 10
	if a.EnvID != "busy" || a.PendingExecutions != 9 || b.EnvID != "small" || b.PendingExecutions != 1 || math.Abs(weighted-v.AvgPendingWaitSeconds) > 1e-6 || math.Abs(v.MaxPendingWaitSeconds-b.MaxPendingWaitSeconds) > 1e-6 || math.Abs(v.MaxPendingWaitSeconds-v.AvgPendingWaitSeconds-90) > 1e-6 {
		t.Errorf("incorrect wait totals: avg=%f max=%f groups=%+v", v.AvgPendingWaitSeconds, v.MaxPendingWaitSeconds, v.EnvironmentQueueBreakdown)
	}
}

func TestBusinessMetricsTargetMultiplicityPostgres(t *testing.T) {
	db := testkit.Platform(t)
	if _, err := db.Exec(`INSERT INTO env_environments(id,name) VALUES ('alpha','alpha'),('beta','beta');
 INSERT INTO exec_runs(id,environment_id,kind,status) VALUES
 ('new','alpha','template','pending'),('check','alpha','template','unconfirmed'),
 ('manual','alpha','template','manual_intervention'),('elsewhere','beta','template','running');
 INSERT INTO exec_steps(id,run_id,step_key,executor_type) SELECT id,id,'execute','probe' FROM exec_runs;
 INSERT INTO exec_targets(id,run_id,step_id,target_key,status)
 SELECT id||'-'||n,id,id,n::text,CASE WHEN n=1 THEN 'unconfirmed' ELSE 'manual_intervention' END
 FROM exec_runs CROSS JOIN generate_series(1,3) n`); err != nil {
		t.Fatal(err)
	}
	svc := observe.Service{DB: db}
	for _, want := range []struct {
		env                                   string
		pending, running, unconfirmed, manual int64
	}{
		{"alpha", 1, 0, 2, 3}, {"beta", 0, 1, 1, 2}, {"", 1, 1, 3, 5},
	} {
		got, err := svc.QueryBusinessMetrics(t.Context(), want.env)
		if err != nil {
			t.Fatal(err)
		}
		if got.PendingExecutions != want.pending || got.RunningExecutions != want.running || got.UnconfirmedCount != want.unconfirmed || got.ManualInterventionCount != want.manual {
			t.Errorf("scope %q: got pending/running/unconfirmed/manual %d/%d/%d/%d, want %+v", want.env, got.PendingExecutions, got.RunningExecutions, got.UnconfirmedCount, got.ManualInterventionCount, want)
		}
	}
}

func TestBusinessMetricsReadFailurePostgres(t *testing.T) {
	db := testkit.Platform(t)
	if _, err := db.Exec("ALTER TABLE observe_incidents RENAME TO unavailable_for_test"); err != nil {
		t.Fatal(err)
	}
	svc := observe.Service{DB: db}
	if _, err := svc.QueryBusinessMetrics(t.Context(), ""); err == nil {
		t.Fatal("missing incident table silently reported zero active incidents")
	}
}

// A repeatable mix of completed work, outstanding targets and scoped prechecks.
func BenchmarkBusinessMetricsPostgres(b *testing.B) {
	db := testkit.Platform(b)
	if _, err := db.Exec(`INSERT INTO env_environments(id,name)
 SELECT 'e-'||i,'env-'||i FROM generate_series(0,7) i;
 INSERT INTO exec_runs(id,environment_id,kind,status,created_at)
 SELECT 'r-'||i,'e-'||(i%8),'template',
 CASE WHEN i%17=0 THEN 'pending' WHEN i%11=0 THEN 'running' ELSE 'succeeded' END,now()-make_interval(secs=>i)
 FROM generate_series(1,16000) i;
 INSERT INTO exec_steps(id,run_id,step_key,executor_type) SELECT id,id,'k','probe' FROM exec_runs;
 INSERT INTO exec_targets(id,run_id,step_id,target_key,status)
 SELECT id,id,id,'worker',CASE WHEN status='running' THEN 'manual_intervention' ELSE 'succeeded' END FROM exec_runs;
 INSERT INTO delivery_precheck_runs(id,environment_id,product,version_id,services,status,gate_satisfied,created_at)
 SELECT 'p-'||i,'e-'||(i%8),'app','v-'||(i%400),'["service"]',
 CASE WHEN i%3=0 THEN 'failed' ELSE 'passed' END, i%3<>0, now()-make_interval(secs=>i)
 FROM generate_series(1,3200) i;
 INSERT INTO env_environments(id,name) VALUES('tiny','tiny');
 INSERT INTO exec_runs(id,environment_id,kind,status,created_at)
 VALUES ('tiny-1','tiny','template','pending',now());
 INSERT INTO delivery_precheck_runs(id,environment_id,product,version_id,status,gate_satisfied)
 VALUES ('p-tiny','tiny','app','v-tiny','failed',false);
 ANALYZE env_environments; ANALYZE exec_runs; ANALYZE exec_targets; ANALYZE delivery_precheck_runs;`); err != nil {
		b.Fatal(err)
	}
	svc := observe.Service{DB: db}
	for _, scope := range []struct{ name, env string }{{"platform", ""}, {"environment", "e-1"}, {"sparse", "tiny"}} {
		b.Run(scope.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				report, err := svc.QueryBusinessMetrics(b.Context(), scope.env)
				if err != nil || report.PendingExecutions == 0 || (scope.env != "tiny" && report.ManualInterventionCount == 0) || len(report.FailedPrechecks) == 0 {
					b.Fatalf("incomplete report: %v", err)
				}
			}
		})
	}
}
