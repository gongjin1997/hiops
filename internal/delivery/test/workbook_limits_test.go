package delivery_test

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"encoding/binary"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/specification"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
	delivery "hiops/internal/testkit/trackone"
)

func buildZipBombXLSX(t *testing.T, uncompressedSize int, spoofHeader bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	zw.RegisterCompressor(zip.Deflate, func(out io.Writer) (io.WriteCloser, error) {
		return flate.NewWriter(out, flate.BestCompression)
	})
	w, err := zw.CreateHeader(&zip.FileHeader{
		Name:   "xl/worksheets/sheet1.xml",
		Method: zip.Deflate,
	})
	if err != nil {
		t.Fatal(err)
	}
	chunk := bytes.Repeat([]byte{' '}, 64<<10)
	remaining := uncompressedSize
	for remaining > 0 {
		n := len(chunk)
		if remaining < n {
			n = remaining
		}
		if _, err := w.Write(chunk[:n]); err != nil {
			t.Fatal(err)
		}
		remaining -= n
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	if !spoofHeader {
		return raw
	}
	// Rewrite the declared uncompressed size fields in local header and central directory
	// down to 1024 bytes so header-only checks would miss the actual 72 MiB inflation.
	const fakeSize = uint32(1024)
	out := append([]byte(nil), raw...)
	if idx := bytes.Index(out, []byte("PK\x03\x04")); idx >= 0 && idx+26 <= len(out) {
		binary.LittleEndian.PutUint32(out[idx+22:idx+26], fakeSize)
	}
	if idx := bytes.Index(out, []byte("PK\x01\x02")); idx >= 0 && idx+28 <= len(out) {
		binary.LittleEndian.PutUint32(out[idx+24:idx+28], fakeSize)
	}
	return out
}

func TestDeliveryWorkbookImportLimits(t *testing.T) {
	var streamedBytes atomic.Int64
	mockStore := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/declared-huge.xlsx"):
			const declaredSize = int64(128 << 20)
			w.Header().Set("Content-Length", strconv.FormatInt(declaredSize, 10))
			w.WriteHeader(http.StatusOK)
			// Client must reject on Content-Length and close the connection early rather than reading 128 MiB.
			buf := make([]byte, 32<<10)
			for i := int64(0); i < declaredSize; i += int64(len(buf)) {
				n, err := w.Write(buf)
				streamedBytes.Add(int64(n))
				if err != nil {
					return
				}
			}
		case strings.HasSuffix(r.URL.Path, "/chunked-huge.xlsx"):
			w.WriteHeader(http.StatusOK)
			fl, _ := w.(http.Flusher)
			buf := make([]byte, 64<<10)
			for i := int64(0); i < preparation.BookLimit+2<<20; i += int64(len(buf)) {
				if _, err := w.Write(buf); err != nil {
					return
				}
				if fl != nil {
					fl.Flush()
				}
			}
		case strings.HasSuffix(r.URL.Path, "/zipbomb.xlsx"):
			bomb := buildZipBombXLSX(t, int(preparation.BookUnzipLimit)+(8<<20), false)
			w.Header().Set("Content-Length", strconv.Itoa(len(bomb)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(bomb)
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockStore.Close()

	mux := http.NewServeMux()
	delivery.Register(mux, nil, nil, wire.Options{
		Storage: objectstore.ObjectStore{
			Endpoint:      mockStore.URL,
			DefaultBucket: "projects",
			AccessKey:     "fixture-id",
			SecretKey:     "fixture-secret",
		},
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	uploadMultipart := func(t *testing.T, path string, payload []byte, chunked bool) *http.Response {
		t.Helper()
		var body io.Reader
		var contentType string
		if chunked {
			pr, pw := io.Pipe()
			mw := multipart.NewWriter(pw)
			contentType = mw.FormDataContentType()
			go func() {
				part, err := mw.CreateFormFile("file", "oversized.xlsx")
				if err == nil {
					_, _ = part.Write(payload)
					_ = mw.Close()
				}
				_ = pw.Close()
			}()
			body = pr
		} else {
			var buf bytes.Buffer
			mw := multipart.NewWriter(&buf)
			part, err := mw.CreateFormFile("file", "workbook.xlsx")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := part.Write(payload); err != nil {
				t.Fatal(err)
			}
			if err := mw.Close(); err != nil {
				t.Fatal(err)
			}
			contentType = mw.FormDataContentType()
			body = &buf
		}
		req, err := http.NewRequest(http.MethodPost, srv.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		if chunked {
			req.ContentLength = -1
		}
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("userid", "delivery-test")
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	postStoreImport := func(t *testing.T, path string, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("userid", "delivery-test")
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}

	endpoints := []string{
		preparation.CatalogPrefix,
		preparation.ConfigPrefix,
		specification.SpecificationPrefix,
	}

	// 1. Oversized multipart upload (declared Content-Length AND chunked) returns HTTP 413.
	oversized := bytes.Repeat([]byte{'A'}, int(preparation.BookLimit)+(1<<20))
	for _, prefix := range endpoints {
		for _, chunked := range []bool{false, true} {
			res := uploadMultipart(t, prefix+"/import/file", oversized, chunked)
			raw, _ := io.ReadAll(res.Body)
			_ = res.Body.Close()
			if res.StatusCode != http.StatusRequestEntityTooLarge {
				t.Fatalf("POST %s/import/file (chunked=%v): expected 413, got %d (%s)", prefix, chunked, res.StatusCode, raw)
			}
		}
	}

	// 2. Oversized object-store JSON request body (> 64 KiB) returns HTTP 413.
	hugeJSON := `{"filePath":"` + strings.Repeat("x", preparation.BookJSONBodyLimit+1024) + `.xlsx"}`
	for _, prefix := range endpoints {
		res := postStoreImport(t, prefix+"/import/"+httpx.LegacyStoreType, hugeJSON)
		raw, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("POST %s/import/%s huge JSON: expected 413, got %d (%s)", prefix, httpx.LegacyStoreType, res.StatusCode, raw)
		}
	}

	// 3. Oversized object in object store (both Content-Length and chunked) returns HTTP 413.
	for _, prefix := range endpoints {
		streamedBytes.Store(0)
		payload, _ := json.Marshal(map[string]string{"bucketName": "projects", "filePath": "declared-huge.xlsx"})
		res := postStoreImport(t, prefix+"/import/"+httpx.LegacyStoreType, string(payload))
		raw, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("POST %s/import/%s declared huge object: expected 413, got %d (%s)", prefix, httpx.LegacyStoreType, res.StatusCode, raw)
		}
		if streamedBytes.Load() >= preparation.BookLimit {
			t.Fatalf("POST %s/import/%s streamed %d bytes despite Content-Length exceeding limit", prefix, httpx.LegacyStoreType, streamedBytes.Load())
		}

		payload, _ = json.Marshal(map[string]string{"bucketName": "projects", "filePath": "chunked-huge.xlsx"})
		res = postStoreImport(t, prefix+"/import/"+httpx.LegacyStoreType, string(payload))
		raw, _ = io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("POST %s/import/%s chunked huge object: expected 413, got %d (%s)", prefix, httpx.LegacyStoreType, res.StatusCode, raw)
		}
	}

	// 4. Zip-bomb xlsx (72 MiB uncompressed inside a ~70 KiB archive, both honest header and
	// spoofed header) returns HTTP 422 while keeping process heap bounded.
	honestBomb := buildZipBombXLSX(t, int(preparation.BookUnzipLimit)+(8<<20), false)
	spoofedBomb := buildZipBombXLSX(t, int(preparation.BookUnzipLimit)+(8<<20), true)
	if len(honestBomb) >= 512<<10 || len(spoofedBomb) >= 512<<10 {
		t.Fatalf("expected compact zip bomb fixtures, got %d / %d bytes", len(honestBomb), len(spoofedBomb))
	}

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)

	for _, prefix := range endpoints {
		for _, tc := range []struct {
			name string
			data []byte
		}{
			{"honest-header", honestBomb},
			{"spoofed-header", spoofedBomb},
		} {
			res := uploadMultipart(t, prefix+"/import/file", tc.data, false)
			raw, _ := io.ReadAll(res.Body)
			_ = res.Body.Close()
			if res.StatusCode != http.StatusUnprocessableEntity {
				t.Fatalf("POST %s/import/file (%s zip bomb): expected 422, got %d (%s)", prefix, tc.name, res.StatusCode, raw)
			}
		}

		payload, _ := json.Marshal(map[string]string{"bucketName": "projects", "filePath": "zipbomb.xlsx"})
		res := postStoreImport(t, prefix+"/import/"+httpx.LegacyStoreType, string(payload))
		raw, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("POST %s/import/%s zip bomb: expected 422, got %d (%s)", prefix, httpx.LegacyStoreType, res.StatusCode, raw)
		}
	}

	runtime.GC()
	runtime.ReadMemStats(&after)
	if after.HeapAlloc > before.HeapAlloc+(24<<20) {
		t.Fatalf("zip bomb inflated heap excessively: before=%d after=%d", before.HeapAlloc, after.HeapAlloc)
	}
}
