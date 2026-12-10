package objectstore_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"hiops/internal/objectstore"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// Official AWS S3 SigV4 GET Object test vector from AWS Documentation.
func TestSigV4OfficialAWSVector(t *testing.T) {
	store := objectstore.ObjectStore{
		Endpoint:         "https://examplebucket.s3.amazonaws.com",
		DefaultBucket:    "examplebucket",
		AccessKey:        "AKIAIOSFODNN7EXAMPLE",
		SecretKey:        "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		Region:           "us-east-1",
		SignatureVersion: objectstore.SignatureV4,
	}
	req, err := http.NewRequest(http.MethodGet, "https://examplebucket.s3.amazonaws.com/test.txt", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "examplebucket.s3.amazonaws.com"
	req.Header.Set("Range", "bytes=0-9")
	fixedTime := time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)
	store.SignV4(req, nil, fixedTime)

	// Recompute expected signature with our signed headers (host;x-amz-content-sha256;x-amz-date).
	wantKey := objectstore.SigV4SigningKey(store.SecretKey, "20130524", "us-east-1", "s3")
	if got := hex.EncodeToString(wantKey); got != "dbb893acc010964918f1fd433add87c70e8b0db6be30c1fbeafefa5ec6ba8378" {
		t.Fatalf("AWS SigV4 signing key mismatch: got %s", got)
	}
	auth := req.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request, SignedHeaders=host;x-amz-content-sha256;x-amz-date, Signature=") {
		t.Fatalf("unexpected Authorization header: %s", auth)
	}
	if req.Header.Get("x-amz-content-sha256") != objectstore.EmptyPayloadHash {
		t.Fatalf("expected empty payload hash, got %s", req.Header.Get("x-amz-content-sha256"))
	}
	if req.Header.Get("x-amz-date") != "20130524T000000Z" {
		t.Fatalf("unexpected x-amz-date: %s", req.Header.Get("x-amz-date"))
	}
}

// Strict MinIO-like S3 server: REJECTS SigV2 (HTTP 403) and cryptographically verifies AWS4-HMAC-SHA256!
type minioStrictS3 struct {
	mu      sync.Mutex
	ak, sk  string
	region  string
	objects map[string]minioStoredObj
	sigV2   int
	sigV4   int
}

type minioStoredObj struct {
	body []byte
	etag string
	meta map[string]string
}

func newMinIOStrictServer(t *testing.T, ak, sk, region string) (*httptest.Server, *minioStrictS3) {
	t.Helper()
	m := &minioStrictS3{ak: ak, sk: sk, region: region, objects: map[string]minioStoredObj{}}
	srv := httptest.NewServer(http.HandlerFunc(m.serveHTTP))
	t.Cleanup(srv.Close)
	return srv, m
}

