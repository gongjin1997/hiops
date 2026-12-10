package objectstore_test

import (
	"context"
	"errors"
	"fmt"
	"hiops/internal/objectstore"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGetLimited(t *testing.T) {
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
		if got, err := store.GetLimited(context.Background(), "", key, 5); err != nil || string(got) != "12345" {
			t.Fatalf("%s: %q %v", key, got, err)
		}
		if _, err := store.GetLimited(context.Background(), "", key, 4); !errors.Is(err, objectstore.ErrObjectTooLarge) {
			t.Fatalf("%s: %v", key, err)
		}
	}
}
