package objectstore_test

import (
	"errors"
	"hiops/internal/objectstore"
	"strings"
	"testing"
)

func TestNativeCreateObjectNeverReplaces(t *testing.T) {
	db := nativeTestDB(t)
	ctx := t.Context()
	store := objectstore.Native(db, "conditional")
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	bound := store.WithTx(tx)
	const name = "package.bin"
	if err := bound.CreateObject(ctx, "", name, strings.NewReader("short"), 9); !errors.Is(err, objectstore.ErrObjectSizeMismatch) {
		t.Fatal(err)
	}
	if err := bound.CreateObject(ctx, "", name, strings.NewReader("new"), 3); err != nil {
		t.Fatal(err)
	}
	if err := bound.CreateObject(ctx, "", name, strings.NewReader("bad"), 3); !errors.Is(err, objectstore.ErrObjectExists) {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	bytes, err := store.GetLimited(ctx, "", name, 100)
	if err != nil || string(bytes) != "new" {
		t.Fatal(string(bytes), err)
	}
}