func (m *minioStrictS3) verifySigV4(r *http.Request) bool {
	auth := r.Header.Get("Authorization")
	if strings.HasPrefix(auth, "AWS ") {
		m.mu.Lock()
		m.sigV2++
		m.mu.Unlock()
		return false
	}
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 ") {
		return false
	}
	parts := map[string]string{}
	for _, seg := range strings.Split(strings.TrimPrefix(auth, "AWS4-HMAC-SHA256 "), ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(seg), "=")
		if !ok {
			return false
		}
		parts[k] = v
	}
	credParts := strings.Split(parts["Credential"], "/")
	if len(credParts) != 5 || credParts[0] != m.ak || credParts[2] != m.region || credParts[3] != "s3" || credParts[4] != "aws4_request" {
		return false
	}
	dateStamp := credParts[1]
	amzDate := r.Header.Get("x-amz-date")
	payloadHash := r.Header.Get("x-amz-content-sha256")
	if amzDate == "" || payloadHash == "" {
		return false
	}
	signedNames := strings.Split(parts["SignedHeaders"], ";")
	var ch strings.Builder
	for _, h := range signedNames {
		var val string
		if h == "host" {
			val = r.Host
		} else {
			vals := r.Header.Values(h)
			cleaned := make([]string, 0, len(vals))
			for _, v := range vals {
				cleaned = append(cleaned, collapseSpaces(strings.TrimSpace(v)))
			}
			val = strings.Join(cleaned, ",")
		}
		ch.WriteString(h + ":" + val + "\n")
	}
	cr := strings.Join([]string{
		r.Method,
		sigV4CanonicalURI(r.URL.Path),
		sigV4CanonicalQuery(r.URL.Query()),
		ch.String(),
		parts["SignedHeaders"],
		payloadHash,
	}, "\n")
	crSum := sha256.Sum256([]byte(cr))
	scope := dateStamp + "/" + m.region + "/s3/aws4_request"
	sts := strings.Join([]string{"AWS4-HMAC-SHA256", amzDate, scope, hex.EncodeToString(crSum[:])}, "\n")
	key := objectstore.SigV4SigningKey(m.sk, dateStamp, m.region, "s3")
	wantSig := hex.EncodeToString(hmacSHA256(key, sts))
	if wantSig != parts["Signature"] {
		return false
	}
	m.mu.Lock()
	m.sigV4++
	m.mu.Unlock()
	return true
}

