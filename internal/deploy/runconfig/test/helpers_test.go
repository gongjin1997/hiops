package runconfig_test

import (
	"database/sql"
	"testing"

	"hiops/internal/deploy/contract"
	"hiops/internal/software"
	"hiops/internal/testkit"
)

func modelDB(t *testing.T) *sql.DB {
	t.Helper()
	db := testkit.Postgres(t)
	if _, err := db.Exec(contract.SplitSchema + software.UnifiedArtifactSchema); err != nil {
		t.Fatal(err)
	}
	return db
}
