package app

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/store"
	"testing"
	"time"
)

func claimTemplateForTest(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, lease string) (engineeringTemplateWork, error) {
	job := engineeringTemplateWork{lease: lease}
	var requested []byte
	err := db.QueryRowContext(ctx, engineeringTemplateClaimSQL, lease).
		Scan(&job.project, &job.operation, &job.key, &job.actor, &requested, &job.signature, &job.snapshot, &job.stale)
	return job, err
}

func TestEngineeringTemplateClaimOrderAndSingleLock(t *testing.T) {
	s, _ := projectionServer(t, Options{})
	_, err := s.DB.Exec(`INSERT INTO legacy_deploy_project(id,name,version,type) VALUES('claim-order','claim order','v1','deploy');
 INSERT INTO legacy_deploy_progress(id,deploy_preparation) VALUES('claim-order','{"8":{"templateList":[]}}');
 INSERT INTO ` + store.LegacyTablePrefix + `engineering_template_work(project,operation,entry_key,signature,requested,actor,state,lease,expires,created,validation_inputs) VALUES
 ('claim-order','validate','future','future','{}','initial-admin','snapshot_running','future-lease',now()+interval '1 hour','2025-01-01',decode('42','hex')),
 ('claim-order','validate','null-expiry','null-expiry','{}','initial-admin','running','null-lease',NULL,'2025-01-01',NULL),
 ('claim-order','validate','done','done','{}','initial-admin','done',NULL,NULL,'2025-01-01',NULL),
 ('claim-order','import','expired-import','expired-import','{}','initial-admin','running','expired-lease',now()-interval '1 minute','2025-01-02',NULL),
 ('claim-order','validate','a-snapshot','a-snapshot','{}','initial-admin','snapshot_queued',NULL,NULL,'2025-01-03',decode('42','hex')),
 ('claim-order','validate','z-legacy','z-legacy','{}','initial-admin','queued',NULL,NULL,'2025-01-03',NULL),
 ('claim-order','validate','expired-snapshot','expired-snapshot','{}','initial-admin','snapshot_running','prior-snapshot',now()-interval '1 minute','2025-01-04',decode('42','hex'))`)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	first, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback()
	job, err := claimTemplateForTest(ctx, first, "first-claim")
	if err != nil || job.key != "expired-import" || job.operation != "import" || !job.stale || job.snapshot != nil {
		t.Fatalf("oldest expired import claim = %q, stale %t, err %v", job.key, job.stale, err)
	}
	// The first transaction still owns its claim. The waiting branch's head
	// must stay available to a different claimant.
	next, err := claimTemplateForTest(ctx, s.DB, "second-claim")
	if err != nil || next.key != "a-snapshot" || next.stale || len(next.snapshot) != 1 {
		t.Fatalf("concurrent claim = %q, stale %t, err %v", next.key, next.stale, err)
	}
	if err := first.Commit(); err != nil {
		t.Fatal(err)
	}
	old := job
	old.lease = "expired-lease"
	if finished, err := s.finishEngineeringTemplate(ctx, old, "unknown", portalInput{"status": "fail"}); err != nil || finished {
		t.Fatalf("the pre-reclaim lease finished the import: %t, %v", finished, err)
	}
	legacy, err := claimTemplateForTest(ctx, s.DB, "third-claim")
	if err != nil || legacy.key != "z-legacy" || legacy.stale || legacy.snapshot != nil {
		t.Fatalf("next legacy job = %q, stale %t, err %v", legacy.key, legacy.stale, err)
	}
	snapshot, err := claimTemplateForTest(ctx, s.DB, "fourth-claim")
	if err != nil || snapshot.key != "expired-snapshot" || !snapshot.stale || len(snapshot.snapshot) != 1 {
		t.Fatalf("expired snapshot job = %q, stale %t, err %v", snapshot.key, snapshot.stale, err)
	}
	if _, err := claimTemplateForTest(ctx, s.DB, "empty-claim"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("only live, missing-expiry or terminal rows should remain: %v", err)
	}
}

func TestEngineeringTemplateClaimConcurrentWorkers(t *testing.T) {
	s, _ := projectionServer(t, Options{})
	const workCount = 24
	_, err := s.DB.Exec(`INSERT INTO legacy_deploy_project(id,name,version,type) VALUES('claim-race','claim race','v1','deploy');
 INSERT INTO legacy_deploy_progress(id,deploy_preparation) VALUES('claim-race','{}')`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.DB.Exec(`INSERT INTO `+store.LegacyTablePrefix+`engineering_template_work(project,operation,entry_key,signature,requested,actor,state,lease,expires,created,validation_inputs)
 SELECT 'claim-race',CASE WHEN i%2=0 THEN 'import' ELSE 'validate' END,'key-'||i,'sig-'||i,'{}','initial-admin',
  (CASE WHEN i%2=0 THEN '' ELSE 'snapshot_' END)||(CASE WHEN i%3=0 THEN 'running' ELSE 'queued' END),
  CASE WHEN i%3=0 THEN 'previous-worker' END, CASE WHEN i%3=0 THEN now()-interval '2 minutes' END,
  '2025-01-02'::timestamptz+i*interval '1 millisecond', CASE WHEN i%2=1 THEN decode('42','hex') END
 FROM generate_series(1,$1::integer) i`, workCount)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	start := make(chan struct{})
	type result struct {
		job engineeringTemplateWork
		err error
	}
	results := make(chan result, workCount)
	for range workCount {
		go func() {
			<-start
			job, err := claimTemplateForTest(ctx, s.DB, uid())
			results <- result{job, err}
		}()
	}
	close(start)
	byKey := make(map[string]bool, workCount)
	for range workCount {
		out := <-results
		if out.err != nil || byKey[out.job.key] {
			t.Errorf("concurrent claim = %q, duplicate %t, err %v", out.job.key, byKey[out.job.key], out.err)
		}
		byKey[out.job.key] = true
	}
	var claimed int
	err = s.DB.QueryRowContext(ctx, `SELECT count(*) FROM `+store.LegacyTablePrefix+`engineering_template_work
 WHERE project='claim-race' AND expires>clock_timestamp() AND lease<>'previous-worker'
 AND ((operation='import' AND state='running' AND validation_inputs IS NULL)
   OR (operation='validate' AND state='snapshot_running' AND validation_inputs IS NOT NULL))`).Scan(&claimed)
	if err != nil || claimed != workCount {
		t.Fatalf("%d rows acquired a valid lease, err %v", claimed, err)
	}
}
