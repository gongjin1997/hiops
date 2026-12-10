package objectstore_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hiops/internal/objectstore"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "github.com/lib/pq"
	"hiops/internal/software"
	hiopsstore "hiops/internal/store"
)

const nativeChunk = 512 << 10

func nativeTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL")
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	schema := "native_objects_" + hex.EncodeToString(random[:])
	if _, err := admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Error(err)
		}
	})
	scopedDSN := dsn + " search_path=" + schema
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		q.Set("search_path", schema)
		u.RawQuery = q.Encode()
		scopedDSN = u.String()
	}
	db, err := sql.Open("postgres", scopedDSN)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(4)
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(software.TransferSchema); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestNativeLibrarySharesCompletedUploadsAndScopesPaths(t *testing.T) {
	db := nativeTestDB(t)
	ctx := t.Context()
	store := objectstore.Native(db, "app")
	other := objectstore.Native(db, "other")
	mux := http.NewServeMux()
	software.RegisterTransfer(mux, db, nil)
	upload := func(id, app, folder, name string, part, total int, data []byte, want string) {
		t.Helper()
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		for k, v := range map[string]string{"fileId": id, "orgName": name, "savePath": folder, "fileSize": strconv.Itoa(total)} {
			if err := form.WriteField(k, v); err != nil {
				t.Fatal(err)
			}
		}
		w, err := form.CreateFormFile("file", strconv.Itoa(part))
		if err != nil {
			t.Fatal(err)
		}
		if _, err = w.Write(data); err != nil {
			t.Fatal(err)
		}
		if err = form.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, software.TransferPrefix+"upLoadFile", &body)
		req.Header.Set("Content-Type", form.FormDataContentType())
		req.Header.Set("appid", app)
		req.Header.Set("userid", "fixture-uploader")
		reply := httptest.NewRecorder()
		mux.ServeHTTP(reply, req)
		var result struct{ Code string }
		if err := json.Unmarshal(reply.Body.Bytes(), &result); err != nil || result.Code != want {
			t.Fatalf("upload code=%q want %q (%v)", result.Code, want, err)
		}
	}
	buckets, err := store.ListBuckets(ctx)
	if err != nil || !slices.Equal(buckets, []string{objectstore.NativeBucket}) {
		t.Fatal(buckets, err)
	}
	const key = "packages/版本 %20.tar"
	first := []byte{0, 16, 255}
	last := []byte{4, 32, 128}
	upload("batch", "app", "/delivery/packages", "版本 %20.tar", 0, 6, first, "202")
	if exists, err := store.ObjectExists(ctx, "", key); err != nil || exists {
		t.Fatal("incomplete upload visible", exists, err)
	}
	if list, err := store.ListDirectory(ctx, "", "packages/"); err != nil || len(list) != 0 {
		t.Fatal("incomplete upload listed", list, err)
	}
	upload("batch", "app", "/delivery/packages", "版本 %20.tar", 1, 6, last, "200")
	upload("batch", "other", "/delivery/foreign", "hidden", 0, 7, []byte("foreign"), "200")
	upload("historic", "app", "/old-root", "historic", 0, 3, []byte("old"), "200")
	want := append(first, last...)
	got, err := store.GetLimited(ctx, objectstore.NativeBucket, key, 6)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatal("uploaded bytes differ", got, err)
	}
	if _, err = store.GetLimited(ctx, "", key, 5); !errors.Is(err, objectstore.ErrObjectTooLarge) {
		t.Fatal("byte limit", err)
	}
	if _, err = other.Get(ctx, "", key); !errors.Is(err, objectstore.ErrObjectNotFound) {
		t.Fatal("other app read", err)
	}
	if _, err = store.Get(ctx, "", "foreign/hidden"); !errors.Is(err, objectstore.ErrObjectNotFound) {
		t.Fatal("private object appears in local app", err)
	}
	if _, err = store.Get(ctx, "other-bucket", key); !errors.Is(err, objectstore.ErrStoreConfiguration) {
		t.Fatal("other bucket read", err)
	}
	for _, wrong := range []string{"/delivery/" + key, "a/../b", "a//b", "a/./b", "a\\b", "a\x00b", "a/b/"} {
		if _, err = store.Get(ctx, "", wrong); !errors.Is(err, objectstore.ErrInvalidObjectKey) {
			t.Fatalf("%q accepted: %v", wrong, err)
		}
	}
	if err = store.WithOwner("fixture-native").Put(ctx, "", "empty", "", nil); err != nil {
		t.Fatal(err)
	}
	if empty, err := store.Get(ctx, "", "empty"); err != nil || len(empty) != 0 {
		t.Fatal("empty file", empty, err)
	}
	if roots, err := store.ListRootPrefixes(ctx, "delivery"); err != nil || !slices.Equal(roots, []string{"packages/"}) {
		t.Fatal(roots, err)
	}
	list, err := store.ListDirectory(ctx, "", "packages/")
	if err != nil || len(list) != 1 || list[0].Key != key || list[0].Folder || list[0].Modified.IsZero() {
		t.Fatal(list, err)
	}
	sum := sha256.Sum256(want)
	var digest, owner string
	if err := db.QueryRow("SELECT encode(sha256,'hex'),owner_id FROM "+hiopsstore.LegacyTablePrefix+"transfer_file WHERE appid='app' AND pathname=$1", "/delivery/"+key).Scan(&digest, &owner); err != nil ||
		digest != hex.EncodeToString(sum[:]) || owner != "fixture-uploader" {
		t.Fatal("manual upload digest/owner", digest, owner, err)
	}
	nativeBytes := []byte{255, 0, 42, 10, 61}
	if err := store.WithOwner("fixture-native").Put(ctx, "", "package-copy", "application/octet-stream", nativeBytes); err != nil {
		t.Fatal(err)
	}
	nativeSum := sha256.Sum256(nativeBytes)
	for _, example := range []struct {
		path  string
		bytes []byte
		hash  string
	}{{"/delivery/package-copy", nativeBytes, hex.EncodeToString(nativeSum[:])}, {"/old-root/historic", []byte("old"), ""}} {
		raw, _ := json.Marshal(map[string]string{"tagerFilePath": example.path})
		download := httptest.NewRequest("POST", software.TransferPrefix+"downLoadFile", bytes.NewReader(raw))
		download.Header.Set("appid", "app")
		served := httptest.NewRecorder()
		mux.ServeHTTP(served, download)
		if served.Header().Get("Content-Length") != strconv.Itoa(len(example.bytes)) || !bytes.Equal(served.Body.Bytes(), example.bytes) ||
			example.hash != "" && served.Header().Get("ETag") != `"`+example.hash+`"` {
			t.Fatal("legacy file service did not return the stored bytes", example.path)
		}
	}
	if deleted, err := other.DeleteObject(ctx, "", key); err != nil || deleted {
		t.Fatal("another app removed a file", deleted, err)
	}
	if deleted, err := store.DeleteObject(ctx, "", key); err != nil || !deleted {
		t.Fatal("could not delete exact object", deleted, err)
	}
	if deleted, err := store.DeleteObject(ctx, "", key); err != nil || deleted {
		t.Fatal("repeat deletion", deleted, err)
	}
	if _, err := (objectstore.ObjectStore{DefaultBucket: objectstore.NativeBucket}).ListBuckets(ctx); !errors.Is(err, objectstore.ErrStoreConfiguration) {
		t.Fatal("unconfigured external storage appeared as a local source", err)
	}
}

