//go:build linux

package jobsapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/agent/operation"
	"hiops/internal/agentproto"
	"hiops/internal/objectstore"
	"hiops/internal/ops/collect"
	"hiops/internal/ops/collect/frames"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

// The S3 double never buffers a whole request or response. Publish with
// link(2) to model an atomic If-None-Match create under concurrent requests.
type streamStore struct {
	id, dir                                        string
	client                                         objectstore.ObjectStore
	attempts, created, gets, deletes               atomic.Int32
	loseReply, earlyConflict, failRead, failDelete atomic.Bool
	first                                          chan struct{}
	resume                                         chan struct{}
}

var streamObject = regexp.MustCompile(`^/sample/collect/[a-f0-9]{32}$`)

func (s *streamStore) path(key string) string { return filepath.Join(s.dir, filepath.Base(key)) }

func (s *streamStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	auth := r.Header.Get("Authorization")
	at, err := time.Parse("20060102T150405Z", r.Header.Get("X-Amz-Date"))
	s.client.SignV4(r, r.URL.Query(), at)
	if err != nil || auth != r.Header.Get("Authorization") || !streamObject.MatchString(r.URL.Path) {
		w.WriteHeader(403)
		return
	}
	path := s.path(r.URL.Path)
	switch r.Method {
	case "PUT":
		attempt := s.attempts.Add(1)
		if r.ContentLength <= 0 || r.Header.Get("If-None-Match") != "*" {
			w.WriteHeader(400)
			return
		}
		if s.earlyConflict.Load() {
			if _, err := os.Stat(path); err == nil {
				w.WriteHeader(412)
				return
			}
		}
		f, err := os.CreateTemp(s.dir, "incoming-")
		if err != nil {
			w.WriteHeader(500)
			return
		}
		defer os.Remove(f.Name())
		defer f.Close()
		n, err := io.CopyN(f, r.Body, min(int64(frames.Size), r.ContentLength))
		if err != nil {
			w.WriteHeader(400)
			return
		}
		if s.first != nil && attempt == 1 {
			close(s.first)
			select {
			case <-s.resume:
			case <-r.Context().Done():
				return
			case <-time.After(10 * time.Second):
				w.WriteHeader(503)
				return
			}
		}
		m, err := io.Copy(f, r.Body)
		if err != nil || n+m != r.ContentLength || f.Close() != nil {
			w.WriteHeader(400)
			return
		}
		if err = os.Link(f.Name(), path); os.IsExist(err) {
			w.WriteHeader(412)
			return
		} else if err != nil {
			w.WriteHeader(500)
			return
		}
		s.created.Add(1)
		if s.loseReply.Swap(false) {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(200)
	case "GET":
		s.gets.Add(1)
		if s.failRead.Load() {
			w.WriteHeader(503)
			return
		}
		f, err := os.Open(path)
		if err != nil {
			w.WriteHeader(404)
			return
		}
		defer f.Close()
		stat, err := f.Stat()
		if err != nil {
			w.WriteHeader(500)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(stat.Size()))
		_, _ = io.Copy(w, f)
	case "DELETE":
		s.deletes.Add(1)
		if s.failDelete.Load() {
			w.WriteHeader(503)
			return
		}
		if err := os.Remove(path); os.IsNotExist(err) {
			w.WriteHeader(404)
			return
		} else if err != nil {
			w.WriteHeader(500)
			return
		}
		w.WriteHeader(204)
	default:
		w.WriteHeader(405)
	}
}

func registerStreamStore(t *testing.T, h *sampleproduct.ClusterHarness, name string, pause bool) *streamStore {
	t.Helper()
	s := &streamStore{dir: t.TempDir(), client: objectstore.ObjectStore{AccessKey: store.UID(), SecretKey: store.UID()}}
	if pause {
		s.first = make(chan struct{})
		s.resume = make(chan struct{})
	}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	var saved struct{ ID string }
	form := collectMap{"name": name, "envId": h.EnvID, "config": collectMap{"endpoint": srv.URL, "bucket": "sample", "signatureVersion": "v4"}, "credentials": collectMap{"accessKey": s.client.AccessKey, "secretKey": s.client.SecretKey}}
	collectRequest(t, h, "POST", fileStores, form, nil, 201, &saved)
	s.id = saved.ID
	return s
}

// Only the synthetic, registered peer talks to the local platform. Exercise
// the actual claim decoder, identity guard, read check and file uploader.
func streamNode(t *testing.T, h *sampleproduct.ClusterHarness, name string, size int64) (*collectionPeer, string) {
	t.Helper()
	p := newPeer(t, h, name)
	root := t.TempDir()
	p.client.Opts.Root = t.TempDir()
	p.client.Opts.ExchangeRoot = root
	dir := filepath.Join(root, p.app, "staging", "collect")
	if os.MkdirAll(dir, 0700) != nil {
		t.Fatal("synthetic workspace")
	}
	file := filepath.Join(dir, "report.txt")
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal("synthetic file")
	}
	defer f.Close()
	if f.Truncate(size) != nil {
		t.Fatal("sample length")
	}
	for i, offset := range []int64{0, frames.Size - 9, size / 2, size - 128} {
		if _, err = f.WriteAt([]byte(fmt.Sprintf("private-marker-%02d-synthetic", i)), offset); err != nil {
			t.Fatal("sample data")
		}
	}
	return p, file
}

