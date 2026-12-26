package configcenter_test

import (
	"database/sql"
	"testing"

	"hiops/internal/configcenter"
	"hiops/internal/testkit"
)

func TestDeploymentConfigWriteLocksPerEnvironmentPostgres(t *testing.T) {
	a, b := testkit.Postgres(t), testkit.Postgres(t)
	for _, db := range []*sql.DB{a, b} {
		if _, err := db.Exec(configcenter.SplitSchema); err != nil {
			t.Fatal(err)
		}
	}
	begin := func(db *sql.DB) *sql.Tx {
		t.Helper()
		tx, err := db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { tx.Rollback() })
		return tx
	}
	probe := func(db *sql.DB, want bool) {
		t.Helper()
		tx := begin(db)
		defer tx.Rollback()
		if yes, err := configcenter.TryLockDeploymentConfigs(t.Context(), tx); err != nil || yes != want {
			t.Fatalf("configuration write lock: got %t want %t: %v", yes, want, err)
		}
	}
	held := begin(a)
	if yes, err := configcenter.TryLockDeploymentConfigs(t.Context(), held); err != nil || !yes {
		t.Fatal(yes, err)
	}
	probe(a, false)
	probe(b, true)
	if err := held.Commit(); err != nil {
		t.Fatal(err)
	}
	probe(a, true)
}
