package audit_test

import (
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
