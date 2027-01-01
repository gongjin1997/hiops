package library_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"hiops/internal/artifact"
	"hiops/internal/environment/library"
	"hiops/internal/testkit"
)

// One piece of a file on its way to and from the database.
const piece = 512 << 10

func save(t *testing.T, db *sql.DB, key string, body io.Reader, size int64) error {
	t.Helper()
	file, err := (artifact.Store{DB: db}).Stage(t.Context(), artifact.Owner{Env: "main", Actor: "tester", Purpose: library.Purpose}, body)
	if err != nil {
		return err
	}
	if file.Size != size {
		return io.ErrUnexpectedEOF
	}
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err = library.Save(t.Context(), tx, "main", "tester", key, file.ID); err != nil {
		return err
	}
	return tx.Commit()
}

func openFile(t *testing.T, db *sql.DB, file library.Entry) io.Reader {
	t.Helper()
	reader, err := artifact.Open(t.Context(), db, "", "main", file.FileID)
	if err != nil {
		t.Fatal(err)
	}
	return reader
}

func put(t *testing.T, db *sql.DB, key string, content []byte) {
	t.Helper()
	if err := save(t, db, key, bytes.NewReader(content), int64(len(content))); err != nil {
		t.Fatal(err)
	}
}

func keys(t *testing.T, db *sql.DB, folder string, offset, limit int) (found []string) {
	t.Helper()
	entries, err := library.List(t.Context(), db, "main", folder, offset, limit)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Folder != strings.HasSuffix(e.Key, "/") || e.Modified.IsZero() {
			t.Fatalf("entry %+v", e)
		}
		found = append(found, e.Key)
	}
	return found
}

func TestValidKey(t *testing.T) {
	for _, key := range []string{"a", "packages/版本 %20.tar", "a.b/c", ".hidden", strings.Repeat("x", 4096)} {
		if !library.ValidKey(key) || !library.ValidFolder(key+"/") {
			t.Errorf("%q refused", key)
		}
	}
	for _, key := range []string{"", "/a", "a/", "a//b", "a/./b", "a/../b", "..", `a\b`, "a\x00b", "a\nb", "a\u202eb", " a", "a /b", "a\xff", strings.Repeat("x", 4097)} {
		if library.ValidKey(key) {
			t.Errorf("%q accepted", key)
		}
	}
	if !library.ValidFolder("") || library.ValidFolder("a") || library.ValidFolder("/") {
		t.Error("folder names")
	}
}

func TestFilesPostgres(t *testing.T) {
	db := testkit.Environment(t)
	ctx := t.Context()
	content := bytes.Repeat([]byte{0, 95, 255}, piece)
	put(t, db, "packages/版本 %20.tar", content)
	put(t, db, "packages/empty", nil)
	put(t, db, "packages/deep/1", []byte("one"))
	put(t, db, "readme", []byte("text"))

	if got := keys(t, db, "", 0, 10); !slices.Equal(got, []string{"packages/", "readme"}) {
		t.Fatal(got)
	}
	if got := keys(t, db, "packages/", 0, 10); !slices.Equal(got, []string{"packages/deep/", "packages/empty", "packages/版本 %20.tar"}) {
		t.Fatal(got)
	}
	if got := keys(t, db, "packages/", 1, 1); !slices.Equal(got, []string{"packages/empty"}) {
		t.Fatal(got)
	}
	if got := keys(t, db, "pack/", 0, 10); got != nil {
		t.Fatal(got)
	}

	file, err := library.Find(ctx, db, "main", "packages/版本 %20.tar")
	if err != nil || file.Size != int64(len(content)) || len(file.SHA256) != 64 {
		t.Fatalf("%+v %v", file, err)
	}
	if got, err := io.ReadAll(openFile(t, db, file)); err != nil || !bytes.Equal(got, content) {
		t.Fatal("streamed bytes differ", err)
	}
	empty, err := library.Find(ctx, db, "main", "packages/empty")
	if err != nil || empty.Size != 0 {
		t.Fatal(empty, err)
	}
	if got, err := io.ReadAll(openFile(t, db, empty)); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	for _, missing := range []string{"packages", "packages/", "none"} {
		if _, err := library.Find(ctx, db, "main", missing); !errors.Is(err, sql.ErrNoRows) {
			t.Fatal(missing, err)
		}

	}
}

func TestReplacedFileIsNeverMixedPostgres(t *testing.T) {
	db := testkit.Environment(t)
	put(t, db, "package", bytes.Repeat([]byte{1}, artifact.BlockBytes+piece))
	file, err := library.Find(t.Context(), db, "main", "package")
	if err != nil {
		t.Fatal(err)
	}
	reader := openFile(t, db, file)
	if _, err := io.ReadFull(reader, make([]byte, piece)); err != nil {
		t.Fatal(err)
	}
	put(t, db, "package", bytes.Repeat([]byte{2}, artifact.BlockBytes+piece))
	if rest, err := io.ReadAll(reader); err != nil || !bytes.Equal(rest, bytes.Repeat([]byte{1}, artifact.BlockBytes)) {
		t.Fatal("old reader mixed versions", err)
	}

}

func TestInterruptedUploadChangesNothingPostgres(t *testing.T) {
	db := testkit.Environment(t)
	put(t, db, "package", []byte("first"))
	broken := errors.New("connection lost")
	for _, test := range []struct {
		body io.Reader
		size int64
		want error
	}{
		{strings.NewReader("short"), 9, io.ErrUnexpectedEOF},
		{io.MultiReader(bytes.NewReader(make([]byte, piece)), errorReader{broken}), 2 * piece, broken},
		{strings.NewReader(""), 12 << 30, io.ErrUnexpectedEOF},
	} {
		if err := save(t, db, "package", test.body, test.size); !errors.Is(err, test.want) {
			t.Fatalf("%v, want %v", err, test.want)
		}
	}
	file, err := library.Find(t.Context(), db, "main", "package")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(openFile(t, db, file)); err != nil || string(got) != "first" {
		t.Fatal(string(got), err)
	}
}

func TestDeletePostgres(t *testing.T) {
	db := testkit.Environment(t)
	put(t, db, "folder/one", []byte("1"))
	put(t, db, "folder/two", []byte("2"))
	remove := func(ctx context.Context, key string) {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err = library.Delete(ctx, tx, "main", key); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	remove(t.Context(), "folder/")
	remove(t.Context(), "folder/one")
	if got := keys(t, db, "folder/", 0, 10); !slices.Equal(got, []string{"folder/two"}) {
		t.Fatal(got)
	}
}

type errorReader struct{ err error }

func (r errorReader) Read([]byte) (int, error) { return 0, r.err }
