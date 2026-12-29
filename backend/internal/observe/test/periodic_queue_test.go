package observe_test

import (
	"testing"

	"hiops/internal/observe"
	"hiops/internal/testkit"
)

// 旧检查等待重试时，新到期的检查也要入队。未到期、停用和非周期检查不参与。
func TestPeriodicQueueBusyPrefixPostgres(t *testing.T) {
	db := testkit.Platform(t)
	if _, err := db.Exec(`INSERT INTO env_environments(id,name) VALUES ('lab','lab');
 INSERT INTO observe_checks(environment_id,id,name,scope_type,check_type,executor,period_seconds)
 SELECT 'lab',k,k,'periodic','http','platform',60 FROM (SELECT lpad(n::text,3,'0') k FROM generate_series(1,205)n) checks;
 UPDATE observe_checks SET status='disabled' WHERE id='202';
 UPDATE observe_checks SET last_run_at=now() WHERE id='203';
 UPDATE observe_checks SET scope_type='service' WHERE id='204';
 UPDATE observe_checks SET period_seconds=0 WHERE id='205';
 INSERT INTO scheduler_tasks(kind,environment_id,dedupe_key,run_after)
 SELECT 'observe.periodic_check','lab','check:'||id,now()+interval '1 hour' FROM observe_checks WHERE id<'201'`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := observe.ProduceDuePeriodicChecks(t.Context(), db); err != nil {
			t.Fatal(err)
		}
	}
	var total, added int
	if err := db.QueryRow(`SELECT count(*), count(*) FILTER(WHERE environment_id='lab' AND dedupe_key='check:201' AND payload='{"checkId":"201"}' AND state='queued')
 FROM scheduler_tasks WHERE kind=$1`, observe.KindPeriodicCheck).Scan(&total, &added); err != nil || total != 201 || added != 1 {
		t.Fatalf("周期检查任务 %d，新增 %d，错误 %v", total, added, err)
	}
}
