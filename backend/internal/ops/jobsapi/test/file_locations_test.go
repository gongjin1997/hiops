package jobsapi_test

import (
	"bytes"
	"net/http"
	"strings"
	"testing"
	"time"

	"hiops/internal/execution"
	"hiops/internal/ops/collect"
	"hiops/internal/testkit/sampleproduct"
)

func objectKey(t *testing.T, h *sampleproduct.ClusterHarness, target, id string) string {
	t.Helper()
	var key string
	if err := h.DB.QueryRow(`SELECT object_key FROM ops_collection_objects WHERE environment_id=$1 AND target_id=$2 AND store_id=$3
 AND store_revision=1 AND expires_at>now()`, h.EnvID, target, id).Scan(&key); err != nil || !strings.HasPrefix(key, "collect/") || len(key) != 40 {
		t.Fatal("missing frozen random object name")
	}
	return key
}

func receiptLink(t *testing.T, h *sampleproduct.ClusterHarness, run execution.Run) string {
	t.Helper()
	got := refreshCollection(t, h, run.ID)
	if got.Status != execution.StatusSucceeded {
		t.Fatal("unverified run")
	}
	target := got.Steps[0].Targets[0]
	return collectURL(h) + "/" + got.ID + "/targets/" + target.ID + "/download"
}

