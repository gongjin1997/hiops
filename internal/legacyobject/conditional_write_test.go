package legacyobject

import (
	"crypto/sha256"
	"errors"
	"strings"
	"testing"
)

func TestNativePutAtVersionChecksExistingContents(t *testing.T) {
	db := nativeTestDB(t)
	ctx := t.Context()
	store := Native(db, "conditional")
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	bound := store.WithTx(tx)
	const name = "package.bin"
	if err := bound.PutStreamAtVersion(ctx, "", name, strings.NewReader("old"), 3, ObjectVersion{}); err != nil {
		t.Fatal(err)
	}
	if err := bound.PutStreamAtVersion(ctx, "", name, strings.NewReader("bad"), 3, ObjectVersion{}); !errors.Is(err, ErrObjectVersionChanged) {
		t.Fatal(err)
	}
	old := ObjectVersion{Exists: true, SHA256: sha256.Sum256([]byte("old"))}
	if err := bound.PutStreamAtVersion(ctx, "", name, strings.NewReader("new"), 3, old); err != nil {
		t.Fatal(err)
	}
	if err := bound.PutStreamAtVersion(ctx, "", name, strings.NewReader("bad"), 3, old); !errors.Is(err, ErrObjectVersionChanged) {
		t.Fatal(err)
	}
	newer := ObjectVersion{Exists: true, SHA256: sha256.Sum256([]byte("new"))}
	if err := bound.PutStreamAtVersion(ctx, "", name, strings.NewReader("short"), 9, newer); !errors.Is(err, ErrObjectSizeMismatch) {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	bytes, err := store.Get(ctx, "", name)
	if err != nil || string(bytes) != "new" {
		t.Fatal(string(bytes), err)
	}
}
