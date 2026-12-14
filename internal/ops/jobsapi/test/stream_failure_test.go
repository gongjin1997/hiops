//go:build linux

package jobsapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"hiops/internal/agent/operation"
	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
	"hiops/internal/execution"
	"hiops/internal/ops/collect"
	"hiops/internal/ops/collect/frames"
	"hiops/internal/testkit/sampleproduct"
)

func streamHeaders(p *collectionPeer) http.Header {
	h := p.headers()
	h.Set(agentproto.CollectionStreamHeader, agentproto.CollectionStreamVersion)
	return h
}

func claimStream(t *testing.T, p *collectionPeer) *agentproto.OperationWork {
	t.Helper()
	res, err := p.client.RequestHeaders(t.Context(), "POST", agentproto.OperationPrefix+"claim", "", nil, streamHeaders(p))
	if err != nil {
		t.Fatal("stream claim")
	}
	var body struct{ Work *agentproto.OperationWork }
	err = json.NewDecoder(res.Body).Decode(&body)
	res.Body.Close()
	if err != nil || body.Work == nil {
		t.Fatal("no active lease")
	}
	w := body.Work
	res, err = p.client.RequestHeaders(t.Context(), "POST", agentproto.OperationPrefix+w.ID+"/heartbeat", w.Lease, nil, streamHeaders(p))
	if err != nil {
		t.Fatal("stream check")
	}
	defer res.Body.Close()
	var ack agentproto.OperationHeartbeatResponse
	if err = json.NewDecoder(res.Body).Decode(&ack); err != nil || ack.CollectionBinding != agentproto.CollectionBinding(w.ID, w.Application, w.Environment, w.User, w.Path) || res.Header.Get(agentproto.CollectionStreamHeader) != agentproto.CollectionStreamVersion {
		t.Fatal("unconfirmed stream")
	}
	return w
}

func putStream(ctx context.Context, p *collectionPeer, w *agentproto.OperationWork, data []byte, wrong bool) int {
	headers := streamHeaders(p)
	digest := sha256.Sum256(data)
	if wrong {
		digest[0] ^= 1
	}
	headers.Set("X-Content-Sha256", hex.EncodeToString(digest[:]))
	headers.Set("Content-Type", "application/octet-stream")
	res, err := p.client.RequestHeaders(ctx, "PUT", agentproto.OperationPrefix+w.ID+"/file", w.Lease, bytes.NewReader(data), headers)
	if err != nil {
		var response *transport.ResponseError
		if errors.As(err, &response) {
			return response.Code
		}
		return 0
	}
	res.Body.Close()
	return res.StatusCode
}

func TestFileStreamFailureRetryAndTamperPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	s := registerStreamStore(t, h, "retry", false)
	mustBind(t, h, s.id, 1, 0)
	p := newPeer(t, h, "retry-stream")
	collectAccount(t, h, p.username)
	run := peerRun(t, h, p.host)
	w := claimStream(t, p)
	data := bytes.Repeat([]byte("private-marker-"), 50000)
	key := objectKey(t, h, w.ID, s.id)
	if code := putStream(t.Context(), p, w, data, true); code != 422 || s.created.Load() != 0 {
		t.Fatalf("bad digest status %d", code)
	}
	// Lost upstream success, including an early 412 on the next attempt.
	s.loseReply.Store(true)
	if code := putStream(t.Context(), p, w, data, false); code != 503 || s.created.Load() != 1 {
		t.Fatalf("uncertain PUT status %d", code)
	}
	s.earlyConflict.Store(true)
	changed := bytes.Clone(data)
	changed[0] ^= 1
	if code := putStream(t.Context(), p, w, changed, false); code != 422 {
		t.Fatalf("conflicting retry status %d", code)
	}
	s.failRead.Store(true)
	if code := putStream(t.Context(), p, w, data, false); code != 503 {
		t.Fatalf("failed readback status %d", code)
	}
	s.failRead.Store(false)
	var ok bool
	if err := h.EnvDB().QueryRow(`SELECT t.status='running' AND j.payload IS NULL AND j.digest IS NULL AND t.receipt IS NULL
 FROM ops_basic_jobs j JOIN ops_basic_targets t USING(job) WHERE t.id=$1`, w.ID).Scan(&ok); err != nil || !ok || !archived(t, h, w.ID) {
		t.Fatal("failed attempt published partial state")
	}
	db := h.EnvDB()
	if _, err := db.Exec(`CREATE FUNCTION fail_stream_metadata() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'fixture'; END; $$;
 CREATE TRIGGER fail_stream_metadata BEFORE UPDATE OF digest ON ops_basic_jobs
 FOR EACH ROW WHEN (NEW.digest IS NOT NULL) EXECUTE FUNCTION fail_stream_metadata()`); err != nil {
		t.Fatal(err)
	}
	if code := putStream(t.Context(), p, w, data, false); code != 500 {
		t.Fatalf("metadata rollback status %d", code)
	}
	if _, err := db.Exec("DROP TRIGGER fail_stream_metadata ON ops_basic_jobs"); err != nil {
		t.Fatal(err)
	}
	if code := putStream(t.Context(), p, w, data, false); code != 200 {
		t.Fatalf("exact retry status %d", code)
	}
	attempts := s.attempts.Load()
	if code := putStream(t.Context(), p, w, data, false); code != 200 || s.created.Load() != 1 || s.attempts.Load() != attempts {
		t.Fatal("extra PUT after verified receipt")
	}
	link := receiptLink(t, h, run)
	before := s.gets.Load()
	other := collectionMember(t, h, "not-the-initiator", "operate")
	collectRequest(t, other, "GET", link, nil, nil, 404, nil)
	collectRequest(t, h, "GET", strings.Replace(link, h.EnvID, "main", 1), nil, nil, 404, nil)
	if before != s.gets.Load() {
		t.Fatal("unauthorized access reached object store")
	}
	if !bytes.Equal(data, collectRequest(t, h, "GET", link, nil, nil, 200, nil)) {
		t.Fatal("wrong retry content")
	}
	file, err := os.OpenFile(s.path(key), os.O_RDWR, 0)
	if err != nil {
		t.Fatal("missing original")
	}
	var bit [1]byte
	st, err := file.Stat()
	if err != nil {
		t.Fatal("ciphertext stat")
	}
	if _, err = file.ReadAt(bit[:], st.Size()-1); err != nil {
		t.Fatal("read last tag")
	}
	bit[0] ^= 1
	if _, err = file.WriteAt(bit[:], st.Size()-1); err != nil {
		t.Fatal("alter last tag")
	}
	file.Close()
	res := h.DoRaw("GET", link, nil, nil)
	raw, err := io.ReadAll(io.LimitReader(res.Body, 4097))
	res.Body.Close()
	if err != nil || res.StatusCode != 404 || len(raw) > 4096 || bytes.Contains(raw, data[:32]) || !strings.Contains(res.Header.Get("Content-Type"), "application/json") {
		t.Fatal("plaintext exposed before final tag validation")
	}
	if code := putStream(t.Context(), p, w, data, false); code != 409 {
		t.Fatalf("replay with corrupt object %d", code)
	}
	if err := h.DB.QueryRow(`SELECT count(*)=1 FROM audit_env_events WHERE project_id=$1 AND resource_id=$2 AND action='ops.file_collect.download'`, h.EnvID, w.ID).Scan(&ok); err != nil || !ok {
		t.Fatal("bad download audit count")
	}
	if _, err := db.Exec("UPDATE ops_basic_targets SET finished_at=now()-interval '25 hours' WHERE id=$1", w.ID); err != nil {
		t.Fatal(err)
	}
	collectRequest(t, h, "GET", link, nil, nil, 410, nil)
	s.failDelete.Store(true)
	purge := func() error {
		return collect.PurgeExpired(t.Context(), h.DB, h.Server.OpsService().CredentialKey, time.Now().Add(25*time.Hour), 20)
	}
	if purge() == nil || !archived(t, h, w.ID) {
		t.Fatal("lost failed deletion")
	}
	s.failDelete.Store(false)
	if purge() != nil || archived(t, h, w.ID) || s.deletes.Load() != 2 {
		t.Fatal("retained expired file")
	}
	t.Log("wrong SHA/different retry 422, lost PUT/readback 503, late SQL failure 500, one ciphertext and exact retry 200, foreign and corrupt last frame 404 before output, expired 410, failed DELETE retried")
}

func TestFileStreamCancelDuringPutPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	s := registerStreamStore(t, h, "cancel", true)
	mustBind(t, h, s.id, 1, 0)
	p := newPeer(t, h, "cancel-stream")
	collectAccount(t, h, p.username)
	run := peerRun(t, h, p.host)
	w := claimStream(t, p)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	status := make(chan int, 1)
	go func() { status <- putStream(ctx, p, w, bytes.Repeat([]byte{53}, 3*frames.Size), false) }()
	select {
	case <-s.first:
	case <-ctx.Done():
		t.Fatal("no upload in progress")
	}
	request, stop := context.WithTimeout(ctx, 3*time.Second)
	_, err := h.Server.ExecutionService().CancelRun(request, h.EnvID, run.ID, execution.ResolutionInput{ActorID: run.Actor})
	stop()
	close(s.resume)
	if err != nil {
		t.Fatal("cancellation blocked behind object upload")
	}
	if code := <-status; code != 409 || s.created.Load() != 1 {
		t.Fatalf("canceled transfer status %d", code)
	}
	var clean bool
	if err = h.EnvDB().QueryRow(`SELECT t.status='canceled' AND j.digest IS NULL AND j.payload IS NULL FROM ops_basic_targets t JOIN ops_basic_jobs j USING(job) WHERE t.id=$1`, w.ID).Scan(&clean); err != nil || !clean {
		t.Fatal("canceled receipt exposed")
	}
	collectRequest(t, h, "GET", collectURL(h)+"/"+run.ID+"/targets/"+w.ID+"/download", nil, nil, 404, nil)
	if err = collect.PurgeExpired(t.Context(), h.DB, h.Server.OpsService().CredentialKey, time.Now().Add(10*time.Minute), 10); err != nil || s.deletes.Load() != 1 || archived(t, h, w.ID) {
		t.Fatal("unreclaimed late object")
	}
	t.Log("cancel committed during paused PUT, late completion 409, no success or download, reserved ciphertext reclaimed")
}

func TestFileStreamNegotiationAndLimitPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	s := registerStreamStore(t, h, "negotiate", false)
	mustBind(t, h, s.id, 1, 0)
	a, b := newPeer(t, h, "only-v1"), newPeer(t, h, "only-v2")
	collectAccount(t, h, a.username)
	peerRun(t, h, a.host, b.host)
	old, w := a.claim(t), claimStream(t, b)
	if old == nil {
		t.Fatal("no legacy claim")
	}
	if putStream(t.Context(), a, old, []byte("sample"), false) != 422 || b.file(t, w, []byte("sample"), false) != 422 {
		t.Fatal("upload switched negotiated mode")
	}
	// Check declared sizes directly at the actual router without transferring
	// a GiB of rejected input or allowing a transport to normalize the header.
	for _, length := range []int64{0, -1, agentproto.CollectionStreamMaxBytes + 1} {
		req := httptest.NewRequest("PUT", agentproto.OperationPrefix+w.ID+"/file", bytes.NewReader([]byte("sample")))
		req.ContentLength = length
		req.Header = streamHeaders(b)
		req.Header.Set("X-Content-Sha256", strings.Repeat("a", 64))
		req.Header.Set("Authorization", "Bearer "+b.client.Opts.Token)
		req.Header.Set("X-Node-ID", b.client.Opts.NodeID)
		req.Header.Set("X-Lease-Token", w.Lease)
		recorder := httptest.NewRecorder()
		h.HTTP.Config.Handler.ServeHTTP(recorder, req)
		if recorder.Code != 422 {
			t.Fatalf("invalid length %d status %d", length, recorder.Code)
		}
	}
	if s.attempts.Load() != 0 {
		t.Fatal("bad mode or length reached S3")
	}
	if a.file(t, old, []byte("sample"), false) != 200 || putStream(t.Context(), b, w, []byte("sample"), false) != 200 {
		t.Fatal("correct modes failed")
	}
	t.Log("pinned old and new claims reject mode switching, zero/unknown/1 GiB+1 return 422 before S3")
}

func TestFileStreamAgentLostReplyPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	s := registerStreamStore(t, h, "uncertain", false)
	mustBind(t, h, s.id, 1, 0)
	p, path := streamNode(t, h, "automatic-retry", 8<<20+37)
	collectAccount(t, h, p.username)
	run := peerRun(t, h, p.host)
	s.loseReply.Store(true)
	s.earlyConflict.Store(true)
	if err := operation.NewRunner(p.client).ServeBasicOperation(t.Context()); err != nil {
		t.Fatal("agent retry failed")
	}
	if s.created.Load() != 1 || s.attempts.Load() != 2 {
		t.Fatalf("agent PUT attempts=%d created=%d", s.attempts.Load(), s.created.Load())
	}
	link := receiptLink(t, h, run)
	checkStreamDownload(t, h, link, path, 8<<20+37, fileDigest(t, path))
	t.Log("agent recovered a lost PUT acknowledgment after early 412 without overwriting")
}
