package artifact_test

import (
	"bytes"
	"crypto/sha512"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/artifact"
	"hiops/internal/environment/filestore"
	"hiops/internal/keyring"
	"hiops/internal/objectstore"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

var owner = artifact.Owner{Env: "main", Actor: "u", Purpose: artifact.Software}

func bucket(t *testing.T, db *sql.DB) artifact.Store {
	t.Helper()
	endpoint := os.Getenv("HIOPS_TEST_MINIO_ENDPOINT")
	if endpoint == "" {
		t.Skip("HIOPS_TEST_MINIO_ENDPOINT not set")
	}
	name := os.Getenv("HIOPS_TEST_MINIO_BUCKET")
	key := strings.Repeat("84", 32)
	raw, _ := json.Marshal(filestore.FileStoreCredentials{AccessKey: os.Getenv("HIOPS_TEST_MINIO_ACCESS_KEY"), SecretKey: os.Getenv("HIOPS_TEST_MINIO_SECRET_KEY")})
	encrypted, err := keyring.SealCredential(key, filestore.SecretOwner("s", "", endpoint, name, ""), string(raw))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO env_file_stores(id,name,revision,endpoint,bucket,sealed) VALUES('s','制品',1,$1,$2,$3)`, endpoint, name, encrypted); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE artifact_storage SET store_id='s'`); err != nil {
		t.Fatal(err)
	}
	return artifact.Store{DB: db, Key: key}
}

func publish(t *testing.T, s artifact.Store, id string) artifact.File {
	t.Helper()
	var file artifact.File
	testkit.InTx(t, s.DB, func(tx *sql.Tx) error {
		var err error
		file, err = artifact.Publish(t.Context(), tx, owner, id)
		return err
	})
	return file
}

func TestManifest(t *testing.T) {
	db := testkit.Environment(t)
	testManifest(t, artifact.Store{DB: db})
}

func TestMinIOManifest(t *testing.T) {
	db := testkit.Environment(t)
	testManifest(t, bucket(t, db))
	var count int
	if err := db.QueryRow("SELECT count(*) FROM artifact_blocks WHERE body IS NULL AND version_id IS NOT NULL").Scan(&count); err != nil || count != 2 {
		t.Fatalf("remote blocks %d: %v", count, err)
	}
}

func testManifest(t *testing.T, s artifact.Store) {
	ctx := t.Context()
	s.DB.SetMaxOpenConns(1)
	const n = artifact.BlockBytes
	data := append(bytes.Repeat([]byte{0, 255, 200, 127}, n/2), []byte("end")...)
	hash := store.SHA256Hex(data)
	total := int64(len(data))
	u, err := s.Begin(ctx, owner, total, hash)
	if err != nil {
		t.Fatal(err)
	}
	// A switch in the middle must not move the manifest between stores.
	if _, err = s.DB.Exec("UPDATE artifact_storage SET store_id=NULL"); err != nil {
		t.Fatal(err)
	}
	if _, err = artifact.Open(ctx, s.DB, s.Key, "main", u.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unpublished file visible: %v", err)
	}
	part := data[:n]
	digest := store.SHA256Hex(part)
	if _, err = s.Put(ctx, owner, u.ID, n, part, digest); !errors.Is(err, artifact.ErrConflict) {
		t.Fatalf("bad offset: %v", err)
	}
	if _, err = s.Put(ctx, owner, u.ID, 0, part, hash); !errors.Is(err, artifact.ErrInvalid) {
		t.Fatalf("bad hash: %v", err)
	}
	other := owner
	other.Actor = "v"
	if _, err = s.Put(ctx, other, u.ID, 0, part, digest); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("different actor: %v", err)
	}
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			w, e := s.Put(ctx, owner, u.ID, 0, part, digest)
			if e != nil || w.Size != n {
				t.Errorf("duplicate put %d: %v", w.Size, e)
			}
		})
	}
	wg.Wait()
	next, err := s.Begin(ctx, owner, total, hash)
	if err != nil || next.Size != n || next.ID != u.ID {
		t.Fatalf("resume %d: %v", next.Size, err)
	}
	if _, err = s.Put(ctx, owner, u.ID, n, part, digest); err != nil {
		t.Fatal(err)
	}
	tail := data[2*n:]
	if _, err = s.Put(ctx, owner, u.ID, 2*n, []byte("bad"), store.SHA256Hex([]byte("bad"))); !errors.Is(err, artifact.ErrIntegrity) {
		t.Fatalf("wrong whole digest: %v", err)
	}
	if _, err = s.Put(ctx, owner, u.ID, 2*n, tail, store.SHA256Hex(tail)); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = s.DB.QueryRow("SELECT count(*) FROM artifact_blocks").Scan(&count); err != nil || count != 2 {
		t.Fatalf("dedup: %d %v", count, err)
	}
	tx, err := s.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = artifact.Publish(ctx, tx, other, u.ID); !errors.Is(err, artifact.ErrIncomplete) {
		t.Errorf("other actor published: %v", err)
	}
	if _, err = artifact.Publish(ctx, tx, owner, u.ID); err != nil {
		t.Error(err)
	}
	_ = tx.Rollback()
	file := publish(t, s, u.ID)
	sum := sha512.Sum512(data)
	if file.Size != total || file.SHA256 != hash || file.SHA512 != hex.EncodeToString(sum[:]) {
		t.Fatal("final hashes or size differ")
	}
	if _, err = artifact.Open(ctx, s.DB, s.Key, "other", u.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("cross scope: %v", err)
	}
	r, err := artifact.Open(ctx, s.DB, s.Key, "main", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/file", nil)
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", n-1, n+3))
	w := httptest.NewRecorder()
	r.Serve(w, req, "file")
	if w.Code != http.StatusPartialContent || !bytes.Equal(w.Body.Bytes(), data[n-1:n+4]) {
		t.Fatalf("range: %d %d", w.Code, w.Body.Len())
	}
	if _, err = r.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("read %d: %v", len(got), err)
	}
}

