package objectstore_test

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"hiops/internal/objectstore"
)

const (
	access = "sample-access"
	secret = "sample-secret/with+signs"
	region = "cn-north-1"
)

// server is a small S3 service that computes every signature on its own and
// never replaces an object.
type server struct {
	objects map[string][]byte
	calls   []string
	reply   func(http.ResponseWriter, *http.Request) bool // answers instead of the service when it returns true
}

func start(t *testing.T) (*server, objectstore.Store) {
	t.Helper()
	s := &server{objects: map[string][]byte{}}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	return s, objectstore.Store{Endpoint: srv.URL, Bucket: "packages", Region: region, AccessKey: access, SecretKey: secret}
}

func sum(text string) string {
	d := sha256.Sum256([]byte(text))
	return hex.EncodeToString(d[:])
}

func signingKey(secret, day, region string) []byte {
	key := []byte("AWS4" + secret)
	for _, part := range []string{day, region, "s3", "aws4_request"} {
		h := hmac.New(sha256.New, key)
		io.WriteString(h, part)
		key = h.Sum(nil)
	}
	return key
}

// signed recomputes the signature from the request that arrived.
func signed(r *http.Request) bool {
	stamp := r.Header.Get("x-amz-date")
	if at, err := time.Parse("20060102T150405Z", stamp); err != nil || time.Since(at).Abs() > time.Minute {
		return false
	}
	scope := stamp[:8] + "/" + region + "/s3/aws4_request"
	names := "host;x-amz-content-sha256;x-amz-date"
	if r.Method == http.MethodPut {
		names = "content-type;host;if-none-match;x-amz-content-sha256;x-amz-date"
	}
	var headers strings.Builder
	for _, name := range strings.Split(names, ";") {
		value := r.Header.Get(name)
		if name == "host" {
			value = r.Host
		}
		headers.WriteString(name + ":" + value + "\n")
	}
	path := strings.Split(r.URL.Path, "/")
	for i, part := range path {
		path[i] = strings.ReplaceAll(url.QueryEscape(part), "+", "%20")
	}
	canonical := strings.Join([]string{r.Method, strings.Join(path, "/"), r.URL.RawQuery, headers.String(), names, r.Header.Get("x-amz-content-sha256")}, "\n")
	h := hmac.New(sha256.New, signingKey(secret, stamp[:8], region))
	io.WriteString(h, "AWS4-HMAC-SHA256\n"+stamp+"\n"+scope+"\n"+sum(canonical))
	return r.Header.Get("Authorization") == "AWS4-HMAC-SHA256 Credential="+access+"/"+scope+", SignedHeaders="+names+", Signature="+hex.EncodeToString(h.Sum(nil))
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !signed(r) {
		http.Error(w, "SignatureDoesNotMatch", http.StatusForbidden)
		return
	}
	s.calls = append(s.calls, r.Method+" "+r.RequestURI)
	if s.reply != nil && s.reply(w, r) {
		return
	}
	object, found := s.objects[r.URL.Path]
	switch {
	case r.URL.Query().Get("list-type") == "2":
		io.WriteString(w, "<ListBucketResult/>")
	case r.Method == http.MethodPut && found:
		w.WriteHeader(http.StatusPreconditionFailed)
	case r.Method == http.MethodPut:
		s.objects[r.URL.Path], _ = io.ReadAll(r.Body)
	case !found:
		w.WriteHeader(http.StatusNotFound)
	case r.Method == http.MethodDelete:
		delete(s.objects, r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.Write(object)
	}
}

func TestSigningKeyMatchesTheAWSExample(t *testing.T) {
	const want = "dbb893acc010964918f1fd433add87c70e8b0db6be30c1fbeafefa5ec6ba8378"
	if got := hex.EncodeToString(signingKey("wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "20130524", "us-east-1")); got != want {
		t.Fatalf("the test signs with a wrong key: %s", got)
	}
}

func TestObjects(t *testing.T) {
	srv, store := start(t)
	ctx := t.Context()
	const key = "应用/v1/a b+100%.zip"
	if err := store.Probe(ctx); err != nil {
		t.Fatal("probe:", err)
	}
	if err := store.Create(ctx, key, strings.NewReader("payload"), 7); err != nil {
		t.Fatal("create:", err)
	}
	if err := store.Create(ctx, key, strings.NewReader("other"), 5); !errors.Is(err, objectstore.ErrExists) {
		t.Fatal("an object was replaced:", err)
	}
	if got, err := store.Read(ctx, key, 7); err != nil || string(got) != "payload" {
		t.Fatalf("read %q: %v", got, err)
	}
	if _, err := store.Read(ctx, key, 6); !errors.Is(err, objectstore.ErrTooLarge) {
		t.Fatal("read above the limit:", err)
	}
	body, size, err := store.Open(ctx, key)
	if err != nil || size != 7 {
		t.Fatal("open:", size, err)
	}
	if got, _ := io.ReadAll(body); !bytes.Equal(got, []byte("payload")) || body.Close() != nil {
		t.Fatalf("stream %q", got)
	}
	for range 2 {
		if err := store.Delete(ctx, key); err != nil {
			t.Fatal("delete:", err)
		}
	}
	if _, _, err := store.Open(ctx, key); !errors.Is(err, objectstore.ErrNotFound) {
		t.Fatal("open after delete:", err)
	}
	if len(srv.objects) != 0 || len(srv.calls) != 9 || !strings.HasPrefix(srv.calls[0], "GET /packages/?") {
		t.Fatal("unexpected requests:", srv.calls)
	}
}

func TestReadWithoutALength(t *testing.T) {
	srv, store := start(t)
	srv.reply = func(w http.ResponseWriter, _ *http.Request) bool {
		w.(http.Flusher).Flush()
		io.WriteString(w, "12345")
		return true
	}
	if got, err := store.Read(t.Context(), "chunked", 5); err != nil || string(got) != "12345" {
		t.Fatalf("read %q: %v", got, err)
	}
	if _, err := store.Read(t.Context(), "chunked", 4); !errors.Is(err, objectstore.ErrTooLarge) {
		t.Fatal(err)
	}
}

func TestCreateReportsAMissingCondition(t *testing.T) {
	srv, store := start(t)
	for _, tc := range []struct {
		status int
		body   string
		want   bool
	}{
		{501, "", true}, {501, "<Error><Code>NotImplemented</Code></Error>", true}, {400, `{"Code":"UnsupportedHeader"}`, true},
		{400, "<Error><Code>InvalidRequest</Code></Error>", false}, {500, "", false},
	} {
		srv.reply = func(w http.ResponseWriter, _ *http.Request) bool {
			w.WriteHeader(tc.status)
			io.WriteString(w, tc.body)
			return true
		}
		err := store.Create(t.Context(), "a", strings.NewReader("x"), 1)
		if err == nil || errors.Is(err, objectstore.ErrConditionUnsupported) != tc.want {
			t.Errorf("%d %q: %v", tc.status, tc.body, err)
		}
	}
}

func TestStoreMustBeComplete(t *testing.T) {
	srv, store := start(t)
	for field, change := range map[string]func(*objectstore.Store){
		"endpoint": func(s *objectstore.Store) { s.Endpoint = "ftp://storage.example.test" },
		"bucket":   func(s *objectstore.Store) { s.Bucket = "a/b" },
		"region":   func(s *objectstore.Store) { s.Region = "cn north" },
	} {
		bad := store
		change(&bad)
		if got, message := bad.Problem(); got != field || message == "" {
			t.Errorf("problem of %s: %q %q", field, got, message)
		}
		if err := bad.Probe(t.Context()); !errors.Is(err, objectstore.ErrConfiguration) {
			t.Errorf("%s was used: %v", field, err)
		}
	}
	bad := store
	bad.SecretKey = ""
	if err := bad.Probe(t.Context()); !errors.Is(err, objectstore.ErrConfiguration) {
		t.Error("used without a secret:", err)
	}
	if err := store.Delete(t.Context(), ""); err == nil {
		t.Error("an empty key reached the bucket")
	}
	bad = store
	bad.SecretKey = "wrong"
	if bad.Probe(t.Context()) == nil {
		t.Error("a wrong signature was accepted")
	}
	if len(srv.calls) != 0 {
		t.Error("requests:", srv.calls)
	}
}

func TestStorageWriteFailures(t *testing.T) {
	srv, client := start(t)
	for _, test := range []struct {
		status int
		body   string
		want   error
	}{
		{507, "do-not-show", objectstore.ErrCapacity},
		{400, "<Error><Code>XMinioStorageFull</Code><Message>do-not-show</Message></Error>", objectstore.ErrCapacity},
		{403, `{"Code":"XMinioAdminBucketQuotaExceeded","Message":"do-not-show"}`, objectstore.ErrCapacity},
		{403, "do-not-show", objectstore.ErrAccess},
	} {
		srv.reply = func(w http.ResponseWriter, _ *http.Request) bool {
			w.WriteHeader(test.status)
			io.WriteString(w, test.body)
			return true
		}
		_, put := client.PutBlock(t.Context(), "part", []byte("x"))
		for _, got := range []error{put, client.Create(t.Context(), "part", strings.NewReader("x"), 1)} {
			if got != test.want {
				t.Fatalf("status=%d got=%v want=%v", test.status, got, test.want)
			}
		}
	}
}
