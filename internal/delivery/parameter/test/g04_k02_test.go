package parameter_test

import (
	"testing"

	"hiops/internal/delivery/parameter"
	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/wire"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"hiops/internal/upgrade"
)

func TestK02ValidateAppScope(t *testing.T) {
	if got, ok := parameter.ValidateAppScope("main", "", "main"); !ok || got != "main" {
		t.Fatalf("expected current env allowed, got %q %v", got, ok)
	}
	if got, ok := parameter.ValidateAppScope("main", "", "all"); !ok || got != "ALL" {
		t.Fatalf("expected ALL normalized and allowed, got %q %v", got, ok)
	}
	if got, ok := parameter.ValidateAppScope("main", "", "other-env"); ok || got != "" {
		t.Fatalf("expected foreign app rejected, got %q %v", got, ok)
	}
	if got, ok := parameter.ValidateAppScope("main", "legacy-app", "legacy-app"); !ok || got != "legacy-app" {
		t.Fatalf("expected active header app allowed, got %q %v", got, ok)
	}
}

func TestK02MigrationV159OrphanGlobalParamLeftoverPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	ctx := t.Context()
	if _, err := db.ExecContext(ctx, wire.ProjectSchema+preparation.CatalogSchema+wire.LogSchema+preparation.PreparationSchema+store.EnvTableRenamesDDL+upgrade.UpgradeLeftoversSchema+`
CREATE TABLE IF NOT EXISTS env_environments(id text PRIMARY KEY, name text NOT NULL DEFAULT '');
INSERT INTO env_environments(id, name) VALUES('main', '默认环境') ON CONFLICT DO NOTHING;
INSERT INTO delivery_parameter_versions(id, key_name, key_value, parameter_type, appid, version_tag, version_time)
VALUES
  ('p-ok-env', 'VALID_KEY', '1', 'global', 'main', 'last', 1),
  ('p-ok-all', 'SHARED_KEY', '2', 'global', 'ALL', 'last', 1),
  ('p-orphan', 'GHOST_KEY', '3', 'global', 'ghost-app', 'last', 1);
`); err != nil {
		t.Fatal(err)
	}
	// Apply v159 twice to confirm idempotency and non-deletion of orphan row.
	for i := 0; i < 2; i++ {
		if _, err := db.ExecContext(ctx, parameter.ParamHistoryAndOrphanCheckSchema); err != nil {
			t.Fatalf("apply v159 run %d: %v", i+1, err)
		}
	}
	var leftoverCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM upgrade_leftovers WHERE migration=159 AND category='orphan_delivery_param' AND item_key='ghost-app/GHOST_KEY'`).Scan(&leftoverCount); err != nil {
		t.Fatal(err)
	}
	if leftoverCount != 1 {
		t.Fatalf("expected exactly 1 orphan leftover recorded, got %d", leftoverCount)
	}
	var orphanStillPresent int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM delivery_parameter_versions WHERE id='p-orphan'`).Scan(&orphanStillPresent); err != nil {
		t.Fatal(err)
	}
	if orphanStillPresent != 1 {
		t.Fatalf("K02 must not auto-delete orphan parameter, got count=%d", orphanStillPresent)
	}
}
