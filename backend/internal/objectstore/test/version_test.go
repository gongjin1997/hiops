package objectstore_test

import (
	"errors"
	"io"
	"net/http"
	"os"
	"testing"

	"hiops/internal/objectstore"
)

func TestVersionIsMandatoryAndPinned(t *testing.T) {
	srv, bucket := start(t)
	ctx := t.Context()
	if !errors.Is(bucket.RequireVersioning(ctx), objectstore.ErrVersioning) {
		t.Fatal("accepted a bucket without versioning")
	}
	if _, err := bucket.PutBlock(ctx, "pkg", []byte("pkg")); !errors.Is(err, objectstore.ErrVersioning) {
		t.Fatalf("missing version: %v", err)
	}
	version := "fixed+/1"
	srv.reply = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Query().Has("versioning") {
			io.WriteString(w, "<VersioningConfiguration><Status>Enabled</Status></VersioningConfiguration>")
			return true
		}
		if r.Method == "PUT" {
			if r.Header.Get("x-amz-content-sha256") != sum("pkg") || r.Header.Get("If-None-Match") != "*" {
				t.Error("missing signed digest or condition")
			}
			return false
		}
		if r.Method == "GET" && r.URL.Query().Get("versionId") != "fixed+/1" {
			t.Error("latest version requested")
		}
		w.Header().Set("X-Amz-Version-Id", version)
		return false
	}
	if err := bucket.RequireVersioning(ctx); err != nil {
		t.Fatal(err)
	}
	if v, err := bucket.PutBlock(ctx, "pkg", []byte("pkg")); err != nil || v != version {
		t.Fatalf("retry: %q %v", v, err)
	}
	srv.objects["/packages/pkg"] = []byte("bad")
	if _, err := bucket.PutBlock(ctx, "pkg", []byte("pkg")); !errors.Is(err, objectstore.ErrIntegrity) {
		t.Fatalf("conflicting bytes: %v", err)
	}
	version = "replaced"
	if _, err := bucket.ReadBlock(ctx, "pkg", "fixed+/1", 3, sum("bad")); !errors.Is(err, objectstore.ErrIntegrity) {
		t.Fatalf("untrusted version: %v", err)
	}
}

// Use a dedicated disposable bucket. It must already have versioning enabled.
func TestMinIOVersionedBlocks(t *testing.T) {
	endpoint := os.Getenv("HIOPS_TEST_MINIO_ENDPOINT")
	if endpoint == "" {
		t.Skip("HIOPS_TEST_MINIO_ENDPOINT not set")
	}
	bucket := objectstore.Store{Endpoint: endpoint, Bucket: os.Getenv("HIOPS_TEST_MINIO_BUCKET"), AccessKey: os.Getenv("HIOPS_TEST_MINIO_ACCESS_KEY"), SecretKey: os.Getenv("HIOPS_TEST_MINIO_SECRET_KEY")}
	ctx := t.Context()
	if err := bucket.RequireVersioning(ctx); err != nil {
		t.Fatal(err)
	}
	const payload = "HiOps包\x00\x01"
	key := "hiops/test/" + sum(payload)
	v, err := bucket.PutBlock(ctx, key, []byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	if other, err := bucket.PutBlock(ctx, key, []byte(payload)); err != nil || other != v {
		t.Fatalf("retry: %v", err)
	}
	data, err := bucket.ReadBlock(ctx, key, v, len(payload), sum(payload))
	if err != nil || string(data) != payload {
		t.Fatalf("read: %v", err)
	}
	if _, err = bucket.PutBlock(ctx, key, []byte("different")); !errors.Is(err, objectstore.ErrIntegrity) {
		t.Fatalf("accepted different object: %v", err)
	}
}
