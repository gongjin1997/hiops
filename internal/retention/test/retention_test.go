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

func TestSplitDBEnvPurgeWritesStartAuditBeforeEnvCommit(t *testing.T) {
	controlDB := testkit.Postgres(t)
	envDB := testkit.Postgres(t)
	ctx := t.Context()

	const frozenFn = `CREATE OR REPLACE FUNCTION deny_frozen_overwrite() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'frozen'; END $$;`
	if _, err := controlDB.ExecContext(ctx, frozenFn+"\n"+auditpkg.UnifiedAuditSchema); err != nil {
		t.Fatal(err)
	}
	if err := auditpkg.RefreshPartitionState(ctx, controlDB); err != nil {
		t.Fatal(err)
	}
	if _, err := envDB.ExecContext(ctx, `
CREATE TABLE ops_job_logs (id text PRIMARY KEY, created_date timestamp);
CREATE TABLE ops_task_logs (id text PRIMARY KEY, created_date timestamp);
CREATE TABLE gateway_calls (id text PRIMARY KEY, created_at timestamptz NOT NULL);
CREATE TABLE cmdb_inventory_snapshots (id bigserial PRIMARY KEY, node_id text NOT NULL, observed_at timestamptz NOT NULL);
CREATE TABLE delivery_manual_uploads (app text NOT NULL, actor text NOT NULL, token text NOT NULL, record_id text, updated_at timestamptz NOT NULL);
CREATE TABLE delivery_manual_parts (app text NOT NULL, actor text NOT NULL, token text NOT NULL, stage_path text NOT NULL DEFAULT '');
INSERT INTO gateway_calls(id, created_at) VALUES
 ('old-call-1', '2026-01-01T00:00:00Z'),
 ('fresh-call-1', '2026-12-10T00:00:00Z');
`); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	policy := retention.DefaultPolicy()

	// 1. Happy path across separate controlDB & envDB: records both retention.purge.start and retention.purge.
	res, err := retention.PurgeEnvironment(ctx, controlDB, envDB, "env-split", policy, now, 100)
	if err != nil {
		t.Fatal(err)
	}
	var totalRows int64
	for _, r := range res {
		totalRows += r.Rows
	}
	if totalRows != 1 {
		t.Fatalf("expected 1 purged row, got %+v", res)
	}
	var startCount, doneCount int
	if err := controlDB.QueryRowContext(ctx, `SELECT count(*) FROM audit_platform_logs WHERE action='retention.purge.start' AND resource_id='env-split:gateway_calls'`).Scan(&startCount); err != nil || startCount != 1 {
		t.Fatalf("expected 1 retention.purge.start audit row, got %d err=%v", startCount, err)
	}
	if err := controlDB.QueryRowContext(ctx, `SELECT count(*) FROM audit_platform_logs WHERE action='retention.purge' AND resource_id='env-split:gateway_calls'`).Scan(&doneCount); err != nil || doneCount != 1 {
		t.Fatalf("expected 1 retention.purge audit row, got %d err=%v", doneCount, err)
	}

	// 2. Fail-closed path: if controlDB audit write fails, envDB deletion MUST roll back (zero unaudited deletions).
	if _, err := envDB.ExecContext(ctx, `INSERT INTO gateway_calls(id, created_at) VALUES ('old-call-2', '2026-01-02T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := controlDB.ExecContext(ctx, `DROP TABLE audit_platform_logs`); err != nil {
		t.Fatal(err)
	}
	if _, err := retention.PurgeEnvironment(ctx, controlDB, envDB, "env-split", policy, now, 100); err == nil {
		t.Fatal("expected PurgeEnvironment to fail when controlDB start-audit fails")
	}
	var stillThere int
	if err := envDB.QueryRowContext(ctx, `SELECT count(*) FROM gateway_calls WHERE id='old-call-2'`).Scan(&stillThere); err != nil || stillThere != 1 {
		t.Fatalf("expected envDB deletion to roll back when start-audit failed, stillThere=%d err=%v", stillThere, err)
	}
}
