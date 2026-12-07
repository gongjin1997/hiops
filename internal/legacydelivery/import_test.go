package legacydelivery

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestDeliveryDataMigration(t *testing.T) {
	if os.Getenv("ORACLE_DB_EXPORT") != "" {
		t.Run("released-data", testReleasedDeliveryDataImport)
	}
	db := isolatedDB(t)
	ctx := context.Background()
	dir := t.TempDir()
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name+".jsonl"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const original = `{"id":"p","name":"历史工程","version":"1","type":"deploy","stage":null,"description":"","created_time":"2024-01-02 03:04:05"}`
	write("deploy_project", original)
	write("deploy_progress", `{"id":"p","deploy_preparation":"{\"9\":{}}","operate_history":"[]"}`)
	write("deploy_service_log", `{"id":"log","project_id":"p","service_id":"s","app_id":"app","deploy_type":"ECS","batch_id":1,"status":"success","deploy_level":"2"}`)
	count := func(want int) {
		t.Helper()
		var n int
		if e := db.QueryRow("SELECT count(*) FROM legacy_deploy_project").Scan(&n); e != nil || n != want {
			t.Fatal(n, e)
		}
	}
	before, err := ImportDirectory(ctx, db, dir, true)
	if err != nil || len(before) != 3 || before[1].Inserted != 1 {
		t.Fatal(before, err)
	}
	count(0)
	fst, err := ImportDirectory(ctx, db, dir, false)
	if err != nil || len(fst) != 3 || fst[0].Inserted != 1 {
		t.Fatal(fst, err)
	}
	count(1)
	again, err := ImportDirectory(ctx, db, dir, false)
	if err != nil || again[0].Unchanged != 1 || again[2].Unchanged != 1 {
		t.Fatal(again, err)
	}
	var valid bool
	if err = db.QueryRow(`SELECT p.description='' AND p.stage IS NULL AND p.created_time='2024-01-02 03:04:05'::timestamp AND d.deploy_preparation='{"9":{}}' AND l.deploy_level='2' FROM legacy_deploy_project p JOIN legacy_deploy_progress d ON d.id=p.id JOIN legacy_deploy_service_log l ON l.project_id=p.id`).Scan(&valid); err != nil || !valid {
		t.Fatal(valid, err)
	}
	write("deploy_project", original+"\n"+`{"id":"p2","name":"附加","version":"1"}`)
	write("deploy_progress", `{"id":"p","description":"不同的内容"}`)
	if _, err = ImportDirectory(ctx, db, dir, false); err == nil {
		t.Fatal("expected conflict")
	}
	count(1)
	write("deploy_progress", `{"id":"p2","unknown_input":"x"}`)
	if _, err = ImportDirectory(ctx, db, dir, false); err == nil {
		t.Fatal("expected unknown column rejection")
	}
	count(1)
}
func testReleasedDeliveryDataImport(t *testing.T) {
	dir := os.Getenv("ORACLE_DB_EXPORT")
	db := isolatedDB(t)
	counts, err := ImportDirectory(context.Background(), db, dir, false)
	if err != nil || len(counts) != 5 {
		t.Fatal(counts, err)
	}
	var n int
	if err = db.QueryRow("SELECT count(*) FROM legacy_deploy_service_log WHERE service_name='网关' AND deploy_level='2'").Scan(&n); err != nil || n != 3 {
		t.Fatal(n, err)
	}
	if n, e := ImportDirectory(context.Background(), db, dir, false); e != nil || len(n) != 5 || n[3].Unchanged != 4 {
		t.Fatal(n, e)
	}
}
