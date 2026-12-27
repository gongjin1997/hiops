package apicall_test

import (
	"errors"
	"strings"
	"testing"

	"hiops/internal/deploy/apicall"
	"hiops/internal/testkit"

	"github.com/lib/pq"
)

// TestAPICallRuleSoftDeleteMigrationPostgres: migration 193 (D61) on a table
// that already holds rules keeps every row live, replaces the name constraint
// with a unique index over rules that are not deleted, and can run again. It
// does nothing where the table does not exist.
func TestAPICallRuleSoftDeleteMigrationPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	if _, err := db.Exec(apicall.APICallRuleSoftDeleteSchema); err != nil {
		t.Fatalf("migration without the table: %v", err)
	}
	if _, err := db.Exec(strings.ReplaceAll(apicall.APICallRuleSchema, "deploy_api_call_rules", "env_api_call_rules")); err != nil {
		t.Fatal(err)
	}
	// Installed environment schemas carry the renamed name constraint.
	var named int
	if err := db.QueryRow(`SELECT count(*) FROM pg_constraint WHERE conrelid='env_api_call_rules'::regclass AND conname='env_api_call_rules_app_id_name_key'`).Scan(&named); err != nil || named != 1 {
		t.Fatalf("name constraint before upgrade=%d err=%v", named, err)
	}
	insert := func(id, name string) error {
		_, err := db.Exec(`INSERT INTO env_api_call_rules(id,app_id,name,https_prefix,auth_type) VALUES($1,'app','`+name+`','https://a.example.invalid/','none')`, id)
		return err
	}
	for _, id := range []string{"r1", "r2"} {
		if err := insert(id, "rule-"+id); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if _, err := db.Exec(apicall.APICallRuleSoftDeleteSchema); err != nil {
			t.Fatalf("migration 193: %v", err)
		}
	}
	var live int
	if err := db.QueryRow(`SELECT count(*) FROM env_api_call_rules WHERE deleted_at IS NULL AND deleted_by=''`).Scan(&live); err != nil || live != 2 {
		t.Fatalf("existing rules after upgrade=%d err=%v", live, err)
	}
	var constraints int
	if err := db.QueryRow(`SELECT count(*) FROM pg_constraint WHERE conrelid='env_api_call_rules'::regclass AND contype='u'`).Scan(&constraints); err != nil || constraints != 0 {
		t.Fatalf("name constraint still there: %d err=%v", constraints, err)
	}
	var partial string
	if err := db.QueryRow(`SELECT indexdef FROM pg_indexes WHERE schemaname=current_schema() AND tablename='env_api_call_rules' AND indexname='env_api_call_rules_app_id_name_key'`).Scan(&partial); err != nil ||
		!strings.Contains(partial, "UNIQUE") || !strings.Contains(partial, "deleted_at IS NULL") {
		t.Fatalf("partial unique index=%q err=%v", partial, err)
	}
	var pqErr *pq.Error
	if err := insert("r3", "rule-r1"); !errors.As(err, &pqErr) || pqErr.Code != "23505" {
		t.Fatalf("two live rules share a name: %v", err)
	}
	if _, err := db.Exec(`UPDATE env_api_call_rules SET deleted_at=now(), deleted_by='admin' WHERE id='r1'`); err != nil {
		t.Fatal(err)
	}
	if err := insert("r3", "rule-r1"); err != nil {
		t.Fatalf("deleted rule still holds its name: %v", err)
	}
}
