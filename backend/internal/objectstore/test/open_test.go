package objectstore_test

import (
	"context"
	"errors"
	"fmt"
	"hiops/internal/objectstore"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func readObject(ctx context.Context, store objectstore.ObjectStore, bucket, key string) ([]byte, error) {
	r, size, err := store.OpenObject(ctx, bucket, key)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	data, err := io.ReadAll(r)
	if err == nil && size >= 0 && size != int64(len(data)) {
		return nil, fmt.Errorf("received %d bytes, expected %d", len(data), size)
	}
	return data, err
}

func TestOpenObject(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bucket/full":
			_, _ = fmt.Fprint(w, "12345")
		case "/bucket/chunked":
			w.(http.Flusher).Flush()
			_, _ = fmt.Fprint(w, "12345")
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	store := objectstore.ObjectStore{Endpoint: server.URL, DefaultBucket: "bucket", AccessKey: "x", SecretKey: "y"}
	for _, key := range []string{"full", "chunked"} {
		if got, err := readObject(t.Context(), store, "", key); err != nil || string(got) != "12345" {
			t.Fatalf("%s: %q %v", key, got, err)
		}
	}
	if _, err := readObject(t.Context(), store, "", "missing"); !errors.Is(err, objectstore.ErrObjectNotFound) {
		t.Fatal("missing object", err)
	}
}