func archived(t *testing.T, h *sampleproduct.ClusterHarness, id string) bool {
	t.Helper()
	var found bool
	if err := h.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM ops_collection_objects WHERE environment_id=$1 AND target_id=$2)`, h.EnvID, id).Scan(&found); err != nil {
		t.Fatal(err)
	}
	return found
}

func TestFileStoreFrozenAcrossSwitchPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	a, b := registerStorage(t, h, "before"), registerStorage(t, h, "after")
	p, q := newPeer(t, h, "before-switch"), newPeer(t, h, "after-switch")
	mustBind(t, h, a.ID, 1, 0)
	first := peerRun(t, h, p.host)
	id := first.Steps[0].Targets[0].ID
	k1 := objectKey(t, h, id, a.ID)
	// Switch before the node even claims work. An idempotent replay cannot
	// replace the previously admitted target or reserve another object.
	mustBind(t, h, b.ID, 1, 1)
	if peerRun(t, h, p.host).ID != first.ID {
		t.Fatal("admission replay moved the file")
	}
	v := collectMap{"revision": 1}
	path := fileStores + "/" + a.ID
	edit := a.Form(h.EnvID, "renamed")
	edit["revision"] = 1
	collectRequest(t, h, "PUT", path, edit, nil, 409, nil)
	collectRequest(t, h, "DELETE", path, v, nil, 409, nil)
	second := peerRun(t, h, q.host)
	k2 := objectKey(t, h, second.Steps[0].Targets[0].ID, b.ID)
	if k1 == k2 {
		t.Fatal("object name reused")
	}
	one, two := []byte("private-marker-original"), []byte("private-marker-replaced")
	wa, wb := p.claim(t), q.claim(t)
	if p.file(t, wa, one, false) != 200 || q.file(t, wb, two, false) != 200 || p.file(t, wa, one, false) != 200 {
		t.Fatal("upload or replay failed")
	}
	if a.Calls("PUT") != 1 || b.Calls("PUT") != 1 || len(a.Read(k1)) <= len(one) || len(b.Read(k2)) <= len(two) || bytes.Contains(a.Read(k1), one) || bytes.Contains(b.Read(k2), two) || a.Read(k2) != nil || b.Read(k1) != nil {
		t.Fatal("incorrect backend, duplicate or plaintext")
	}
	l1, l2 := receiptLink(t, h, first), receiptLink(t, h, second)
	var ok bool
	if err := h.EnvDB().QueryRow(`SELECT count(*)=2 AND bool_and(payload IS NULL) AND NOT EXISTS(SELECT 1 FROM delivery_files)
 FROM ops_jobs WHERE starts_with(fingerprint,$1)`, collectionPrefix).Scan(&ok); err != nil || !ok {
		t.Fatal("file persisted in SQL")
	}
	if !bytes.Equal(collectRequest(t, h, "GET", l1, nil, nil, 200, nil), one) || !bytes.Equal(collectRequest(t, h, "GET", l2, nil, nil, 200, nil), two) {
		t.Fatal("download after switch")
	}
	other := collectionMember(t, h, "different-owner", "operate")
	gets := a.Calls("GET")
	collectRequest(t, other, "GET", l1, nil, nil, 404, nil)
	collectRequest(t, h, "GET", strings.Replace(l1, h.EnvID, "main", 1), nil, nil, 404, nil)
	if a.Calls("GET") != gets {
		t.Fatal("unprivileged S3 access")
	}
	saved := a.Read(k1)
	a.Replace(k1, b.Read(k2))
	collectRequest(t, h, "GET", l1, nil, nil, 404, nil)
	b.Replace(k1, saved)
	a.Replace(k1, nil)
	gets = b.Calls("GET")
	collectRequest(t, h, "GET", l1, nil, nil, 404, nil)
	if b.Calls("GET") != gets {
		t.Fatal("missing archive fell through to new backend")
	}
	a.Replace(k1, saved)
	if _, err := h.DB.Exec("UPDATE ops_collection_objects SET store_id=$1 WHERE target_id=$2", b.ID, id); err != nil {
		t.Fatal(err)
	}
	collectRequest(t, h, "GET", l1, nil, nil, 404, nil)
	if b.Calls("GET") != gets {
		t.Fatal("changed pointer followed before pin check")
	}
	// An altered locator must not delete a different backend's object either.
	if _, err := h.DB.Exec("UPDATE ops_collection_objects SET expires_at=now()-interval '1 hour' WHERE target_id=$1", id); err != nil {
		t.Fatal(err)
	}
	if err := collect.PurgeExpired(t.Context(), h.DB, h.Server.OpsService().CredentialKey, time.Now(), 1); err == nil || b.Calls("DELETE") != 0 || !archived(t, h, id) {
		t.Fatal("cleanup followed a changed locator")
	}
	if _, err := h.DB.Exec("UPDATE ops_collection_objects SET store_id=$1,expires_at=now()+interval '24 hours' WHERE target_id=$2", a.ID, id); err != nil {
		t.Fatal(err)
	}
	b.Replace(k1, nil)
	collectRequest(t, h, "DELETE", path, v, nil, 409, nil)
	if _, err := h.EnvDB().Exec("UPDATE ops_job_targets SET finished_at=now()-interval '25 hours' WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.Exec("UPDATE ops_collection_objects SET expires_at=now()-interval '1 hour' WHERE target_id=$1", id); err != nil {
		t.Fatal(err)
	}
	collectRequest(t, h, "GET", l1, nil, nil, 410, nil)
	a.Fail("DELETE")
	if _, err := h.Server.RunRetentionPurgeOnceForTest(t.Context(), time.Now(), 5); err == nil || a.Calls("DELETE") != 1 || !archived(t, h, id) || a.Read(k1) == nil {
		t.Fatal("failed cleanup discarded locator")
	}
	collectRequest(t, h, "DELETE", path, v, nil, 409, nil)
	a.Fail("")
	if _, err := h.Server.RunRetentionPurgeOnceForTest(t.Context(), time.Now(), 5); err != nil {
		t.Fatal("cleanup retry failed", err)
	}
	if archived(t, h, id) || a.Read(k1) != nil || a.Calls("DELETE") != 2 || b.Calls("DELETE") != 0 || !bytes.Equal(two, collectRequest(t, h, "GET", l2, nil, nil, 200, nil)) {
		t.Fatal("cleanup crossed store or left object")
	}
	collectRequest(t, h, "DELETE", path, v, nil, 200, nil)
	collectRequest(t, h, "GET", l1, nil, nil, 410, nil)
	t.Log("A admitted before A→B, A and B one conditional ciphertext write each, owner/foreign/missing/wrong-object/changed-locator denials, expired 410, failed delete retained, scheduler retry deleted only A")
}

func TestFileStorePutAndReceiptRollbackPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	s := h.UseCollectionStore()
	p := newPeer(t, h, "store-rollback")
	run := peerRun(t, h, p.host)
	work := p.claim(t)
	if work == nil {
		t.Fatal("unclaimed work")
	}
	key := objectKey(t, h, work.ID, s.ID)
	data := []byte("private-marker-rollback")
	s.Fail("PUT")
	if code := p.file(t, work, data, false); code != http.StatusServiceUnavailable || s.Read(key) != nil {
		t.Fatalf("failed PUT returned HTTP %d or left an object", code)
	}
	s.Fail("")
	// Fail after the PUT and receipt callback, before metadata publication.
	db := h.EnvDB()
	if _, err := db.Exec(`CREATE FUNCTION fail_file_receipt() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'simulated receipt rollback'; END; $$;
 CREATE TRIGGER fail_file_receipt BEFORE UPDATE OF digest ON ops_jobs
 FOR EACH ROW WHEN (NEW.digest IS NOT NULL) EXECUTE FUNCTION fail_file_receipt()`); err != nil {
		t.Fatal(err)
	}
	if code := p.file(t, work, data, false); code != http.StatusInternalServerError {
		t.Fatalf("unexpected rollback status %d", code)
	}
	prior := s.Read(key)
	var clean bool
	if err := db.QueryRow(`SELECT t.status='running' AND j.digest IS NULL AND j.payload IS NULL FROM ops_job_targets t
 JOIN ops_jobs j ON j.id=t.job WHERE t.id=$1`, work.ID).Scan(&clean); err != nil || !clean || len(prior) == 0 || !archived(t, h, work.ID) {
		t.Fatal("partial receipt, fallback, or lost locator")
	}
	if _, err := db.Exec("DROP TRIGGER fail_file_receipt ON ops_jobs"); err != nil {
		t.Fatal(err)
	}
	if p.file(t, work, []byte("private-marker-different"), false) != 422 || !bytes.Equal(s.Read(key), prior) {
		t.Fatal("conflicting retry overwrote reserved object")
	}
	if p.file(t, work, data, false) != 200 || !bytes.Equal(s.Read(key), prior) {
		t.Fatal("authenticated retry did not reuse reserved object")
	}
	link := receiptLink(t, h, run)
	if !bytes.Equal(data, collectRequest(t, h, "GET", link, nil, nil, 200, nil)) {
		t.Fatal("restored receipt bytes")
	}
	t.Log("failed PUT and SQL rollback after PUT produced no partial receipt, conflicting retry rejected, exact retry recovered original ciphertext")
}

func TestFileStorePendingCleanupPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	s := h.UseCollectionStore()
	a, b := newPeer(t, h, "pending-orphan"), newPeer(t, h, "pending-absent")
	run := peerRun(t, h, a.host, b.host)
	w := a.claim(t)
	if w == nil {
		t.Fatal("no pending work")
	}
	k := objectKey(t, h, w.ID, s.ID)
	s.Fail("GET")
	if code := a.file(t, w, []byte("private-marker-pending"), false); code != http.StatusServiceUnavailable || s.Read(k) == nil {
		t.Fatalf("failed readback returned HTTP %d or lost the uploaded object", code)
	}
	s.Fail("")
	// Both the queued and the partially uploaded reservation expire three minutes
	// after the job deadline. Exercise the actual schedule without changing the rows.
	var correct bool
	if err := h.EnvDB().QueryRow(`SELECT count(*)=2 AND bool_and(o.expires_at=j.deadline+interval '3 minutes')