func TestNativeLibraryRetainsVersionAndRollsBackFailedStream(t *testing.T) {
	db := nativeTestDB(t)
	ctx := t.Context()
	store := objectstore.Native(db, "app")
	const key = "package"
	old := bytes.Repeat([]byte{12, 0, 15, 255}, nativeChunk)
	next := bytes.Repeat([]byte{4, 2, 0}, nativeChunk)
	if err := store.Put(ctx, "", key, "", old); err != nil {
		t.Fatal(err)
	}
	reader, size, err := store.OpenObject(ctx, "", key)
	if err != nil || size != int64(len(old)) {
		t.Fatal(size, err)
	}
	defer reader.Close()
	first := make([]byte, nativeChunk+112)
	if _, err = io.ReadFull(reader, first); err != nil {
		t.Fatal(err)
	}
	if err = store.Put(ctx, "", key, "", next); err != nil {
		t.Fatal(err)
	}
	rest, err := io.ReadAll(reader)
	if err != nil || !bytes.Equal(append(first, rest...), old) {
		t.Fatal("concurrent replacement mixed data", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	for _, size := range []int64{3, 7} {
		if err := store.PutStream(ctx, "", key, strings.NewReader("12345"), size); !errors.Is(err, objectstore.ErrObjectSizeMismatch) {
			t.Fatal("invalid stream accepted", err)
		}
	}
	if err := store.PutStream(ctx, "", "from-stream", strings.NewReader("chunked content"), -1); err != nil {
		t.Fatal(err)
	}
	if raw, err := store.GetLimited(ctx, "", "from-stream", 100); err != nil || string(raw) != "chunked content" {
		t.Fatal("unframed stream was not stored intact", err)
	}
	if err := store.PutStream(ctx, "", key, strings.NewReader(""), objectstore.NativeMaxSize+1); !errors.Is(err, objectstore.ErrObjectTooLarge) {
		t.Fatal("large stream accepted", err)
	}
	if err := store.PutStreamWithMetadata(ctx, "", key, strings.NewReader("not objectstore"), 7, map[string]string{"source": "tag"}); !errors.Is(err, objectstore.ErrNativeMetadataUnsupported) {
		t.Fatal("storage claimed to persist provider metadata", err)
	}
	if got, err := store.Get(ctx, "", key); err != nil || !bytes.Equal(got, next) {
		t.Fatal("failed stream replaced committed version", err)
	}
	wantErr := errors.New("fixture reading failed after two chunks")
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write(old[:2*nativeChunk])
		_ = pw.CloseWithError(wantErr)
	}()
	if err := store.PutStream(ctx, "", "interrupted", pr, int64(len(old))); !errors.Is(err, wantErr) {
		t.Fatal("interrupted stream", err)
	}
	if exists, err := store.ObjectExists(ctx, "", "interrupted"); err != nil || exists {
		t.Fatal("partially written file published", exists, err)
	}
}

func TestNativeLibraryBorrowsAllFourTransactions(t *testing.T) {
	db := nativeTestDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	input := bytes.Repeat([]byte{0, 95, 255}, nativeChunk)
	transactions := make([]*sql.Tx, 4)
	for i := range transactions {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		transactions[i] = tx
	}
	done := make(chan error, len(transactions))
	for i, tx := range transactions {
		go func() {
			store := objectstore.Native(db, "app").WithTx(tx).WithOwner("actor-" + strconv.Itoa(i))
			source := "copy-" + strconv.Itoa(i) + "/src"
			if err := store.Put(ctx, "", source, "", input); err != nil {
				done <- err
				return
			}
			reader, size, err := store.OpenObject(ctx, "", source)
			if err != nil {
				done <- err
				return
			}
			if err := store.PutStream(ctx, "", source+"-copy", reader, size); err != nil {
				_ = reader.Close()
				done <- err
				return
			}
			if err := reader.Close(); err != nil {
				done <- err
				return
			}
			if err := store.PutStream(ctx, "", source+"-copy", strings.NewReader("truncated"), 20); !errors.Is(err, objectstore.ErrObjectSizeMismatch) {
				done <- errors.New("failed write did not roll back to its savepoint")
				return
			}
			if got, err := store.Get(ctx, "", source+"-copy"); err != nil || !bytes.Equal(got, input) {
				done <- errors.Join(errors.New("transactional object bytes changed"), err)
				return
			}
			if removed, err := store.DeleteObject(ctx, "", source); err != nil || !removed {
				done <- errors.Join(errors.New("transactional deletion failed"), err)
				return
			}
			entries, err := store.ListDirectory(ctx, "", "copy-"+strconv.Itoa(i)+"/")
			if err != nil || len(entries) != 1 || entries[0].Key != source+"-copy" {
				done <- errors.Join(errors.New("transactional listing failed"), err)
				return
			}
			done <- nil
		}()
	}
	for range transactions {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	for i, tx := range transactions {
		if i%2 == 0 {
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
		} else if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
	}
	store := objectstore.Native(db, "app")
	entries, err := store.ListRootPrefixes(ctx, "")
	if err != nil || !slices.Equal(entries, []string{"copy-0/", "copy-2/"}) {
		t.Fatal("rollback and commits did not preserve ownership of paths", entries, err)
	}
}
