//go:build linux

package jobsapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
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
	"hiops/internal/artifact"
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
	client                                         objectstore.Store
	attempts, created, gets, deletes               atomic.Int32
	loseReply, earlyConflict, failRead, failDelete atomic.Bool
	first                                          chan struct{}
	reading, readResume                            chan struct{}
	pauseRead                                      atomic.Bool
	resume                                         chan struct{}
}

var streamObject = regexp.MustCompile(`^/sample/collect/[a-f0-9]{32}-[0-9]+$`)

func (s *streamStore) path(key string) string { return filepath.Join(s.dir, filepath.Base(key)) }

func (s *streamStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	auth := r.Header.Get("Authorization")
	at, err := time.Parse("20060102T150405Z", r.Header.Get("X-Amz-Date"))
	s.client.Sign(r, at)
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
		n, err := io.CopyN(f, r.Body, min(int64(artifact.BlockBytes), r.ContentLength))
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
		if s.pauseRead.Swap(false) {
			close(s.reading)
			select {
			case <-s.readResume:
			case <-r.Context().Done():
				return
			case <-time.After(10 * time.Second):
				w.WriteHeader(503)
				return
			}
		}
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
	s := &streamStore{reading: make(chan struct{}), readResume: make(chan struct{}), dir: t.TempDir(), client: objectstore.Store{AccessKey: store.UID(), SecretKey: store.UID()}}
	if pause {
		s.first = make(chan struct{})
		s.resume = make(chan struct{})
	}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	var saved struct{ ID string }
	form := collectMap{"name": name, "envId": h.EnvID, "config": collectMap{"endpoint": srv.URL, "bucket": "sample", "region": ""}, "credentials": collectMap{"accessKey": s.client.AccessKey, "secretKey": s.client.SecretKey}}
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
	dir := filepath.Join(root, p.app, "collect")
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
	for i, offset := range []int64{0, artifact.BlockBytes - 9, size / 2, size - 128} {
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
	if int64(a.created.Load()) != (size-1)/artifact.BlockBytes+1 || b.attempts.Load() != 0 {
		t.Fatalf("wrong upload count: attempts %d created %d", a.attempts.Load(), a.created.Load())
	}
	link := receiptLink(t, h, run)
	var ok bool
	if err := h.DB.QueryRow(`SELECT j.file_id IS NULL AND j.size_bytes=$1 AND j.digest=$2 AND t.status='success'
AND t.receipt->>'sha256'=$2 AND NOT EXISTS(SELECT 1 FROM delivery_files)
AND EXISTS(SELECT 1 FROM ops_collection_objects a WHERE a.job=j.id AND a.target_id=t.id AND a.archive_pin=j.parameters->>'archivePin')
FROM ops_jobs j JOIN ops_job_targets t ON t.job=j.id WHERE t.id=$3`, size, digest, id).Scan(&ok); err != nil || !ok {
		t.Fatal("missing stream metadata or SQL payload", err)
	}
	f, err := os.Open(a.path(key))
	if err != nil {
		t.Fatal("missing ciphertext")
	}
	var sample [512]byte
	_, err = f.Read(sample[:])
	stat, statErr := f.Stat()
	f.Close()
	count := (size + artifact.BlockBytes - 1) / artifact.BlockBytes
	if err != nil || statErr != nil || bytes.Contains(sample[:], []byte("private-marker")) || stat.Size() <= min(size, int64(artifact.BlockBytes)) || stat.Size() > frames.MaxSealed {
		t.Fatal("invalid envelope")
	}
	checkStreamDownload(t, h, link, path, size, digest)
	stop()
	<-done
	if peak.Load() > initial.HeapAlloc+(128<<20) {
		t.Fatal("collection heap increase exceeded 128 MiB")
	}
	t.Logf("verified bytes=%d blocks=%d first-block-wire=%d agent+platform+S3 sampled heap baseline=%d peak=%d elapsed=%s SHA256=%s", size, count, stat.Size(), initial.HeapAlloc, peak.Load(), time.Since(start).Round(time.Millisecond), digest)
	if b.gets.Load() != 0 {
		t.Fatal("followed changed store")
	}
	if err := collect.PurgeExpired(t.Context(), h.DB, h.Server.OpsService().CredentialKey, time.Now().Add(25*time.Hour), 10); err != nil {
		t.Fatal(err)
	}
	if archived(t, h, id) || int64(a.deletes.Load()) != count {
		t.Fatalf("parts retained: %d/%d", a.deletes.Load(), count)
	}
}

func TestFileStreamBeyondEightMiBPostgres(t *testing.T) { exerciseSize(t, (8<<20)+1) }

func TestFileStreamOneGiBPostgres(t *testing.T) {
	if os.Getenv("HIOPS_TEST_COLLECTION_GIB") != "1" {
		t.Skip("opt in to the 1 GiB synthetic transfer")
	}
	exerciseSize(t, (1<<30)+1)
}

// Explicit opt-in: use a separate private bucket without object versioning.
func TestFileStreamMinIOPostgres(t *testing.T) {
	remote := objectstore.Store{Endpoint: os.Getenv("HIOPS_TEST_MINIO_ENDPOINT"), Bucket: os.Getenv("HIOPS_TEST_COLLECTION_BUCKET"), AccessKey: os.Getenv("HIOPS_TEST_MINIO_ACCESS_KEY"), SecretKey: os.Getenv("HIOPS_TEST_MINIO_SECRET_KEY")}
	if remote.Bucket == "" || remote.Endpoint == "" {
		t.Skip("private collection bucket not configured")
	}
	if remote.Bucket == os.Getenv("HIOPS_TEST_MINIO_BUCKET") {
		t.Fatal("use distinct buckets for versioned artifacts and expiring files")
	}
	h := sampleproduct.NewClusterHarness(t, 0)
	var saved struct{ ID string }
	form := collectMap{"name": "local-expiring", "envId": h.EnvID, "config": collectMap{"endpoint": remote.Endpoint, "bucket": remote.Bucket, "region": ""}, "credentials": collectMap{"accessKey": remote.AccessKey, "secretKey": remote.SecretKey}}
	collectRequest(t, h, "POST", fileStores, form, nil, 201, &saved)
	mustBind(t, h, saved.ID, 1, 0)
	size := int64(2*artifact.BlockBytes + 1)
	if os.Getenv("HIOPS_TEST_COLLECTION_GIB") == "1" {
		size = (1 << 30) + 1
	}
	p, path := streamNode(t, h, "minio-peer", size)
	run := peerRun(t, h, p.host)
	target := run.Steps[0].Targets[0].ID
	first := objectKey(t, h, target, saved.ID)
	purge := func() error {
		return collect.PurgeExpired(t.Context(), h.DB, h.Server.OpsService().CredentialKey, time.Now().Add(25*time.Hour), 10)
	}
	defer func() {
		if err := purge(); err != nil {
			t.Error(err)
		}
	}()
	if err := operation.NewRunner(p.client).ServeBasicOperation(t.Context()); err != nil {
		t.Fatal("agent upload", err)
	}
	link := receiptLink(t, h, run)
	digest := fileDigest(t, path)
	checkStreamDownload(t, h, link, path, size, digest)
	var count int64
	if err := h.DB.QueryRow(`SELECT reserved_parts FROM ops_collection_objects WHERE target_id=$1`, target).Scan(&count); err != nil || count != (size-1)/artifact.BlockBytes+1 {
		t.Fatal("wrong block count", count, err)
	}
	if err := purge(); err != nil {
		t.Fatal(err)
	}
	for i := int64(0); i < count; i++ {
		if _, err := remote.Read(t.Context(), fmt.Sprintf("%s%d", first[:len(first)-1], i), frames.MaxSealed); !errors.Is(err, objectstore.ErrNotFound) {
			t.Fatal("unexpected block after cleanup", i, err)
		}
	}
	t.Logf("private MinIO verified %d bytes SHA256=%s, purged %d parts", size, digest, count)
}

func TestFileStreamDownloadRechecksAfterReadPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	s := registerStreamStore(t, h, "slow-reader", false)
	mustBind(t, h, s.id, 1, 0)
	p, _ := streamNode(t, h, "blocked-read", 2048)
	run := peerRun(t, h, p.host)
	if err := operation.NewRunner(p.client).ServeBasicOperation(t.Context()); err != nil {
		t.Fatal(err)
	}
	receiptLink(t, h, run)
	id := run.Steps[0].Targets[0].ID
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	s.pauseRead.Store(true)
	result := make(chan error, 1)
	go func() {
		downloader := collect.Executor{DB: h.DB, Key: h.Server.OpsService().CredentialKey}
		d, err := downloader.Download(ctx, h.EnvID, run.Actor, run.ID, id)
		if d != nil {
			d.Close()
		}
		result <- err
	}()
	select {
	case <-s.reading:
	case <-ctx.Done():
		t.Fatal("read did not start")
	}
	// Alter the receipt while storage is blocked. An in-flight object read
	// must neither block the transaction nor publish the old snapshot.
	short, stop := context.WithTimeout(ctx, 2*time.Second)
	_, err := h.DB.ExecContext(short, `UPDATE ops_jobs SET digest=repeat('0',64) WHERE id=(SELECT job FROM ops_job_targets WHERE id=$1)`, id)
	stop()
	close(s.readResume)
	if err != nil {
		t.Fatal("job locked during storage read", err)
	}
	if !errors.Is(<-result, collect.ErrDenied) {
		t.Fatal("stale receipt was accepted")
	}
	var n int
	if err = h.DB.QueryRow(`SELECT count(*) FROM audit_env_events WHERE action='ops.file_collect.download'`).Scan(&n); err != nil || n != 0 {
		t.Fatal("download audited before final authorization", n, err)
	}
}
