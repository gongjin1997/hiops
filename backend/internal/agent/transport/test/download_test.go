package transport_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
)

func TestDownloadResume(t *testing.T) {
	data := bytes.Repeat([]byte{0, 255, 128, 1, 77}, 90001)
	for _, archive := range []bool{false, true} {
		t.Run(fmt.Sprintf("archive=%t", archive), func(t *testing.T) {
			var calls atomic.Int32
			const first = 131089
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Node-ID") != "node" || r.Header.Get("Authorization") != "Bearer test" || r.Header.Get("X-Lease-Token") != "lease" || r.Header.Get("Accept-Encoding") != "identity" {
					t.Error("missing credentials or lease")
				}
				switch calls.Add(1) {
				case 1:
					if r.Header.Get("Range") != "" {
						t.Error("premature range")
					}
					w.Header().Set("Content-Length", strconv.Itoa(len(data)))
					w.Write(data[:first])
				case 2, 3:
					if r.Header.Get("Range") != fmt.Sprintf("bytes=%d-", first) {
						t.Error("invalid resume offset")
					}
					if calls.Load() == 2 {
						w.WriteHeader(503)
						return
					}
					http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
				default:
					t.Error("unexpected request")
					w.WriteHeader(409)
				}
			}))
			defer server.Close()
			size, digest := int64(len(data)), fmt.Sprintf("%x", sha256.Sum256(data))
			if archive {
				size, digest = -1, fmt.Sprintf("%x", sha512.Sum512(data))
			}
			dst := new(bytes.Buffer)
			client := &transport.Client{HTTP: server.Client(), Base: server.URL, Opts: transport.Options{NodeID: "node", Token: "test"}}
			if err := client.Download(t.Context(), "/file", "lease", dst, size, digest); err != nil || !bytes.Equal(dst.Bytes(), data) || calls.Load() != 3 {
				t.Fatalf("bytes=%d requests=%d err=%v", dst.Len(), calls.Load(), err)
			}
		})
	}
}

func TestDownloadRejectsMismatchedRange(t *testing.T) {
	for _, code := range []int{200, 206, 409} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					w.Header().Set("Content-Length", "6")
					io.WriteString(w, "abc")
					return
				}
				w.Header().Set("Content-Range", "bytes 2-4/6")
				w.WriteHeader(code)
				io.WriteString(w, "def")
			}))
			defer server.Close()
			c := &transport.Client{HTTP: server.Client(), Base: server.URL}
			var dst bytes.Buffer
			err := c.Download(t.Context(), "/file", "lease", &dst, 6, fmt.Sprintf("%x", sha256.Sum256([]byte("abcdef"))))
			if err == nil || dst.String() != "abc" || calls.Load() != 2 {
				t.Fatal(err, dst.String(), calls.Load())
			}
		})
	}
}

func TestDownloadDigestSizeAndCancel(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.WriteString(w, "wrong")
	}))
	defer server.Close()
	c := &transport.Client{HTTP: server.Client(), Base: server.URL}
	expect := fmt.Sprintf("%x", sha256.Sum256([]byte("right")))
	if err := c.Download(t.Context(), "/file", "lease", io.Discard, 5, expect); !errors.Is(err, transport.ErrDownloadDigest) {
		t.Fatal(err)
	}
	if err := c.Download(t.Context(), "/file", "lease", io.Discard, 10<<30+1, expect); !errors.Is(err, transport.ErrDownloadLength) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := c.Download(ctx, "/file", "lease", io.Discard, 5, expect); !errors.Is(err, context.Canceled) || calls.Load() != 2 {
		t.Fatal(err)
	}
	if n, _, err := agentproto.CopyPayload(t.Context(), io.Discard, bytes.NewReader([]byte("one")), math.MaxInt64, nil); err != nil || n != 3 {
		t.Fatal("length overflow", n, err)
	}
}

func TestDownloadReportsIntegrityAtResume(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Content-Length", "6")
			io.WriteString(w, "abc")
			return
		}
		if r.Header.Get("Range") != "bytes=3-" {
			t.Errorf("bad resume offset: %q", r.Header.Get("Range"))
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `{"error":{"code":"ARTIFACT_INTEGRITY","message":"wrong digest"}}`)
	}))
	defer server.Close()
	c := &transport.Client{HTTP: server.Client(), Base: server.URL}
	var dst bytes.Buffer
	err := c.Download(t.Context(), "/file", "lease", &dst, 6, fmt.Sprintf("%x", sha256.Sum256([]byte("abcdef"))))
	if !errors.Is(err, transport.ErrDownloadDigest) || calls.Load() != 2 || dst.String() != "abc" {
		t.Fatalf("digest error=%v requests=%d destination=%q", err, calls.Load(), dst.String())
	}
}