func TestSweepAndIntegrity(t *testing.T) {
	db := testkit.Environment(t)
	s := artifact.Store{DB: db}
	ctx := t.Context()
	for _, data := range [][]byte{nil, bytes.Repeat([]byte{1}, artifact.BlockBytes), []byte("\x7fELFhello")} {
		f, err := s.Stage(ctx, owner, bytes.NewReader(data))
		if err != nil || f.SHA256 != store.SHA256Hex(data) {
			t.Fatalf("stream %d: %v", len(data), err)
		}
		if f.Format != "executable" {
			continue
		}
		publish(t, s, f.ID)
		if err := artifact.Sweep(ctx, db, time.Now().Add(8*24*time.Hour)); err != nil {
			t.Fatal(err)
		}
		if res, err := db.Exec("UPDATE artifact_blocks SET body=decode(repeat('00',size_bytes),'hex')"); err != nil {
			t.Fatal(err)
		} else if count, _ := res.RowsAffected(); count != 1 {
			t.Fatalf("sweep kept %d blocks", count)
		}
		r, err := artifact.Open(ctx, db, "", owner.Env, f.ID)
		if err != nil {
			t.Fatal(err)
		}
		if body, err := io.ReadAll(r); len(body) != 0 || !errors.Is(err, artifact.ErrIntegrity) {
			t.Fatalf("released corrupt block: %v", err)
		}
	}
}

func TestResumableSizeBeyondOldLimits(t *testing.T) {
	db := testkit.Environment(t)
	s := artifact.Store{DB: db}
	const size = 1<<54 + 1
	u, err := s.Begin(t.Context(), owner, size, store.SHA256Hex([]byte("a")))
	if err != nil || u.Expected != size {
		t.Fatalf("begin %d %v", u.Expected, err)
	}
	if err = s.Discard(t.Context(), owner, u.ID); err != nil {
		t.Fatal(err)
	}
}

func TestTextUploadSplitUTF8Postgres(t *testing.T) {
	s := artifact.Store{DB: testkit.Environment(t)}
	for _, tc := range []struct {
		end, tail string
		want      bool
	}{
		{"\xf0", "\x9f\xa7\xaa", true},
		{"\xf0\x9f", "\xa7\xaa", true},
		{"\xf0\x9f\xa7", "\xaa", true},
		{"\xe5", "\x92\x8c", true},
		{"\xe5", "", false},
		{"\xff", "\x81", false},
		{"\xe5", "\x92", false},
		{"a", "\x00", false},
		{"\x00", "select", false},
		{"\xef", "\xbf\xbd", true},
	} {
		data := []byte(strings.Repeat("a", artifact.BlockBytes-len(tc.end)) + tc.end + tc.tail)
		n := int64(len(data))
		digest := store.SHA256Hex(data)
		u, err := s.Begin(t.Context(), owner, n, digest)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < len(data); i += artifact.BlockBytes {
			if i > 0 {
				resume, err := s.Begin(t.Context(), owner, n, digest)
				if err != nil || resume.Size != int64(i) || resume.ID != u.ID {
					t.Fatal("bad text resume", err)
				}
			}
			b := data[i:min(i+artifact.BlockBytes, len(data))]
			if _, err = s.Put(t.Context(), owner, u.ID, int64(i), b, store.SHA256Hex(b)); err != nil {
				t.Fatal(err)
			}
		}
		f := publish(t, s, u.ID)
		var ok bool
		if err = s.DB.QueryRow(`SELECT text_utf8 FROM artifact_files WHERE id=$1 AND text_tail IS NULL`, f.ID).Scan(&ok); err != nil || ok != tc.want {
			t.Fatalf("end=%x tail=%x got=%v err=%v", tc.end, tc.tail, ok, err)
		}
	}
}

func TestTextWhitespaceAcrossPartsPostgres(t *testing.T) {
	s := artifact.Store{DB: testkit.Environment(t)}
	padding := strings.Repeat(" ", artifact.BlockBytes-1)
	for _, tc := range []struct {
		input           string
		valid, nonblank bool
	}{
		{padding + "\u3000\t\n", true, false},
		{padding + "和 ", true, true},
		{"ok" + padding + "\xff", false, false},
		{"", true, false},
	} {
		f, err := s.Stage(t.Context(), owner, strings.NewReader(tc.input))
		if err != nil || f.UTF8Text != tc.valid || f.Nonblank != tc.nonblank {
			t.Fatalf("nonblank=%v, utf8=%v: %v", f.Nonblank, f.UTF8Text, err)
		}
	}
}

func TestStorageFullResponse(t *testing.T) {
	w := httptest.NewRecorder()
	artifact.RespondError(w, errors.Join(artifact.ErrStorage, objectstore.ErrCapacity, errors.New("never-echo")))
	if w.Code != http.StatusInsufficientStorage || !strings.Contains(w.Body.String(), "STORAGE_FULL") || !strings.Contains(w.Body.String(), objectstore.ErrCapacity.Error()) || strings.Contains(w.Body.String(), "never-echo") {
		t.Fatal(w.Code, w.Body.String())
	}
}
