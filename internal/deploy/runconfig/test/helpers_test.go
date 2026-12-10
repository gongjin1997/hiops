package runconfig_test

import (
	"database/sql"
	"testing"

	"hiops/internal/deploy/contract"
	"hiops/internal/software"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

func modelDB(t *testing.T) *sql.DB {
	t.Helper()
	db := testkit.Postgres(t)
	const deployDocDDL = `CREATE TABLE IF NOT EXISTS ` + store.LegacyTablePrefix + `deployment_doc (
 family text NOT NULL, id text NOT NULL, payload jsonb NOT NULL CHECK(jsonb_typeof(payload)='object'), seq bigint GENERATED ALWAYS AS IDENTITY, PRIMARY KEY(family,id)
);`
	if _, err := db.Exec(deployDocDDL + contract.Schema + software.UnifiedArtifactSchema); err != nil {
		t.Fatal(err)
	}
	return db
}
