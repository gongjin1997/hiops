package sampleproduct

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/objectstore"
	"hiops/internal/store"
)

// CollectionStore is a private, per-test path-style endpoint. Only signed
// requests for the single synthetic bucket are accepted.
type CollectionStore struct {
	URL     string
	ID      string
	mu      sync.Mutex
	objects map[string][]byte
	calls   map[string]int
	fail    string
	client  objectstore.ObjectStore
}

func NewCollectionStore(t testing.TB) *CollectionStore {
	s := &CollectionStore{objects: map[string][]byte{}, calls: map[string]int{}, client: objectstore.ObjectStore{AccessKey: store.UID(), SecretKey: store.UID(), Region: "us-east-1"}}
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	s.URL = server.URL
	return s
}

func (s *CollectionStore) Form(env, name string) map[string]any {
	return map[string]any{"envId": env, "name": name, "config": map[string]any{"endpoint": s.URL, "bucket": "samples", "signatureVersion": "v4"}, "credentials": map[string]any{"accessKey": s.client.AccessKey, "secretKey": s.client.SecretKey}}
}

func (s *CollectionStore) Leaks(data []byte) bool {
	return bytes.Contains(data, []byte(s.client.AccessKey)) || bytes.Contains(data, []byte(s.client.SecretKey))
}

// UseCollectionStore connects tests that predate named storage through both
// public APIs rather than injecting a hidden default into every test server.
func (h *ClusterHarness) UseCollectionStore() *CollectionStore {
	h.T.Helper()
	s := NewCollectionStore(h.T)
	var saved struct {
		ID       string
		Revision int
	}
	h.API("POST", "/api/v1/system/integrations/object-stores", s.Form(h.EnvID, "sample"), 201, &saved)
	s.ID = saved.ID
	h.API("PUT", "/api/v1/environments/"+h.EnvID+"/integrations/storage-bindings/file_collect", map[string]any{"storeId": s.ID, "revision": 0, "storeRevision": saved.Revision}, 200, nil)
	return s
}

var collectionPath = regexp.MustCompile(`^/samples/collect/[0-9a-f]{32}$`)

func (s *CollectionStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	auth := r.Header.Get("Authorization")
	at, err := time.Parse("20060102T150405Z", r.Header.Get("X-Amz-Date"))
	s.client.SignV4(r, r.URL.Query(), at)
	if err != nil || r.Header.Get("Authorization") != auth {
		w.WriteHeader(403)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls[r.Method]++
	if r.Method == s.fail {
		http.Error(w, "synthetic storage fault", 503)
		return
	}
	if r.Method == "GET" && strings.TrimRight(r.URL.Path, "/") == "/samples" && r.URL.Query().Get("max-keys") == "1" {
		w.WriteHeader(200)
		return
	}
	if !collectionPath.MatchString(r.URL.Path) {
		w.WriteHeader(400)
		return
	}
	key := strings.TrimPrefix(r.URL.Path, "/samples/")
	data, exists := s.objects[key]
	switch r.Method {
	case "GET":
		if !exists {
			w.WriteHeader(404)
			return
		}
		_, _ = w.Write(data)
	case "PUT":
		if r.Header.Get("If-None-Match") != "*" {
			w.WriteHeader(400)
			return
		}
		if exists {
			w.WriteHeader(412)
			return
		}
		data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 9<<20))
		if err != nil {
			w.WriteHeader(413)
			return
		}
		s.objects[key] = data
		w.WriteHeader(200)
	case "DELETE":
		if !exists {
			w.WriteHeader(404)
			return
		}
		delete(s.objects, key)
		w.WriteHeader(204)
	default:
		w.WriteHeader(405)
	}
}

func (s *CollectionStore) Calls(method string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[method]
}
func (s *CollectionStore) Fail(method string) { s.mu.Lock(); defer s.mu.Unlock(); s.fail = method }
func (s *CollectionStore) Read(key string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return bytes.Clone(s.objects[key])
}
func (s *CollectionStore) Replace(key string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if data == nil {
		delete(s.objects, key)
	} else {
		s.objects[key] = bytes.Clone(data)
	}
}
