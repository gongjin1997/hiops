package retention_test

import (
	"testing"
	"time"

	auditpkg "hiops/internal/audit"
	"hiops/internal/environment"
	"hiops/internal/retention"
	"hiops/internal/testkit"
)

func TestValidateRejectsAuditBelow180AndInvalidBounds(t *testing.T) {
	p := retention.DefaultPolicy()
	if err := retention.Validate(p); err != nil {
		t.Fatalf("DefaultPolicy should be valid: %v", err)
	}
	for _, badAudit := range []int{0, 30, 90, 179} {
		bad := p
		bad.AuditRetentionDays = badAudit
		if err := retention.Validate(bad); err == nil {
			t.Fatalf("expected auditRetentionDays=%d (<180) to fail validation", badAudit)
		}
	}
	badExec := p
	badExec.ExecutionLogDays = 0
	if err := retention.Validate(badExec); err == nil {
		t.Fatal("expected executionLogDays=0 to fail")
	}
	badUpload := p
	badUpload.ManualUploadTimeoutHours = 0
	if err := retention.Validate(badUpload); err == nil {
		t.Fatal("expected manualUploadTimeoutHours=0 to fail")
	}
}

func TestSaveAndLoadPolicyRoundTripPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	ctx := t.Context()
	const frozenFn = `CREATE OR REPLACE FUNCTION deny_frozen_overwrite() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'frozen'; END $$;`
	for _, ddl := range []string{frozenFn, auditpkg.UnifiedAuditSchema, environment.SystemSettingsSchema} {
		if _, err := db.ExecContext(ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}
	if err := auditpkg.RefreshPartitionState(ctx, db); err != nil {
		t.Fatal(err)
	}

	def, err := retention.LoadPolicy(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if def.AuditRetentionDays != 180 || def.GatewayCallDays != 30 || def.ManualUploadTimeoutHours != 24 {
		t.Fatalf("unexpected default policy: %+v", def)
	}

	custom := retention.Policy{
		AuditRetentionDays:       365,
		ExecutionLogDays:         60,
		GatewayCallDays:          14,
		CheckRunDays:             21,
		WebhookDeliveryDays:      15,
		InventorySnapshotDays:    45,
		ManualUploadTimeoutHours: 12,
		NotificationDays:         30,
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := retention.SavePolicyTx(ctx, tx, "admin-1", "系统管理员", custom); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	loaded, err := retention.LoadPolicy(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.AuditRetentionDays != 365 || loaded.ExecutionLogDays != 60 ||
		loaded.GatewayCallDays != 14 || loaded.CheckRunDays != 21 ||
		loaded.WebhookDeliveryDays != 15 || loaded.InventorySnapshotDays != 45 ||
		loaded.ManualUploadTimeoutHours != 12 || loaded.NotificationDays != 30 {
		t.Fatalf("loaded policy mismatch: %+v", loaded)
	}

	// Verify platform audit trail recorded the policy change.
	var auditCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM audit_platform_logs WHERE action='system.settings.retention.update' AND actor_id='admin-1'`).Scan(&auditCount); err != nil || auditCount != 1 {
		t.Fatalf("expected 1 platform audit row for retention update, got %d err=%v", auditCount, err)
	}
	_ = time.Now()
}
