package schema_test

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/lib/pq"

	"hiops/internal/schema"
	"hiops/internal/testkit"
)

func requireCheckViolation(t *testing.T, db *sql.DB, statement string, args ...any) {
	t.Helper()
	_, err := db.ExecContext(t.Context(), statement, args...)
	var pgErr *pq.Error
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
		t.Fatalf("expected check constraint for %s (%v), got %v", statement, args, err)
	}
}

func TestInventoryTargetIndexPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	if err := create(t, db); err != nil {
		t.Fatal(err)
	}
	var valid bool
	if err := db.QueryRowContext(t.Context(), `SELECT EXISTS(SELECT FROM pg_index
 WHERE indrelid='delivery_live_inventory'::regclass
   AND indisvalid AND NOT indisunique AND indnkeyatts=2 AND indpred IS NULL
   AND pg_get_indexdef(indexrelid,1,true)='environment_id' AND pg_get_indexdef(indexrelid,2,true)='target_key')`).Scan(&valid); err != nil || !valid {
		t.Fatalf("inventory target index missing or invalid: %v", err)
	}
}

// 同一组列只需唯一索引，重复维护普通索引会增加节点登记和清理的写入量。
func TestNodeEnvironmentIndexPostgres(t *testing.T) {
	db := testkit.Platform(t)
	var count int
	var unique bool
	err := db.QueryRowContext(t.Context(), `SELECT count(*),coalesce(bool_and(indisunique),false)
 FROM pg_index WHERE indrelid='node_agents'::regclass AND indisvalid AND indnatts=2
 AND indpred IS NULL AND pg_get_indexdef(indexrelid,1,true)='environment_id'
 AND pg_get_indexdef(indexrelid,2,true)='id'`).Scan(&count, &unique)
	if err != nil || count != 1 || !unique {
		t.Fatalf("环境和节点编号应只有一个唯一索引，实际 %d 个，全为唯一 %v，错误 %v", count, unique, err)
	}
}

func TestDeliveryProjectStatusPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	if err := create(t, db); err != nil {
		t.Fatal(err)
	}
	testkit.AddEnvironment(t, db, "e")
	const insert = `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status) VALUES($1,'e',$1,'sample','deploy',$1)`
	for _, status := range []string{"draft", "planned", "running", "stopped", "pending_verification", "verifying", "verify_failed", "pending_acceptance", "accepted", "failed", "abandoned"} {
		if _, err := db.ExecContext(t.Context(), insert, status); err != nil {
			t.Fatalf("%s: %v", status, err)
		}
	}
	requireCheckViolation(t, db, insert, "approved")
}

func TestPlanRollbackTimeoutPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	if err := create(t, db); err != nil {
		t.Fatal(err)
	}
	testkit.AddEnvironment(t, db, "e")
	_, err := db.ExecContext(t.Context(), `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status)
 VALUES ('p','e','one','sample','rollback','planned');
 INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,service_name,target_key,action) VALUES('i','p','e','db','db-1','rollback')`)
	if err != nil {
		t.Fatal(err)
	}
	var timeout int
	if err := db.QueryRowContext(t.Context(), "SELECT rollback_timeout_seconds FROM delivery_v2_plan_items WHERE id='i'").Scan(&timeout); err != nil || timeout != 0 {
		t.Fatalf("default timeout: %d %v", timeout, err)
	}
	const update = "UPDATE delivery_v2_plan_items SET rollback_timeout_seconds=$1 WHERE id='i'"
	if _, err := db.ExecContext(t.Context(), update, 86400); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []int{-1, 86401} {
		requireCheckViolation(t, db, update, invalid)
	}
}

func TestUpgradeCancelStatusPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	if err := create(t, db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO iam_users(id,username,name,password_hash) VALUES('actor','cancel-test','Cancel','fixture')`); err != nil {
		t.Fatal(err)
	}
	_, err := db.ExecContext(t.Context(), `INSERT INTO upgrade_records(id,version,schema_version,bundle_digest,binary_digest,requested_by,status,stage,message,finished_at)
 VALUES ('abandoned','1.0.0.1',$1,repeat('a',64),repeat('b',64),'actor','canceled','end','canceled',now())`, schema.Version)
	if err != nil {
		t.Fatal(err)
	}
	for _, set := range []string{"finished_at=NULL", "status='other'", "status='success'", "run_token='stale'", "stage='install'", "run_started_at=now()", "confirmed_by='actor'"} {
		requireCheckViolation(t, db, "UPDATE upgrade_records SET "+set+" WHERE id='abandoned'")
	}
}
