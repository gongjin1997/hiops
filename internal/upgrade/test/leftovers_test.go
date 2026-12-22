package upgrade_test

import (
	"strings"
	"testing"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/testkit"
	"hiops/internal/upgrade"
)

func TestUpgradeLeftoversMigrationV144ThreeWayAndCRUDPostgres(t *testing.T) {
	ctx := t.Context()

	// 1. Fresh install + idempotent replay
	freshDB := testkit.Postgres(t)
	if _, err := freshDB.ExecContext(ctx, upgrade.UpgradeLeftoversSchema); err != nil {
		t.Fatalf("v144 fresh install failed: %v", err)
	}
	if _, err := freshDB.ExecContext(ctx, upgrade.UpgradeLeftoversSchema); err != nil {
		t.Fatalf("v144 idempotent replay failed: %v", err)
	}

	// 2. Step upgrade from v143 upgrade_leftovers with existing data preserved
	stepDB := testkit.Postgres(t)
	if _, err := stepDB.ExecContext(ctx, `
CREATE TABLE upgrade_leftovers (
  id bigserial PRIMARY KEY,
  migration int NOT NULL,
  source text NOT NULL,
  item_key text NOT NULL,
  reason text NOT NULL,
  payload jsonb NOT NULL,
  recorded_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO upgrade_leftovers(migration, source, item_key, reason, payload)
VALUES (143, 'iam_memberships', 'main:u-1', '冲突以角色绑定为准', '{"membershipRole":"admin"}'::jsonb);
`); err != nil {
		t.Fatalf("seed v143 table: %v", err)
	}
	if _, err := stepDB.ExecContext(ctx, upgrade.UpgradeLeftoversSchema); err != nil {
		t.Fatalf("v144 step upgrade failed: %v", err)
	}
	// Apply unified audit table for ResolveLeftoverTx audit write.
	if _, err := stepDB.ExecContext(ctx, `CREATE OR REPLACE FUNCTION deny_frozen_overwrite() RETURNS trigger AS $$ BEGIN RAISE EXCEPTION 'frozen'; END; $$ LANGUAGE plpgsql;`); err != nil {
		t.Fatalf("seed deny_frozen_overwrite: %v", err)
	}
	if _, err := stepDB.ExecContext(ctx, audit.UnifiedAuditSchema); err != nil {
		t.Fatalf("seed audit schema: %v", err)
	}
	if _, err := stepDB.ExecContext(ctx, audit.PartitionRetentionSchema); err != nil {
		t.Fatalf("seed audit partition schema: %v", err)
	}
	if _, err := stepDB.ExecContext(ctx, audit.SignKeyIDSchema); err != nil {
		t.Fatalf("seed audit sign key id schema: %v", err)
	}
	if err := audit.InitAuditStorage(ctx, stepDB); err != nil {
		t.Fatalf("init audit storage: %v", err)
	}

	// Verify existing v143 row got backfilled category and survived intact.
	list, err := upgrade.ListLeftovers(ctx, stepDB, upgrade.LeftoverFilter{})
	if err != nil {
		t.Fatalf("ListLeftovers: %v", err)
	}
	if list.UnresolvedCount != 1 || len(list.Items) != 1 || list.Items[0].Category != "iam_membership_conflict" {
		t.Fatalf("unexpected step-upgraded leftover list: %+v", list)
	}

	// Idempotent upsert must not duplicate.
	tx, err := stepDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := upgrade.UpsertLeftoverTx(ctx, tx, upgrade.LeftoverInput{
			Migration:     144,
			Category:      "sendapi_reauth",
			EnvironmentID: "main",
			Source:        "deploy_templates",
			ItemKey:       "tpl-1",
			Reason:        "原网关签名步骤需重新配置认证",
			Payload:       map[string]any{"steps": 2},
		}); err != nil {
			t.Fatalf("UpsertLeftoverTx: %v", err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	list2, err := upgrade.ListLeftovers(ctx, stepDB, upgrade.LeftoverFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if list2.UnresolvedCount != 2 || len(list2.Items) != 2 {
		t.Fatalf("expected 2 unresolved leftovers after idempotent upsert, got %+v", list2)
	}

	// Resolve second item and verify signed audit row written inside tx.
	tx2, err := stepDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := upgrade.ResolveLeftoverTx(ctx, tx2, list2.Items[0].ID, httpx.Actor{
		ID:       "admin-1",
		Username: "admin",
	}, strings.Repeat("核", 1000))
	if err != nil {
		t.Fatalf("ResolveLeftoverTx: %v", err)
	}
	if err := tx2.Commit(); err != nil {
		t.Fatal(err)
	}
	if resolved.ResolvedAt == nil || resolved.ResolvedBy != "admin-1" || resolved.ResolutionNote != strings.Repeat("核", 1000) {
		t.Fatalf("expected resolved metadata, got %+v", resolved)
	}

	// Double resolve must conflict (409).
	tx3, err := stepDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = upgrade.ResolveLeftoverTx(ctx, tx3, resolved.ID, httpx.Actor{ID: "admin-1", Username: "admin"}, "repeat")
	_ = tx3.Rollback()
	if err == nil {
		t.Fatal("expected second resolve to return 409 conflict")
	}

	// Verify audit entry recorded.
	var auditCnt int
	if err := stepDB.QueryRowContext(ctx, `SELECT count(*) FROM audit_platform_logs WHERE action='system.upgrade.leftover.resolve'`).Scan(&auditCnt); err != nil || auditCnt != 1 {
		t.Fatalf("expected 1 resolve platform audit entry, got cnt=%d err=%v", auditCnt, err)
	}
	// The count query groups unclassified historical records under "general".
	// Filtering by that label must page through the same set, including blank categories.
	if _, err := stepDB.ExecContext(ctx, `INSERT INTO upgrade_leftovers(migration, category, source, item_key, reason, payload)
 SELECT 144, CASE WHEN i%2=0 THEN '' ELSE 'general' END, 'fixture', i::text, '待核对', '{}'::jsonb FROM generate_series(1,101) i`); err != nil {
		t.Fatal(err)
	}
	f := upgrade.LeftoverFilter{Category: "general", Limit: 100}
	first, err := upgrade.ListLeftovers(ctx, stepDB, f)
	if err != nil || len(first.Items) != 100 || first.CategoryCounts["general"] != 101 ||
		!first.HasMore || first.NextCursor != first.Items[99].ID || first.UnresolvedCount != 102 {
		t.Fatalf("first general page: %d items, %v", len(first.Items), err)
	}
	f.Before = first.NextCursor
	tail, err := upgrade.ListLeftovers(ctx, stepDB, f)
	if err != nil || len(tail.Items) != 1 || tail.Items[0].ID >= f.Before || tail.HasMore || tail.NextCursor != 0 {
		t.Fatalf("last general page: %d items, %v", len(tail.Items), err)
	}
	_ = iam.SingleSourceAuthzSchema
}
