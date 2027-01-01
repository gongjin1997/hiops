package artifact_test

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"hiops/internal/artifact"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

func TestBackupMinIOOfflineRestore(t *testing.T) {
	db := testkit.Environment(t)
	db.SetMaxOpenConns(1)
	ctx := t.Context()
	// Both targets contain the same block. Restore must preserve both files.
	local := artifact.Store{DB: db}
	body := bytes.Repeat([]byte{0, 255}, artifact.BlockBytes/2)
	staged, err := local.Stage(ctx, owner, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	original := publish(t, local, staged.ID)
	remote := bucket(t, db)
	imported, err := remote.Stage(ctx, owner, io.MultiReader(bytes.NewReader(body), strings.NewReader("tail")))
	if err != nil {
		t.Fatal(err)
	}
	second := publish(t, remote, imported.ID)
	upload, err := remote.Begin(ctx, owner, int64(len(body)+3), store.SHA256Hex(append(body, []byte("end")...)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = remote.Put(ctx, owner, upload.ID, 0, body, original.SHA256); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	if err := remote.Export(ctx, &archive); err != nil {
		t.Fatal(err)
	}
	if archive.Len() != len(body)+4 {
		t.Fatal("duplicate external block or missing tail", archive.Len())
	}
	// The original store cannot be contacted when restoring a portable copy.
	if _, err := db.Exec("UPDATE env_file_stores SET endpoint='http://127.0.0.1:1'"); err != nil {
		t.Fatal(err)
	}
	bad := bytes.Clone(archive.Bytes())
	bad[len(bad)-1] ^= 1
	for _, data := range [][]byte{bad, archive.Bytes()[:archive.Len()-1], append(bytes.Clone(archive.Bytes()), 0)} {
		if err := artifact.RestoreLocal(ctx, db, bytes.NewReader(data)); !errors.Is(err, artifact.ErrIntegrity) {
			t.Fatalf("invalid backup: %v", err)
		}
	}
	if err := artifact.RestoreLocal(ctx, db, &archive); err != nil {
		t.Fatal(err)
	}
	if _, err := local.Put(ctx, owner, upload.ID, int64(len(body)), []byte("end"), store.SHA256Hex([]byte("end"))); err != nil {
		t.Fatal(err)
	}
	for _, f := range []artifact.File{original, second, publish(t, local, upload.ID)} {
		got, err := artifact.Open(ctx, db, "", owner.Env, f.ID)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(got)
		if err != nil || f.SHA256 != store.SHA256Hex(data) {
			t.Fatalf("restored file digest: %v", err)
		}
	}
	var total, external int
	if err := db.QueryRow("SELECT count(*),count(*) FILTER (WHERE target<>'') FROM artifact_blocks").Scan(&total, &external); err != nil || total != 3 || external != 0 {
		t.Fatal(total, external, err)
	}
}

func TestBackupVerifiesLocal(t *testing.T) {
	db := testkit.Environment(t)
	s := artifact.Store{DB: db}
	ctx := t.Context()
	f, err := s.Stage(ctx, owner, strings.NewReader("fixture"))
	if err != nil {
		t.Fatal(err)
	}
	publish(t, s, f.ID)
	if err = s.Export(ctx, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE artifact_blocks SET body='changed'"); err != nil {
		t.Fatal(err)
	}
	if err = s.Export(ctx, io.Discard); !errors.Is(err, artifact.ErrIntegrity) {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE artifact_blocks SET body='fixture'; DELETE FROM artifact_parts"); err != nil {
		t.Fatal(err)
	}
	if err = artifact.RestoreLocal(ctx, db, strings.NewReader("")); !errors.Is(err, artifact.ErrIntegrity) {
		t.Fatal(err)
	}
}

func TestSpoolIndependentReaders(t *testing.T) {
	const data = "select '主机';\n"
	f, err := artifact.Spool(strings.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err = f.Seek(1, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	for _, r := range []io.Reader{f.Reader(), f.Reader()} {
		raw, err := io.ReadAll(r)
		if err != nil || string(raw) != data {
			t.Fatal("unexpected file content", err)
		}
	}
	if pos, err := f.Seek(0, io.SeekCurrent); err != nil || pos != 1 {
		t.Fatal("independent read changed parser offset", pos, err)
	}
}
