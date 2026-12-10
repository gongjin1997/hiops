package objectstore_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"hiops/internal/objectstore"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"hiops/internal/store"
)

func TestSignedScopedRepositoryCleanup(t *testing.T) {
	var methods []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.EscapedPath()
		if path != "/packages/app/ops/v1/a%20b.zip" {
			t.Error(path)
		}
		mac := hmac.New(sha1.New, []byte("fixture"))
		io.WriteString(mac, r.Method+"\n\n\n"+r.Header.Get("Date")+"\n"+path)
		if r.Header.Get("Authorization") != "AWS local:"+base64.StdEncoding.EncodeToString(mac.Sum(nil)) {
			t.Error("invalid signature")
		}
		methods = append(methods, r.Method)
		if r.Method == "DELETE" {
			w.WriteHeader(204)
		}
	}))
	defer srv.Close()
	p := objectstore.Repository{Store: objectstore.ObjectStore{Endpoint: srv.URL, DefaultBucket: "packages", AccessKey: "local", SecretKey: "fixture"}}
	for _, key := range []string{"other/ops/a.zip", "app/ManualUpload/a.zip", "app/" + store.LegacyExternalArtifactSource + "/a.zip", "app/unbound/a.zip", "app/ops/v1/a b.zip"} {
		if err := p.DeleteObject(context.Background(), "app", key); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(methods, []string{"HEAD", "DELETE"}) {
		t.Fatal(methods)
	}
}

func TestValidateOptionalStore(t *testing.T) {
	if err := (objectstore.ObjectStore{}).ValidateOptional("object_storage"); err != nil {
		t.Fatalf("empty object store should be allowed: %v", err)
	}
	partial := objectstore.ObjectStore{Endpoint: "https://storage.example.test", AccessKey: "ak-secret"}
	if err := partial.ValidateOptional("object_storage"); err == nil || strings.Contains(err.Error(), "ak-secret") {
		t.Fatalf("partial object store must fail without echoing AK: %v", err)
	}
	valid := objectstore.ObjectStore{Endpoint: "https://storage.example.test", DefaultBucket: "bucket-1", AccessKey: "ak", SecretKey: "sk"}
	if err := valid.ValidateOptional("object_storage"); err != nil {
		t.Fatalf("valid object store rejected: %v", err)
	}
}
