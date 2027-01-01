package version_test

import (
	"database/sql"
	"testing"

	"hiops/internal/testkit/sampleproduct"
)

func execVersionFixture(t *testing.T, db *sql.DB, stmt string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), stmt, args...); err != nil {
		t.Fatal(err)
	}
}

func seedVisibleVersions(t *testing.T, h *sampleproduct.ClusterHarness) {
	t.Helper()
	execVersionFixture(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,status,manifest_sha256,description)
 VALUES ('platform','sample','v2','ready','sample','private-fixture'),
 ('local','sample','v1','ready','sample','private-fixture'),
 ('other','sample','v0','ready','sample','private-fixture'),
 ('busy','sample','v3','importing','sample','private-fixture'),
 ('empty','sample','v4','ready','sample','private-fixture')`)
}
