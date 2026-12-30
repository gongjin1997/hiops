package flow_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/deploy/flow"
	"hiops/internal/scheduler"
	"hiops/internal/testkit"
)

const flowFixture = `INSERT INTO iam_users(id,username,name,password_hash) VALUES ('owner','owner','owner','x');
INSERT INTO env_environments(id,name) VALUES ('main','main') ON CONFLICT DO NOTHING;
INSERT INTO flow_templates(environment_id,id,name,revision) VALUES ('main','template','template',1);
INSERT INTO flow_versions(environment_id,template,revision,spec) VALUES ('main','template',1,'{}');
`

// R-15: a running flow is re-enqueued every second under one dedupe key. Only
// its latest finished reconcile row stays, so the table no longer grows by one
// row per flow per second.
func TestFlowReconcileKeepsOnlyLatestDoneRowPostgres(t *testing.T) {
	db := testkit.Platform(t)
	if _, err := db.Exec(flowFixture + `INSERT INTO flow_runs(environment_id,id,template,revision,owner_id,state,intent_key,fingerprint)
SELECT 'main', id, 'template', 1, 'owner', state, id, id FROM (VALUES ('run-1','running'),('run-2','cancelling'),('run-3','succeeded')) v(id,state)`); err != nil {
		t.Fatal(err)
	}
	var advanced atomic.Int32
	r := scheduler.NewRunner(db)
	if err := flow.RegisterScheduledTasks(r, flow.ScheduledTasksDeps{
		DB:                 db,
		ExecuteDueSchedule: nil,
		AdvanceFlow: func(context.Context, string, string) error {
			advanced.Add(1)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		if n, err := r.DrainKindForTest(t.Context(), flow.KindFlowReconcile, 10); err != nil || n != 2 {
			t.Fatalf("round %d drained %d err=%v, want the two active runs", i, n, err)
		}
	}
	if advanced.Load() != 8 {
		t.Fatalf("advanced %d times, want 8", advanced.Load())
	}
	var done, total int
	if err := db.QueryRow(`SELECT count(*) FILTER (WHERE state='done'), count(*) FROM scheduler_tasks WHERE kind=$1`, flow.KindFlowReconcile).Scan(&done, &total); err != nil {
		t.Fatal(err)
	}
	if done != 2 || total != 2 {
		t.Fatalf("kept done=%d total=%d rows, want one latest row per active run", done, total)
	}
}

// 先前的任务还在退避时，排在它们后面的计划和运行仍然需要按时推进。
func TestFlowProducerBusyPrefixPostgres(t *testing.T) {
	db := testkit.Platform(t)
	_, err := db.Exec(flowFixture + `
INSERT INTO flow_runs(environment_id,id,template,revision,owner_id,state,intent_key,fingerprint)
SELECT 'main',k,'template',1,'owner','running',k,k FROM (SELECT lpad(n::text,3,'0') k FROM generate_series(1,201)n) items;
INSERT INTO flow_schedules(environment_id,id,name,owner_id,template_id,revision,bindings,execution_spec,kind,timezone,local_start,missed_policy,state,next_run_at,fingerprint)
SELECT environment_id,id,id,'owner',template,1,'{}','{}','once','UTC','12:00','latest','active',now()-interval '1 minute',id FROM flow_runs;
INSERT INTO scheduler_tasks(kind,environment_id,dedupe_key,run_after)
SELECT kind,'main',prefix||id,now()+interval '1 hour' FROM flow_runs,
 (VALUES ('flow.schedule','sched:'),('flow.reconcile','flow:')) tasks(kind,prefix)
 WHERE id<'201'`)
	if err != nil {
		t.Fatal(err)
	}
	r := scheduler.NewRunner(db)
	var scheduled, advanced string
	if err := flow.RegisterScheduledTasks(r, flow.ScheduledTasksDeps{
		DB: db, ExecuteDueSchedule: func(_ context.Context, env, id string, _ time.Time) error { scheduled = env + "/" + id; return nil },
		AdvanceFlow: func(_ context.Context, env, id string) error { advanced = env + "/" + id; return nil },
	}); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{flow.KindFlowSchedule, flow.KindFlowReconcile} {
		if n, err := r.DrainKindForTest(t.Context(), kind, 3); err != nil || n != 1 {
			t.Errorf("%s 预计执行一条未排队任务，实际 %d，错误 %v", kind, n, err)
		}
	}
	if scheduled != "main/201" || advanced != "main/201" {
		t.Fatalf("第 201 条任务没有执行，定时计划 %q，编排 %q", scheduled, advanced)
	}
}