func fileDigest(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal("source unavailable")
	}
	defer f.Close()
	hash := sha256.New()
	if _, err = io.Copy(hash, f); err != nil {
		t.Fatal("source digest")
	}
	return hex.EncodeToString(hash.Sum(nil))
}

func checkStreamDownload(t *testing.T, h *sampleproduct.ClusterHarness, link, path string, size int64, digest string) {
	t.Helper()
	res := h.DoRaw("GET", link, nil, nil)
	defer res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("ETag") != `"`+digest+`"` || res.ContentLength != size || res.Header.Get("Location") != "" {
		t.Fatalf("unexpected download HTTP %d", res.StatusCode)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal("source unavailable")
	}
	defer f.Close()
	hash := sha256.New()
	var a, b [64 << 10]byte
	for remaining := size; remaining > 0; {
		n := min(int64(len(a)), remaining)
		if _, err := io.ReadFull(f, a[:n]); err != nil {
			t.Fatal("source shortened")
		}
		if _, err := io.ReadFull(res.Body, b[:n]); err != nil || !bytes.Equal(a[:n], b[:n]) {
			t.Fatal("wrong download bytes")
		}
		hash.Write(b[:n])
		remaining -= n
	}
	if n, err := res.Body.Read(a[:1]); n != 0 || err != io.EOF || hex.EncodeToString(hash.Sum(nil)) != digest {
		t.Fatal("wrong length or SHA-256")
	}
}

