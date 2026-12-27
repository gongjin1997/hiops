package app_test

import (
	"testing"

	"hiops/internal/app"
	"hiops/internal/store"
)

func TestInventoryTargetIndexMigrationPostgres(t *testing.T) {
	migrations := app.SchemaMigrations()
	i := 0
	for i < len(migrations) && migrations[i].Version < 202 {
		i++
	}
	if i == 0 || i == len(migrations) || migrations[i].Version != 202 || migrations[i-1].Version != 201 || migrations[i].PerEnvironment {
		t.Fatal("expected a platform index migration following 201")
	}
	for _, mode := range []string{"fresh", "upgrade"} {
		t.Run(mode, func(t *testing.T) {
			db := environmentTestDB(t)
			ctx := t.Context()
			tx, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if mode == "upgrade" {
				if err := store.ApplyMigrations(ctx, tx, migrations[:i]); err != nil {
					t.Fatal(err)
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO delivery_live_inventory(env_id,service_name,target_key,version,previous_version)
 VALUES('a','svc','host-1','2','1'),('a','web','host-1','3','2'),('b','svc','host-1','4','3')`); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				if err := store.ApplyMigrations(ctx, tx, migrations[:i+1]); err != nil {
					t.Fatal(err)
				}
				var valid bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM pg_index
 WHERE indrelid='delivery_live_inventory'::regclass
   AND indexrelid=to_regclass('delivery_live_inventory_target_idx')
   AND indisvalid AND NOT indisunique AND indnkeyatts=2
   AND pg_get_indexdef(indexrelid,1,true)='env_id' AND pg_get_indexdef(indexrelid,2,true)='target_key')`).Scan(&valid); err != nil || !valid {
					t.Fatalf("inventory target index missing or invalid: %v", err)
				}
				if mode == "upgrade" {
					var got string
					if err := tx.QueryRowContext(ctx, `SELECT string_agg(env_id||'/'||service_name||'/'||version||'/'||previous_version,',' ORDER BY env_id,service_name)
 FROM delivery_live_inventory WHERE target_key='host-1'`).Scan(&got); err != nil || got != "a/svc/2/1,a/web/3/2,b/svc/4/3" {
						t.Fatalf("inventory after upgrade=%q err=%v", got, err)
					}
				}
			}
		})
	}
}
