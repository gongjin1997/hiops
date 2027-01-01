package artifact_test

import (
	"bytes"
	"database/sql"
	"errors"
	"io"
	"strings"
	"testing"

	"hiops/internal/artifact"
	"hiops/internal/keyring"
	"hiops/internal/keyring/rotate"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

func TestPrivateFileMinIORotationOfflineRestorePostgres(t *testing.T) {
	db := testkit.Environment(t)
	s := bucket(t, db)
	ctx := t.Context()
	cfg := artifact.Owner{Env: "main", Actor: "u", Purpose: artifact.Configuration}
	const marker = "SYNTHETIC_PRIVATE_SETTINGS"
	body := []byte(marker + strings.Repeat("x", artifact.BlockBytes-1-len(marker)) + "新\n" + marker)
	size, digest := int64(len(body)), store.SHA256Hex(body)
	noKey := artifact.Store{DB: db}
	if _, err := noKey.Begin(ctx, cfg, size, digest); !errors.Is(err, artifact.ErrStorage) {
		t.Fatal("unprotected write", err)
	}
	u, err := s.Begin(ctx, cfg, size, digest)
	if err != nil {
		t.Fatal(err)
	}
	put := func(offset int64, part []byte) artifact.Upload {
		t.Helper()
		got, e := s.Put(ctx, cfg, u.ID, offset, part, store.SHA256Hex(part))
		if e != nil {
			t.Fatal(e)
		}
		return got
	}
	first := body[:artifact.BlockBytes]
	put(0, first)
	var hash string
	if err = db.QueryRow(`SELECT p.sha256 FROM artifact_parts p JOIN artifact_files f ON f.id=p.file_id WHERE p.file_id=$1 AND octet_length(f.text_tail)>3 AND p.plain_sha256=$2 AND p.plain_size=$3`, u.ID, store.SHA256Hex(first), len(first)).Scan(&hash); err != nil || hash == store.SHA256Hex(first) {
		t.Fatal("exposed tail or unencrypted block", err)
	}
	previous := s.Key
	next := strings.Repeat("42", 32)
	both, err := keyring.New("next", map[string]string{keyring.DefaultKeyID: previous, "next": next})
	if err != nil {
		t.Fatal(err)
	}
	if r, e := rotate.RotateAll(ctx, db, both, 1); e != nil || r.TotalRotated < 2 {
		t.Fatal("data key or MinIO credentials were not rewrapped", e, r.TotalRotated)
	}
	s.Key, err = keyring.EncodeSpec("next", map[string]string{"next": next})
	if err != nil {
		t.Fatal(err)
	}
	resumed, err := s.Begin(ctx, cfg, size, digest)
	if err != nil || resumed.ID != u.ID || resumed.Size != artifact.BlockBytes {
		t.Fatal("resume", err)
	}
	if duplicate := put(0, first); duplicate.Size != resumed.Size {
		t.Fatal("repeated private part changed the offset")
	}
	sealed := put(artifact.BlockBytes, body[artifact.BlockBytes:])
	if !sealed.Ready() || !sealed.Nonblank || sealed.SHA256 != digest {
		t.Fatal("invalid file after split UTF-8 or rotation")
	}
	testkit.InTx(t, db, func(tx *sql.Tx) error {
		_, err := artifact.Publish(ctx, tx, cfg, u.ID)
		return err
	})
	if _, e := artifact.Open(ctx, db, previous, cfg.Env, u.ID); !errors.Is(e, artifact.ErrIntegrity) {
		t.Fatal("retired key accepted", e)
	}
	verify := func() {
		t.Helper()
		r, e := artifact.Open(ctx, db, s.Key, cfg.Env, u.ID)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = r.Seek(artifact.BlockBytes-2, io.SeekStart); e != nil {
			t.Fatal(e)
		}
		suffix, e := io.ReadAll(r)
		if e != nil || !bytes.Equal(suffix, body[artifact.BlockBytes-2:]) {
			t.Fatal("ranged decode", e)
		}
		if _, e = r.Seek(0, io.SeekStart); e != nil {
			t.Fatal(e)
		}
		got, e := io.ReadAll(r)
		if e != nil || !bytes.Equal(got, body) {
			t.Fatal("whole file decode", e)
		}
	}
	verify()
	var backup bytes.Buffer
	if e := s.Export(ctx, &backup); e != nil || backup.Len() <= len(body) || bytes.Contains(backup.Bytes(), []byte(marker)) {
		t.Fatal("private backup is damaged or unencrypted", e)
	}
	if e := artifact.RestoreLocal(ctx, db, &backup); e != nil {
		t.Fatal(e)
	}
	verify()
	if _, e := db.Exec(`UPDATE artifact_blocks SET body=set_byte(body,0,get_byte(body,0)#1) WHERE sha256=$1`, hash); e != nil {
		t.Fatal(e)
	}
	r, e := artifact.Open(ctx, db, s.Key, cfg.Env, u.ID)
	if e != nil {
		t.Fatal(e)
	}
	if n, e := r.Read(make([]byte, 10)); n != 0 || !errors.Is(e, artifact.ErrIntegrity) {
		t.Fatal("released damaged configuration", n, e)
	}
}
