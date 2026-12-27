package objectstore_test

import (
	"testing"

	"hiops/internal/objectstore"
)

// The connection test of the built-in library reads the table once.
func TestNativeLibraryProbe(t *testing.T) {
	db := nativeTestDB(t)
	if err := objectstore.Native(db, "app").Probe(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE software_transfer_files CASCADE`); err != nil {
		t.Fatal(err)
	}
	if err := objectstore.Native(db, "app").Probe(t.Context()); err == nil {
		t.Fatal("missing table not reported")
	}
}
