package retention_test

import (
	"testing"
	"time"

	"hiops/internal/audit"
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
}

func TestSaveAndLoadPolicyRoundTripPostgres(t *testing.T) {
	db := testkit.Platform(t)
	ctx := t.Context()

	def, err := retention.LoadPolicy(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if def.AuditRetentionDays != 180 || def.GatewayCallDays != 30 {
		t.Fatalf("unexpected default policy: %+v", def)
	}

	if _, err := db.ExecContext(ctx, `INSERT INTO system_settings(key,category,value,updated_by,updated_at)
	VALUES($1,'security','365'::jsonb,'owner',now())`, retention.SettingAuditRetentionDays); err != nil {
		t.Fatal(err)
	}
	execDays, callDays, checkDays, webhookDays := 60, 14, 21, 15
	custom := retention.PolicyPatch{ExecutionLogDays: &execDays, GatewayCallDays: &callDays, CheckRunDays: &checkDays, WebhookDeliveryDays: &webhookDays}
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
		loaded.WebhookDeliveryDays != 15 {
		t.Fatalf("loaded policy mismatch: %+v", loaded)
	}

	// Verify platform audit trail recorded the policy change.
	var auditCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM audit_platform_logs WHERE action='system.settings.retention.update' AND actor_id='admin-1'`).Scan(&auditCount); err != nil || auditCount != 1 {
		t.Fatalf("expected 1 platform audit row for retention update, got %d err=%v", auditCount, err)
	}
	var by string
	if err := db.QueryRowContext(ctx, `SELECT updated_by FROM system_settings WHERE key=$1`, retention.SettingAuditRetentionDays).Scan(&by); err != nil || by != "owner" {
		t.Fatalf("audit policy overwritten by unrelated edit: %q err=%v", by, err)
	}
}

func TestRetentionBatchAtomicPostgres(t *testing.T) {
	db := testkit.Platform(t)
	testkit.AddEnvironment(t, db, "east")
	testkit.AddEnvironment(t, db, "west")
	now := time.Now().UTC().Truncate(time.Second)
	policy := retention.DefaultPolicy()
	cutoff := now.AddDate(0, 0, -policy.GatewayCallDays)
	if _, err := db.Exec(`INSERT INTO gateway_calls(environment_id,id,created_at)
		SELECT 'east', n::text,$1::timestamptz-make_interval(secs=>n) FROM generate_series(0,3) n`, cutoff); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO gateway_calls(environment_id,id,created_at) VALUES('west','west',$1)`, cutoff.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	// 第二批写成功审计时报错。该批删除必须回滚，已提交的第一批仍然要出现在报告中。
	if _, err := db.Exec(`CREATE FUNCTION reject_second_batch() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
	 IF NEW.action='retention.purge' AND NEW.detail->>'batchNo'='2' THEN RAISE EXCEPTION 'second batch'; END IF;
	 RETURN NEW;
	END $$;
	CREATE TRIGGER reject_second BEFORE INSERT ON audit_platform_logs FOR EACH ROW EXECUTE FUNCTION reject_second_batch()`); err != nil {
		t.Fatal(err)
	}
	purge := func(want int64, fail bool) {
		t.Helper()
		recs, err := retention.PurgeEnvironment(t.Context(), db, "east", policy, now, 2)
		if (err != nil) != fail || len(recs) != 1 || recs[0].Scope != "environment" || recs[0].Env != "east" || recs[0].Table != "gateway_calls" || recs[0].Rows != want || recs[0].Batches != 1 || len(recs[0].Digest) != 64 {
			t.Errorf("committed batches: %+v, error %v", recs, err)
		}
	}
	for _, id := range []string{"", "missing"} {
		if _, err := retention.PurgeEnvironment(t.Context(), db, id, policy, now, 2); err == nil {
			t.Fatalf("accepted unbound environment %q", id)
		}
	}
	purge(2, true)
	var ids string
	if err := db.QueryRow(`SELECT string_agg(id,',' ORDER BY id) FROM gateway_calls WHERE environment_id='east'`).Scan(&ids); err != nil || ids != "0,1" {
		t.Fatalf("failed batch deleted records: %q %v", ids, err)
	}
	purge(1, false)
	var n, rows int
	if err := db.QueryRow(`SELECT count(*),sum((detail->>'rows')::int) FROM audit_platform_logs WHERE resource_id='east:gateway_calls'`).Scan(&n, &rows); err != nil || n != 2 || rows != 3 {
		t.Errorf("audit: %d %d %v", n, rows, err)
	}
	if err := db.QueryRow("SELECT count(*) FROM gateway_calls WHERE environment_id='west'").Scan(&n); err != nil || n != 1 {
		t.Errorf("other environment: %d %v", n, err)
	}
	if err := db.QueryRow("SELECT id FROM gateway_calls WHERE environment_id='east'").Scan(&ids); err != nil || ids != "0" {
		t.Errorf("cutoff: %q %v", ids, err)
	}
}

func TestRetentionPartitionReportPostgres(t *testing.T) {
	db := testkit.Platform(t)
	ctx := t.Context()
	for _, month := range []time.Month{time.January, time.February} {
		if err := audit.EnsureAuditMonthPartition(ctx, db, "audit_platform_logs", time.Date(2001, month, 1, 0, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`CREATE FUNCTION reject_second_partition() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
	 IF NEW.action='audit.partition.purge' AND NEW.resource_id='audit_platform_logs_y2001m02' THEN RAISE EXCEPTION 'second partition'; END IF;
	 RETURN NEW;
	END $$;
	CREATE TRIGGER reject_partition BEFORE INSERT ON audit_platform_logs FOR EACH ROW EXECUTE FUNCTION reject_second_partition()`); err != nil {
		t.Fatal(err)
	}
	report, err := retention.PurgePlatform(ctx, db, retention.DefaultPolicy(), time.Now(), 100)
	if err == nil || len(report.Records) != 1 || report.Records[0].Partition != "audit_platform_logs_y2001m01" {
		t.Fatalf("incomplete partition report: %+v, %v", report.Records, err)
	}
	if _, err := db.Exec("DROP TRIGGER reject_partition ON audit_platform_logs"); err != nil {
		t.Fatal(err)
	}
	report, err = retention.PurgePlatform(ctx, db, retention.DefaultPolicy(), time.Now(), 100)
	if err != nil || len(report.Records) != 1 || report.Records[0].Partition != "audit_platform_logs_y2001m02" {
		t.Fatalf("resumed partition report: %+v, %v", report.Records, err)
	}
}