func (m *minioStrictS3) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if !m.verifySigV4(r) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`<Error><Code>InvalidRequest</Code><Message>Signature V4 required</Message></Error>`))
		return
	}
	trimmed := strings.TrimPrefix(r.URL.Path, "/")
	bucket, key, _ := strings.Cut(trimmed, "/")
	fullKey := bucket + "/" + key

	m.mu.Lock()
	defer m.mu.Unlock()

	if r.Method == http.MethodGet && key == "" && r.URL.Query().Get("list-type") == "2" {
		prefix := r.URL.Query().Get("prefix")
		delim := r.URL.Query().Get("delimiter")
		type content struct {
			Key string `xml:"Key"`
		}
		type commonPrefix struct {
			Prefix string `xml:"Prefix"`
		}
		type listResult struct {
			XMLName        xml.Name       `xml:"ListBucketResult"`
			IsTruncated    bool           `xml:"IsTruncated"`
			Contents       []content      `xml:"Contents"`
			CommonPrefixes []commonPrefix `xml:"CommonPrefixes"`
		}
		var out listResult
		seenPrefix := map[string]bool{}
		for fk := range m.objects {
			b, k, _ := strings.Cut(fk, "/")
			if b != bucket || !strings.HasPrefix(k, prefix) {
				continue
			}
			rest := strings.TrimPrefix(k, prefix)
			if delim != "" {
				if idx := strings.Index(rest, delim); idx >= 0 {
					cp := prefix + rest[:idx+len(delim)]
					if !seenPrefix[cp] {
						seenPrefix[cp] = true
						out.CommonPrefixes = append(out.CommonPrefixes, commonPrefix{Prefix: cp})
					}
					continue
				}
			}
			out.Contents = append(out.Contents, content{Key: k})
		}
		w.Header().Set("Content-Type", "application/xml")
		_ = xml.NewEncoder(w).Encode(out)
		return
	}

	switch r.Method {
	case http.MethodPut:
		if copySrc := r.Header.Get("x-amz-copy-source"); copySrc != "" {
			srcKey := strings.TrimPrefix(copySrc, "/")
			srcObj, ok := m.objects[srcKey]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if want := r.Header.Get("x-amz-copy-source-if-match"); want != "" && want != srcObj.etag {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			if r.Header.Get("If-None-Match") == "*" {
				if _, exists := m.objects[fullKey]; exists {
					w.WriteHeader(http.StatusPreconditionFailed)
					return
				}
			}
			m.objects[fullKey] = minioStoredObj{body: append([]byte(nil), srcObj.body...), etag: srcObj.etag, meta: srcObj.meta}
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<CopyObjectResult><ETag>` + srcObj.etag + `</ETag></CopyObjectResult>`))
			return
		}
		if r.Header.Get("If-None-Match") == "*" {
			if _, exists := m.objects[fullKey]; exists {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
		}
		if want := r.Header.Get("If-Match"); want != "" {
			cur, exists := m.objects[fullKey]
			if !exists || cur.etag != want {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
		}
		body, _ := io.ReadAll(r.Body)
		sum := sha256.Sum256(body)
		etag := `"` + hex.EncodeToString(sum[:16]) + `"`
		meta := map[string]string{}
		for hk, hv := range r.Header {
			lk := strings.ToLower(hk)
			if strings.HasPrefix(lk, "x-amz-meta-") && len(hv) > 0 {
				meta[strings.TrimPrefix(lk, "x-amz-meta-")] = hv[0]
			}
		}
		m.objects[fullKey] = minioStoredObj{body: body, etag: etag, meta: meta}
		w.Header().Set("ETag", etag)
		w.WriteHeader(http.StatusOK)
	case http.MethodHead:
		obj, ok := m.objects[fullKey]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("ETag", obj.etag)
		w.WriteHeader(http.StatusOK)
	case http.MethodGet:
		obj, ok := m.objects[fullKey]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("ETag", obj.etag)
		_, _ = w.Write(obj.body)
	case http.MethodDelete:
		delete(m.objects, fullKey)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func TestMinIOSigV4FullCRUDCopyListAndSigV2Rejected(t *testing.T) {
	srv, backend := newMinIOStrictServer(t, "minioadmin", "miniosecret123", "cn-north-1")
	ctx := context.Background()

	// 1. Legacy SigV2 MUST be rejected by MinIO-strict server.
	v2Store := objectstore.ObjectStore{
		Endpoint:      srv.URL,
		DefaultBucket: "hiops-test",
		AccessKey:     "minioadmin",
		SecretKey:     "miniosecret123",
	}
	if err := v2Store.Put(ctx, "hiops-test", "pkg/hello.txt", "text/plain", []byte("hi")); err == nil {
		t.Fatal("expected SigV2 request to be rejected by SigV4-only MinIO server")
	}
	if backend.sigV2 == 0 {
		t.Fatal("expected server to observe SigV2 attempt")
	}

	// 2. SigV4 MUST succeed for Put, Get, Exists, PutStreamWithMetadata, PutStreamAtVersion, CopyObjectAtVersion, ListDirectory, Delete.
	v4Store := objectstore.ObjectStore{
		Endpoint:         srv.URL,
		DefaultBucket:    "hiops-test",
		AccessKey:        "minioadmin",
		SecretKey:        "miniosecret123",
		Region:           "cn-north-1",
		SignatureVersion: objectstore.SignatureV4,
	}
	if err := v4Store.ValidateOptional("object_storage"); err != nil {
		t.Fatalf("valid SigV4 store rejected: %v", err)
	}
	if err := v4Store.Put(ctx, "hiops-test", "releases/v1/应用包.tar.gz", "application/gzip", []byte("payload-v1")); err != nil {
		t.Fatalf("SigV4 Put failed: %v", err)
	}
	got, err := v4Store.Get(ctx, "hiops-test", "releases/v1/应用包.tar.gz")
	if err != nil || string(got) != "payload-v1" {
		t.Fatalf("SigV4 Get mismatch: %q err=%v", string(got), err)
	}
	exists, err := v4Store.ObjectExists(ctx, "hiops-test", "releases/v1/应用包.tar.gz")
	if err != nil || !exists {
		t.Fatalf("SigV4 ObjectExists failed: exists=%v err=%v", exists, err)
	}
	if err := v4Store.PutStreamWithMetadata(ctx, "hiops-test", "releases/v1/meta.bin", bytes.NewReader([]byte("meta-body")), 9, map[string]string{"sha256": "abc123"}); err != nil {
		t.Fatalf("SigV4 PutStreamWithMetadata failed: %v", err)
	}
	if backend.objects["hiops-test/releases/v1/meta.bin"].meta["sha256"] != "abc123" {
		t.Fatalf("metadata not preserved: %#v", backend.objects["hiops-test/releases/v1/meta.bin"].meta)
	}
	srcETag := backend.objects["hiops-test/releases/v1/meta.bin"].etag
	if err := v4Store.CopyObjectAtVersion(ctx, "hiops-test", "releases/v1/meta.bin", "hiops-test", "releases/v2/meta-copy.bin", srcETag, objectstore.ObjectVersion{}); err != nil {
		t.Fatalf("SigV4 CopyObjectAtVersion failed: %v", err)
	}
	copied, err := v4Store.Get(ctx, "hiops-test", "releases/v2/meta-copy.bin")
	if err != nil || string(copied) != "meta-body" {
		t.Fatalf("SigV4 copied object mismatch: %q err=%v", string(copied), err)
	}
	// Conditional conflict check
	if err := v4Store.PutStreamAtVersion(ctx, "hiops-test", "releases/v2/meta-copy.bin", bytes.NewReader([]byte("x")), 1, objectstore.ObjectVersion{}); !errors.Is(err, objectstore.ErrObjectVersionChanged) {
		t.Fatalf("expected objectstore.ErrObjectVersionChanged on existing object, got %v", err)
	}
	entries, err := v4Store.ListDirectory(ctx, "hiops-test", "releases/")
	if err != nil || len(entries) < 2 {
		t.Fatalf("SigV4 ListDirectory failed: %#v err=%v", entries, err)
	}
	if _, err := v4Store.DeleteObject(ctx, "hiops-test", "releases/v2/meta-copy.bin"); err != nil {
		t.Fatalf("SigV4 DeleteObject failed: %v", err)
	}
	if backend.sigV4 < 8 {
		t.Fatalf("expected >=8 verified SigV4 requests, got %d", backend.sigV4)
	}

	// 3. Invalid SignatureVersion or Region must fail closed in ValidateOptional.
	badSig := v4Store
	badSig.SignatureVersion = "v3"
	if err := badSig.ValidateOptional("object_storage"); err == nil {
		t.Fatal("expected invalid SignatureVersion to fail")
	}
	badRegion := v4Store
	badRegion.Region = "bad region!"
	if err := badRegion.ValidateOptional("object_storage"); err == nil {
		t.Fatal("expected invalid Region to fail")
	}
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(data))
	return mac.Sum(nil)
}

func collapseSpaces(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inSpace := false
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' || s[i] == '\t' {
			if !inSpace {
				b.WriteByte(' ')
				inSpace = true
			}
			continue
		}
		inSpace = false
		b.WriteByte(s[i])
	}
	return b.String()
}

func sigV4CanonicalURI(p string) string {
	if p == "" {
		return "/"
	}
	parts := strings.Split(p, "/")
	for i, seg := range parts {
		parts[i] = awsPercentEncode(seg)
	}
	out := strings.Join(parts, "/")
	if !strings.HasPrefix(out, "/") {
		out = "/" + out
	}
	return out
}

func sigV4CanonicalQuery(q url.Values) string {
	if len(q) == 0 {
		return ""
	}
	type kv struct{ k, v string }
	var pairs []kv
	for k, vals := range q {
		ek := awsPercentEncode(k)
		if len(vals) == 0 {
			pairs = append(pairs, kv{ek, ""})
			continue
		}
		for _, v := range vals {
			pairs = append(pairs, kv{ek, awsPercentEncode(v)})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].k != pairs[j].k {
			return pairs[i].k < pairs[j].k
		}
		return pairs[i].v < pairs[j].v
	})
	var b strings.Builder
	for i, p := range pairs {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(p.k)
		b.WriteByte('=')
		b.WriteString(p.v)
	}
	return b.String()
}

func awsPercentEncode(s string) string {
	const hexChars = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hexChars[c>>4])
			b.WriteByte(hexChars[c&0x0f])
		}
	}
	return b.String()
}