FROM ops_collection_objects o JOIN ops_jobs j ON j.id=o.job WHERE o.environment_id=$1`, h.EnvID).Scan(&correct); err != nil || !correct {
		t.Fatal("pending expiry mismatch", err)
	}
	// 数据库没有删除定位记录时，不能先删除对象或写成功审计。
	if _, err := h.DB.Exec(`CREATE FUNCTION hold_collection() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN RETURN NULL; END $$;
	CREATE TRIGGER hold_collection BEFORE DELETE ON ops_collection_objects FOR EACH ROW EXECUTE FUNCTION hold_collection()`); err != nil {
		t.Fatal(err)
	}
	purge := func() error {
		return collect.PurgeExpired(t.Context(), h.DB, h.Server.OpsService().CredentialKey, time.Now().Add(10*time.Minute), 10)
	}
	if err := purge(); err == nil || !archived(t, h, w.ID) || s.Read(k) == nil || s.Calls("DELETE") != 0 {
		t.Errorf("expected retry with intact object and locator, got %v", err)
	}
	var pending, events int
	if err := h.DB.QueryRow(`SELECT count(*) FILTER(WHERE last_failure_at IS NOT NULL),
	(SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action='ops.file_collect.expire')
	FROM ops_collection_objects WHERE environment_id=$1`, h.EnvID).Scan(&pending, &events); err != nil || pending != 2 || events != 0 {
		t.Errorf("pending %d events %d err %v", pending, events, err)
	}
	if _, err := h.DB.Exec("DROP TRIGGER hold_collection ON ops_collection_objects"); err != nil {
		t.Fatal(err)
	}
	if err := purge(); err != nil {
		t.Fatal(err)
	}
	if err := h.DB.QueryRow(`SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action='ops.file_collect.expire'`, h.EnvID).Scan(&events); err != nil || events != 2 {
		t.Errorf("cleanup audit count %d: %v", events, err)
	}
	for _, target := range run.Steps[0].Targets {
		if archived(t, h, target.ID) {
			t.Fatal("pending reference stranded")
		}
	}
	if s.Calls("DELETE") != 2 || s.Read(k) != nil {
		t.Fatal("pending object not reclaimed")
	}
	t.Log("failed post-PUT readback and never-uploaded reservation both reclaimed, including missing-object 404")
}