func memorySample(ctx context.Context, peak *atomic.Uint64, done chan struct{}) {
	defer close(done)
	tick := time.NewTicker(15 * time.Millisecond)
	defer tick.Stop()
	for {
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		if n := stats.HeapAlloc; n > peak.Load() {
			peak.Store(n)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func exerciseSize(t *testing.T, size int64) {
	h := sampleproduct.NewClusterHarness(t, 0)
	a := registerStreamStore(t, h, "original", false)
	b := registerStreamStore(t, h, "replacement", false)
	mustBind(t, h, a.id, 1, 0)
	p, path := streamNode(t, h, "size-peer", size)
	collectAccount(t, h, p.username)
	run := peerRun(t, h, p.host)
	id := run.Steps[0].Targets[0].ID
	key := objectKey(t, h, id, a.id)
	mustBind(t, h, b.id, 1, 1)
	digest := fileDigest(t, path)
	runtime.GC()
	var initial runtime.MemStats
	runtime.ReadMemStats(&initial)
	var peak atomic.Uint64
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go memorySample(ctx, &peak, done)
	defer stop()
	start := time.Now()
	if err := operation.NewRunner(p.client).ServeBasicOperation(t.Context()); err != nil {
		t.Fatal("sample node failed")
	}
	if a.created.Load() != 1 || b.attempts.Load() != 0 {
		t.Fatalf("wrong upload count: attempts %d created %d", a.attempts.Load(), a.created.Load())
	}
	link := receiptLink(t, h, run)
	var ok bool
	if err := h.EnvDB().QueryRow(`SELECT j.payload IS NULL AND j.parameters->>'collectionStream'=$1 AND j.size_bytes=$2 AND j.digest=$3 AND t.status='success'
 AND t.receipt->>'sha256'=$3 AND NOT EXISTS(SELECT 1 FROM software_transfer_files)
 FROM ops_basic_jobs j JOIN ops_basic_targets t USING(job) WHERE t.id=$4`, agentproto.CollectionStreamVersion, size, digest, id).Scan(&ok); err != nil || !ok {
		t.Fatal("missing stream metadata or SQL payload", err)
	}
	f, err := os.Open(a.path(key))
	if err != nil {
		t.Fatal("missing ciphertext")
	}
	var sample [512]byte
	_, err = io.ReadFull(f, sample[:])
	stat, statErr := f.Stat()
	f.Close()
	count := (size + frames.Size - 1) / frames.Size
	if err != nil || statErr != nil || string(sample[:4]) != "FCS1" || bytes.Contains(sample[:], []byte("private-marker")) || stat.Size() <= size+count*28 || stat.Size() > size+count*28+518 {
		t.Fatal("invalid envelope")
	}
	checkStreamDownload(t, h, link, path, size, digest)
	stop()
	<-done
	if peak.Load() > initial.HeapAlloc+(128<<20) {
		t.Fatal("collection heap increase exceeded 128 MiB")
	}
	t.Logf("verified bytes=%d frames=%d wire=%d agent+platform+S3 sampled heap baseline=%d peak=%d elapsed=%s SHA256=%s", size, count, stat.Size(), initial.HeapAlloc, peak.Load(), time.Since(start).Round(time.Millisecond), digest)
	if b.gets.Load() != 0 {
		t.Fatal("followed changed store")
	}
}

func TestFileStreamBeyondEightMiBPostgres(t *testing.T) { exerciseSize(t, (8<<20)+1) }

func TestFileStreamOneGiBPostgres(t *testing.T) {
	if os.Getenv("HIOPS_TEST_COLLECTION_GIB") != "1" {
		t.Skip("opt in to the 1 GiB synthetic transfer")
	}
	exerciseSize(t, agentproto.CollectionStreamMaxBytes)
}

func TestFileStreamTooLargePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	s := registerStreamStore(t, h, "size-refusal", false)
	mustBind(t, h, s.id, 1, 0)
	p, _ := streamNode(t, h, "oversized", agentproto.CollectionStreamMaxBytes+1)
	collectAccount(t, h, p.username)
	run := peerRun(t, h, p.host)
	if err := operation.NewRunner(p.client).ServeBasicOperation(t.Context()); err != nil {
		t.Fatal("sample node failed")
	}
	if got := refreshCollection(t, h, run.ID); got.Status != "failed" || s.attempts.Load() != 0 {
		t.Fatal("oversized file uploaded or succeeded")
	}
	if err := collect.PurgeExpired(t.Context(), h.DB, h.Server.OpsService().CredentialKey, time.Now().Add(10*time.Minute), 10); err != nil || archived(t, h, run.Steps[0].Targets[0].ID) {
		t.Fatal("unused reservation not retired")
	}
	t.Log("1 GiB + 1 refused at node before PUT, no success, reservation reclaimed")
}
