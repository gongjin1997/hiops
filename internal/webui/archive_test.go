package webui

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
)

const largePublishedAsset = "/liveops/appdeploy/vendors.c36e6c8a.async.js"

func TestPublishedAssetRangesAndValidators(t *testing.T) {
	site := Handler()
	get := func(method, path, header, value string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		if header != "" {
			req.Header.Set(header, value)
		}
		out := httptest.NewRecorder()
		site.ServeHTTP(out, req)
		return out
	}
	full := get("GET", largePublishedAsset, "", "")
	if full.Code != 200 || full.Body.Len() < 5_000_000 {
		t.Fatal("incomplete original asset")
	}
	part := get("GET", largePublishedAsset, "Range", "bytes=127-191")
	if part.Code != 206 || !bytes.Equal(part.Body.Bytes(), full.Body.Bytes()[127:192]) {
		t.Fatal("wrong byte range")
	}
	if head := get("HEAD", largePublishedAsset, "", ""); head.Code != 200 || head.Body.Len() != 0 || head.Header().Get("Content-Length") != full.Header().Get("Content-Length") {
		t.Fatal("HEAD size")
	}
	if res := get("GET", largePublishedAsset, "If-None-Match", full.Header().Get("ETag")); res.Code != 304 || res.Body.Len() != 0 {
		t.Fatal("revalidation")
	}
}

// This release chunk is requested when entering application deployment. On a
// warm browser visit the server should need only its ZIP metadata.
func BenchmarkPublishedAssetRevalidation(b *testing.B) {
	site := Handler()
	head := httptest.NewRecorder()
	site.ServeHTTP(head, httptest.NewRequest("HEAD", largePublishedAsset, nil))
	req := httptest.NewRequest("GET", largePublishedAsset, nil)
	req.Header.Set("If-None-Match", head.Header().Get("ETag"))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out := httptest.NewRecorder()
		site.ServeHTTP(out, req)
		if out.Code != http.StatusNotModified {
			b.Fatal(out.Code)
		}
	}
}
