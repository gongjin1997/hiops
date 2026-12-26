package audit_test

import (
	"strings"
	"sync"
	"testing"
	"time"

	auditpkg "hiops/internal/audit"
	"hiops/internal/testkit"
)

func TestAuditRetentionValidationBounds(t *testing.T) {
	for _, invalid := range []int{-10, 0, 1, 90, 179, 40000} {
		if err := auditpkg.ValidateAuditRetentionDays(invalid); err == nil {
			t.Fatalf("expected retention days %d to be rejected", invalid)
		}
	}
	for _, valid := range []int{180, 365, 3650} {
		if err := auditpkg.ValidateAuditRetentionDays(valid); err != nil {
			t.Fatalf("expected retention days %d to be accepted, got %v", valid, err)
		}
	}
}

func TestAuditWriteFailsWhenTablesMissingInsteadOfSilentSkip(t *testing.T) {
	db := testkit.Postgres(t)
	ctx := t.Context()

	if err := auditpkg.RefreshPartitionState(ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := auditpkg.RecordPlatform(ctx, db, auditpkg.Event{
		ActorID:      "tester",
		Action:       "platform.missing_table",
		ResourceType: "platform",
		ResourceID:   "x",
		Outcome:      "success",
	}); err == nil {
		t.Fatal("expected RecordPlatform to return an error when audit_platform_logs does not exist")
	}
	if err := auditpkg.RecordEnv(ctx, db, auditpkg.Event{
		ProjectID:    "main",
		ActorID:      "tester",
		Action:       "deploy.missing_table",
		ResourceType: "deploy",
		ResourceID:   "y",
		Outcome:      "success",
	}); err == nil {
		t.Fatal("expected RecordEnv to return an error when audit_env_events does not exist")
	}
}

func TestIndependentPartitionPrecreationAndPurgeAuditTrail(t *testing.T) {
	db := testkit.Postgres(t)
	ctx := t.Context()

	// Initialize standalone schema: deny_frozen_overwrite + unified audit + partitioning.
	if _, err := db.ExecContext(ctx, `
CREATE OR REPLACE FUNCTION deny_frozen_overwrite() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
 RAISE EXCEPTION 'immutable';
END $$;
`+auditpkg.UnifiedAuditSchema+"\n"+auditpkg.PartitionRetentionSchema); err != nil {
		t.Fatal(err)
	}
	if err := auditpkg.InitAuditStorage(ctx, db); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	if err := auditpkg.EnsureUpcomingAuditPartitions(ctx, db, now); err != nil {
		t.Fatal(err)
	}
	// Verify current month and next 2 months exist independently of any purge call.
	for _, wantPart := range []string{
		"audit_platform_logs_y2026m12",
		"audit_platform_logs_y2027m01",
		"audit_platform_logs_y2027m02",
		"audit_env_events_y2026m12",
		"audit_env_events_y2027m01",
		"audit_env_events_y2027m02",
	} {
		var exists bool
		if err := db.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, wantPart).Scan(&exists); err != nil || !exists {
			t.Fatalf("expected pre-created partition %s to exist, exists=%t err=%v", wantPart, exists, err)
		}
	}

	// Reject < 180 days on PurgeExpiredAuditPartitions.
	if _, err := auditpkg.PurgeExpiredAuditPartitions(ctx, db, 90, now); err == nil {
		t.Fatal("expected retentionDays=90 to be rejected")
	}

	// Seed an expired partition (> 180 days before 2026-12-15 -> 2026-04) with 2 rows.
	oldTime := time.Date(2026, 4, 10, 8, 0, 0, 0, time.UTC)
	for _, id := range []string{"old-1", "old-2"} {
		if err := auditpkg.RecordPlatform(ctx, db, auditpkg.Event{
			OccurredAt:   oldTime,
			ActorID:      "tester",
			Action:       "platform.old.event",
			ResourceType: "platform",
			ResourceID:   id,
			Outcome:      "success",
		}); err != nil {
			t.Fatal(err)
		}
	}
	res, err := auditpkg.PurgeExpiredAuditPartitions(ctx, db, 180, now)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, rec := range res.Records {
		if rec.Partition == "audit_platform_logs_y2026m04" {
			found = true
			if rec.RowCount != 2 || len(rec.Digest) != 64 {
				t.Fatalf("unexpected purge record for 2026-04: %+v", rec)
			}
		}
	}
	if !found {
		t.Fatalf("expected audit_platform_logs_y2026m04 in purged records, got %+v", res.Records)
	}
	var auditRows int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM audit_platform_logs WHERE action='audit.partition.purge' AND resource_id='audit_platform_logs_y2026m04'`).Scan(&auditRows); err != nil || auditRows != 1 {
		t.Fatalf("expected 1 platform audit record for dropped partition, got %d err=%v", auditRows, err)
	}
}

func TestAuditPartitionPurgeDoesNotBlockConcurrentWritersAndResumesFinalize(t *testing.T) {
	db := testkit.Postgres(t)
	ctx := t.Context()

	if _, err := db.ExecContext(ctx, `
CREATE OR REPLACE FUNCTION deny_frozen_overwrite() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
 RAISE EXCEPTION 'immutable';
END $$;
`+auditpkg.UnifiedAuditSchema+"\n"+auditpkg.PartitionRetentionSchema); err != nil {
		t.Fatal(err)
	}
	if err := auditpkg.InitAuditStorage(ctx, db); err != nil {
		t.Fatal(err)
	}

	origTimeout := auditpkg.AuditPartitionLockTimeout
	auditpkg.AuditPartitionLockTimeout = 400 * time.Millisecond
	t.Cleanup(func() { auditpkg.AuditPartitionLockTimeout = origTimeout })

	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	if err := auditpkg.EnsureUpcomingAuditPartitions(ctx, db, now); err != nil {
		t.Fatal(err)
	}

	// Seed an expired partition (2025-03) with 2 rows.
	oldTime := time.Date(2025, 3, 10, 8, 0, 0, 0, time.UTC)
	for _, id := range []string{"conc-1", "conc-2"} {
		if err := auditpkg.RecordPlatform(ctx, db, auditpkg.Event{
			OccurredAt:   oldTime,
			ActorID:      "tester",
			Action:       "platform.old.concurrent",
			ResourceType: "platform",
			ResourceID:   id,
			Outcome:      "success",
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Session 1: hold an open transaction with an audit insert on the parent table.
	tx1, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx1.Rollback()
	if err := auditpkg.RecordPlatform(ctx, tx1, auditpkg.Event{
		OccurredAt:   now,
		ActorID:      "session-1",
		Action:       "platform.inflight",
		ResourceType: "platform",
		ResourceID:   "tx-1",
		Outcome:      "success",
	}); err != nil {
		t.Fatal(err)
	}

	// Reserve the writer before the timed section. Opening a new connection
	// measures connection setup, not lock contention on the audit table.
	writer, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()

	// Session 2: run PurgeExpiredAuditPartitions concurrently.
	var (
		wg       sync.WaitGroup
		purgeRes auditpkg.AuditRetentionResult
		purgeErr error
		purgeDur time.Duration
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		start := time.Now()
		purgeRes, purgeErr = auditpkg.PurgeExpiredAuditPartitions(ctx, db, 180, now)
		purgeDur = time.Since(start)
	}()

	defer wg.Wait()
	// Time the INSERT only while this partition is pending detach and a
	// backend is actually waiting on session 1. A fixed sleep could allow
	// the write to finish before the purge even reached DETACH.
	waitUntil := time.Now().Add(3 * time.Second)
	for {
		var waiting bool
		if err := tx1.QueryRowContext(ctx, `
 SELECT EXISTS (SELECT 1 FROM pg_inherits
   WHERE inhrelid='audit_platform_logs_y2025m03'::regclass AND inhdetachpending)
 AND EXISTS (SELECT 1 FROM pg_locks WHERE locktype='virtualxid' AND NOT granted
   AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(waitUntil) {
			t.Fatal("did not observe DETACH CONCURRENTLY waiting on the open writer")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Session 3: concurrent writer MUST NOT be blocked by partition cleanup.
	writeStart := time.Now()
	if err := auditpkg.RecordPlatform(ctx, writer, auditpkg.Event{
		OccurredAt:   now,
		ActorID:      "session-3",
		Action:       "platform.concurrent_writer",
		ResourceType: "platform",
		ResourceID:   "tx-3",
		Outcome:      "success",
	}); err != nil {
		t.Fatalf("concurrent writer session-3 failed during partition purge: %v", err)
	}
	elapsed := time.Since(writeStart)
	t.Logf("audit writer during DETACH: %s", elapsed)
	if elapsed > 250*time.Millisecond {
		t.Fatalf("concurrent writer session-3 was blocked by partition purge for %s", elapsed)
	}

	wg.Wait()
	if purgeErr != nil {
		t.Fatalf("PurgeExpiredAuditPartitions should skip cleanly on lock timeout, got err=%v", purgeErr)
	}
	if purgeDur > 3*time.Second {
		t.Fatalf("PurgeExpiredAuditPartitions exceeded bounded lock_timeout: took %s", purgeDur)
	}
	var skippedOld bool
	for _, p := range purgeRes.SkippedPartitions {
		if p == "audit_platform_logs_y2025m03" {
			skippedOld = true
		}
	}
	if !skippedOld {
		t.Fatalf("expected audit_platform_logs_y2025m03 in SkippedPartitions while session-1 open, got dropped=%v skipped=%v",
			purgeRes.DroppedPartitions, purgeRes.SkippedPartitions)
	}
	var detachPending bool
	if err := db.QueryRowContext(ctx, `
SELECT i.inhdetachpending
FROM pg_inherits i
WHERE i.inhrelid='audit_platform_logs_y2025m03'::regclass`).Scan(&detachPending); err != nil || !detachPending {
		t.Fatalf("expected audit_platform_logs_y2025m03 to be marked inhdetachpending=true, got pending=%t err=%v", detachPending, err)
	}

	// Release Session 1; next purge cycle must execute DETACH ... FINALIZE, write 1 audit, and drop the partition.
	if err := tx1.Commit(); err != nil {
		t.Fatal(err)
	}
	auditpkg.AuditPartitionLockTimeout = 5 * time.Second
	res2, err := auditpkg.PurgeExpiredAuditPartitions(ctx, db, 180, now)
	if err != nil {
		t.Fatalf("second PurgeExpiredAuditPartitions (FINALIZE) failed: %v", err)
	}
	var found bool
	for _, rec := range res2.Records {
		if rec.Partition == "audit_platform_logs_y2025m03" {
			found = true
			if rec.RowCount != 2 || len(rec.Digest) != 64 {
				t.Fatalf("unexpected finalized purge record: %+v", rec)
			}
		}
	}
	if !found {
		t.Fatalf("expected audit_platform_logs_y2025m03 to be finalized and dropped, got %+v", res2)
	}
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT to_regclass('audit_platform_logs_y2025m03') IS NOT NULL`).Scan(&exists); err != nil || exists {
		t.Fatalf("expected finalized partition to be dropped, exists=%t err=%v", exists, err)
	}
	var auditCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM audit_platform_logs WHERE action='audit.partition.purge' AND resource_id='audit_platform_logs_y2025m03'`).Scan(&auditCount); err != nil || auditCount != 1 {
		t.Fatalf("expected exactly 1 purge audit row after FINALIZE, got %d err=%v", auditCount, err)
	}
}

func TestAuditPartitionPurgeCrashRecoveryBetweenDetachAuditAndDrop(t *testing.T) {
	db := testkit.Postgres(t)
	ctx := t.Context()

	if _, err := db.ExecContext(ctx, `
CREATE OR REPLACE FUNCTION deny_frozen_overwrite() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
 RAISE EXCEPTION 'immutable';
END $$;
`+auditpkg.UnifiedAuditSchema+"\n"+auditpkg.PartitionRetentionSchema); err != nil {
		t.Fatal(err)
	}
	if err := auditpkg.InitAuditStorage(ctx, db); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	if err := auditpkg.EnsureUpcomingAuditPartitions(ctx, db, now); err != nil {
		t.Fatal(err)
	}

	// Scenario A: crash right after DETACH CONCURRENTLY, before audit or DROP.
	tJan := time.Date(2025, 1, 15, 0, 0, 0, 0, time.UTC)
	for _, id := range []string{"jan-1", "jan-2"} {
		if err := auditpkg.RecordPlatform(ctx, db, auditpkg.Event{
			OccurredAt:   tJan,
			ActorID:      "tester",
			Action:       "platform.old.jan",
			ResourceType: "platform",
			ResourceID:   id,
			Outcome:      "success",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, `ALTER TABLE audit_platform_logs DETACH PARTITION audit_platform_logs_y2025m01 CONCURRENTLY`); err != nil {
		t.Fatal(err)
	}

	// Scenario B: crash right after audit commit, before DROP TABLE.
	tFeb := time.Date(2025, 2, 15, 0, 0, 0, 0, time.UTC)
	for _, id := range []string{"feb-1", "feb-2", "feb-3"} {
		if err := auditpkg.RecordPlatform(ctx, db, auditpkg.Event{
			OccurredAt:   tFeb,
			ActorID:      "tester",
			Action:       "platform.old.feb",
			ResourceType: "platform",
			ResourceID:   id,
			Outcome:      "success",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, `ALTER TABLE audit_platform_logs DETACH PARTITION audit_platform_logs_y2025m02 CONCURRENTLY`); err != nil {
		t.Fatal(err)
	}
	if err := auditpkg.RecordPlatform(ctx, db, auditpkg.Event{
		OccurredAt:   now,
		ActorType:    "system",
		ActorID:      "system",
		ActorName:    "system",
		Action:       "audit.partition.purge",
		ResourceType: "audit",
		ResourceID:   "audit_platform_logs_y2025m02",
		Outcome:      "success",
		Detail: map[string]any{
			"table":         "audit_platform_logs",
			"partition":     "audit_platform_logs_y2025m02",
			"rowCount":      3,
			"digest":        "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			"retentionDays": 180,
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Next maintenance run must finish both without missing or duplicating purge audits.
	res, err := auditpkg.PurgeExpiredAuditPartitions(ctx, db, 180, now)
	if err != nil {
		t.Fatal(err)
	}
	byPart := map[string]auditpkg.PurgedPartitionRecord{}
	for _, rec := range res.Records {
		byPart[rec.Partition] = rec
	}
	if rec, ok := byPart["audit_platform_logs_y2025m01"]; !ok || rec.RowCount != 2 || len(rec.Digest) != 64 {
		t.Fatalf("expected crash-after-detach partition y2025m01 to be audited and dropped with 2 rows, got %+v", byPart)
	}
	if rec, ok := byPart["audit_platform_logs_y2025m02"]; !ok || rec.RowCount != 3 {
		t.Fatalf("expected crash-after-audit partition y2025m02 to be dropped reusing prior audit, got %+v", byPart)
	}

	for _, part := range []string{"audit_platform_logs_y2025m01", "audit_platform_logs_y2025m02"} {
		var exists bool
		if err := db.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, part).Scan(&exists); err != nil || exists {
			t.Fatalf("expected recovered partition %s to be dropped, exists=%t err=%v", part, exists, err)
		}
		var count int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM audit_platform_logs WHERE action='audit.partition.purge' AND resource_id=$1`, part).Scan(&count); err != nil || count != 1 {
			t.Fatalf("expected exactly 1 audit.partition.purge row for %s (no missing, no duplicate), got %d err=%v", part, count, err)
		}
	}
}

func TestVerifyAllAuditTablesFlagsUnsignedAfterSigningEnabledPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	ctx := t.Context()
	if _, err := db.ExecContext(ctx, `
CREATE OR REPLACE FUNCTION deny_frozen_overwrite() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
 RAISE EXCEPTION 'immutable';
END $$;
`+auditpkg.UnifiedAuditSchema+"\n"+auditpkg.PartitionRetentionSchema+"\n"+auditpkg.SignKeyIDSchema); err != nil {
		t.Fatal(err)
	}
	if err := auditpkg.InitAuditStorage(ctx, db); err != nil {
		t.Fatal(err)
	}

	signer, err := auditpkg.ParseAuditSigner("verify-post-enable-secret", false, "")
	if err != nil {
		t.Fatal(err)
	}
	auditpkg.SetActiveAuditSigner(signer)
	t.Cleanup(func() { auditpkg.SetActiveAuditSigner(nil) })

	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := auditpkg.EnsureUpcomingAuditPartitions(ctx, db, now); err != nil {
		t.Fatal(err)
	}

	// 1. Pre-signing historical unsigned row (before any signed row): stays Unsigned (not Invalid).
	if _, err := db.ExecContext(ctx, `INSERT INTO audit_platform_logs(occurred_at,actor_type,actor_id,actor_name,action,resource_type,resource_id,outcome,detail,signature,sign_algorithm)
 VALUES($1,'system','legacy','legacy','legacy.event','system','1','success','{}'::jsonb,'abc','SHA256')`, now.Add(-2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	// 2. Signed row written after signing enabled.
	if err := auditpkg.RecordPlatform(ctx, db, auditpkg.Event{
		ActorType: "user", ActorID: "u1", Action: "system.settings.update", ResourceType: "settings", ResourceID: "s1", Outcome: "success",
	}); err != nil {
		t.Fatal(err)
	}
	rep1, err := auditpkg.VerifyAllAuditTables(ctx, db, signer)
	if err != nil {
		t.Fatal(err)
	}
	if rep1.Platform.Unsigned != 1 || rep1.Platform.Verified != 1 || rep1.Platform.Invalid != 0 || rep1.HasInvalid() {
		t.Fatalf("expected 1 historical unsigned + 1 verified + 0 invalid, got %+v", rep1.Platform)
	}

	// 3. Unsigned row inserted AFTER signing was already active: must be flagged Invalid!
	if _, err := db.ExecContext(ctx, `INSERT INTO audit_platform_logs(occurred_at,actor_type,actor_id,actor_name,action,resource_type,resource_id,outcome,detail,signature,sign_algorithm)
 VALUES($1,'system','rogue','rogue','rogue.bypass','system','2','success','{}'::jsonb,'','SHA256')`, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	rep2, err := auditpkg.VerifyAllAuditTables(ctx, db, signer)
	if err != nil {
		t.Fatal(err)
	}
	if !rep2.HasInvalid() || rep2.Platform.Invalid != 1 || !strings.Contains(rep2.Platform.FirstFailure, "启用审计签名后出现未签名记录") {
		t.Fatalf("expected post-signing unsigned row to be flagged invalid, got %+v", rep2.Platform)
	}
}
