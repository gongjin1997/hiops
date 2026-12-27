//go:build linux

package jobsapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hiops/internal/agent/operation"
	"hiops/internal/agent/transport"
	"hiops/internal/agentproto"
	"hiops/internal/execution"
	"hiops/internal/ops/collect"
	"hiops/internal/testkit/sampleproduct"
)

func scopeHeaders(p *collectionPeer) http.Header {
	hdr := streamHeaders(p)
	hdr.Set(agentproto.CollectionScopeHeader, agentproto.CollectionScopeVersion)
	return hdr
}

func scopedClaim(t *testing.T, p *collectionPeer) *agentproto.OperationWork {
	t.Helper()
	res, err := p.client.RequestHeaders(t.Context(), "POST", agentproto.OperationPrefix+"claim", "", nil, scopeHeaders(p))
	if err != nil {
		t.Fatal("claim failed")
	}
	defer res.Body.Close()
	w, err := operation.DecodeBasicOperationClaim(io.LimitReader(res.Body, 32<<10))
	if err != nil {
		t.Fatal("claim decode")
	}
	return w
}

func TestCollectionDirectoryRevocationPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	s := h.UseCollectionStore()
	p, _ := streamNode(t, h, "guarded-claim", 1<<20)
	q, _ := streamNode(t, h, "guarded-read", 1<<20)
	collectAccount(t, h, p.username)
	servePeer(t, p)
	servePeer(t, q)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.log"), []byte("private-marker-scope"), 0600); err != nil {
		t.Fatal("fixture")
	}
	g := grant(t, h, root, "granted")
	run := admitScoped(t, h, requestFile(p, g, "a.log", 4))
	revoke(t, h, g)
	if w := scopedClaim(t, p); w != nil {
		t.Fatal("revoked before claim")
	}
	if got := refreshCollection(t, h, run.ID); got.Status == execution.StatusSucceeded {
		t.Fatal("unclaimed success")
	}
	g = grant(t, h, root, "granted")
	req := requestFile(q, g, "a.log", 4)
	run = admitScoped(t, h, req)
	if q.claim(t) != nil {
		t.Fatal("old poll received a scoped operation")
	}
	w := scopedClaim(t, q)
	if w == nil || w.Collection == nil || w.Kind != agentproto.ScopedCollectionKind || w.Collection.Root != root || w.Collection.DirectoryID != g.ID || w.Collection.TailBytes != 4 {
		t.Fatal("missing grant")
	}
	bad := *w
	opt := *w.Collection
	opt.TailBytes = 5
	bad.Collection = &opt
	if res, sent := operation.NewRunner(q.client).ApplyBasicOperation(t.Context(), &bad); sent || res.Success || strings.Contains(res.Message, root) {
		t.Fatal("changed byte range accepted")
	}
	revoke(t, h, g)
	if res, sent := operation.NewRunner(q.client).ApplyBasicOperation(t.Context(), w); sent || res.Success || strings.Contains(res.Message, root) {
		t.Fatal("revoked heartbeat accepted")
	}
	if s.Calls("PUT") != 0 {
		t.Fatal("failed authorization uploaded data")
	}
	var safe bool
	if err := h.EnvDB().QueryRow(`SELECT bool_and(payload IS NULL AND digest IS NULL) FROM ops_basic_jobs`).Scan(&safe); err != nil || !safe {
		t.Fatal("published data after revocation")
	}
	t.Log("revoked before claim or before read and changed handoff rejected; old poll after admission received no work")
}

func TestCollectionDirectoryRevocationDuringTransferPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	s := registerStreamStore(t, h, "pause", true)
	mustBind(t, h, s.id, 1, 0)
	p, _ := streamNode(t, h, "guarded-finalize", 1<<20)
	collectAccount(t, h, p.username)
	servePeer(t, p)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.log"), bytes.Repeat([]byte{0x55}, 2<<20), 0600); err != nil {
		t.Fatal("fixture")
	}
	g := grant(t, h, root, "guard")
	run := admitScoped(t, h, requestFile(p, g, "a.log", 1<<20))
	id := run.Steps[0].Targets[0].ID
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- operation.NewRunner(p.client).ServeBasicOperation(ctx) }()
	select {
	case <-s.first:
	case <-ctx.Done():
		t.Fatal("PUT not reached")
	}
	revoke(t, h, g)
	close(s.resume)
	if err := <-done; err != nil {
		t.Fatal("expected failure acknowledgment")
	}
	if s.created.Load() != 1 || !archived(t, h, id) {
		t.Fatal("missing reserved object")
	}
	got := refreshCollection(t, h, run.ID)
	if got.Status == execution.StatusSucceeded || bytes.Contains(got.Steps[0].Targets[0].Output, []byte("download")) {
		t.Fatal("late receipt published")
	}
	collectRequest(t, h, "GET", collectURL(h)+"/"+run.ID+"/targets/"+id+"/download", nil, nil, 404, nil)
	if err := collect.PurgeExpired(t.Context(), h.DB, h.Server.OpsService().CredentialKey, time.Now().Add(10*time.Minute), 10); err != nil || archived(t, h, id) || s.deletes.Load() != 1 {
		t.Fatal("failed upload orphaned")
	}
	t.Log("grant revoked during paused PUT; no success or download, late ciphertext reclaimed")
}

func TestCollectionDirectoryRangeForgeryPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	s := h.UseCollectionStore()
	p, _ := streamNode(t, h, "range-check", 1<<20)
	collectAccount(t, h, p.username)
	servePeer(t, p)
	run := admitScoped(t, h, requestFile(p, savedGrant{}, collectPath, 4))
	w := scopedClaim(t, p)
	if w == nil {
		t.Fatal("missing task")
	}
	upload := func(src string, b []byte) int {
		hdr := scopeHeaders(p)
		sum := sha256.Sum256(b)
		hdr.Set("X-Content-Sha256", hex.EncodeToString(sum[:]))
		if src != "" {
			hdr.Set(agentproto.CollectionSourceHeader, src)
		}
		res, err := p.client.RequestHeaders(t.Context(), "PUT", agentproto.OperationPrefix+w.ID+"/file", w.Lease, bytes.NewReader(b), hdr)
		if err != nil {
			var remote *transport.ResponseError
			if errors.As(err, &remote) {
				return remote.Code
			}
			t.Fatal("PUT failed")
		}
		res.Body.Close()
		return res.StatusCode
	}
	data := []byte("last")
	for _, bad := range []string{"", "-1", "0", "3", "05", "+4", "999999999999999999999999"} {
		if code := upload(bad, data); code != 422 {
			t.Fatalf("bad length HTTP %d", code)
		}
	}
	if upload("12", []byte("wrong-length")) != 422 || s.Calls("PUT") != 0 {
		t.Fatal("full file silently accepted")
	}
	for attempt := 1; attempt <= 2; attempt++ {
		if code := upload("12", data); code != 200 || s.Calls("PUT") != 1 {
			t.Fatalf("range upload %d: HTTP %d, object writes %d", attempt, code, s.Calls("PUT"))
		}
	}
	if upload("15", data) != 409 || s.Calls("PUT") != 1 {
		t.Fatal("changed range did not conflict or wrote another object")
	}
	link := expectBytes(t, h, run, 12, 4, data)
	if _, err := h.EnvDB().Exec(`UPDATE ops_basic_jobs SET parameters=jsonb_set(parameters,'{collectionRange}', '{"mode":"tail","sourceSize":15,"offset":11,"length":4,"tailBytes":4}') WHERE fingerprint=$1`, collectionPrefix+w.ID); err != nil {
		t.Fatal(err)
	}
	raw := collectRequest(t, h, "GET", link, nil, nil, 404, nil)
	if bytes.Contains(raw, data) {
		t.Fatal("altered location emitted bytes")
	}
	t.Log("forged offsets and full-body fallback rejected, replay locked to source size, consistent-looking range substitution failed authenticated decryption")
}

// A registered directory is read like any path (2026-12-15): links that
// leave it, hard links, writable files and the node program's own
// directories are collected. Directories, empty and missing files fail
// without an object write or a local path in the result.
func TestCollectionDirectoryReadsOrdinaryFilesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	s := h.UseCollectionStore()
	p, _ := streamNode(t, h, "ordinary-files", 1<<20)
	servePeer(t, p)
	base := t.TempDir()
	dir := filepath.Join(base, "chosen")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal("fixture setup")
		}
	}
	must(os.Mkdir(dir, 0700))
	must(os.Mkdir(filepath.Join(dir, "folder"), 0700))
	must(os.WriteFile(filepath.Join(base, "outside"), []byte("outside-file"), 0600))
	must(os.Symlink("../outside", filepath.Join(dir, "soft")))
	must(os.Symlink("..", filepath.Join(dir, "alias")))
	must(os.Symlink("chosen", filepath.Join(base, "root-alias")))
	for _, parent := range []string{dir, p.client.Opts.Root, p.client.Opts.ExchangeRoot} {
		must(os.WriteFile(filepath.Join(parent, "report.txt"), []byte("report-file"), 0600))
	}
	must(os.Link(filepath.Join(base, "outside"), filepath.Join(dir, "hard")))
	must(os.WriteFile(filepath.Join(dir, "empty"), nil, 0600))
	must(os.WriteFile(filepath.Join(dir, "mutable"), []byte("mutable-file"), 0600))
	must(os.Chmod(filepath.Join(dir, "mutable"), 0666))
	g := grant(t, h, dir, "chosen")
	collect := func(gr savedGrant, name string) execution.Run {
		t.Helper()
		run := admitScoped(t, h, requestFile(p, gr, name, 3))
		servePeer(t, p)
		return run
	}
	puts := 0
	for _, tc := range []struct{ file, content string }{
		{"soft", "outside-file"}, {"alias/outside", "outside-file"}, {"hard", "outside-file"}, {"mutable", "mutable-file"},
	} {
		run := collect(g, tc.file)
		expectBytes(t, h, run, int64(len(tc.content)), 3, []byte(tc.content[len(tc.content)-3:]))
		if puts++; s.Calls("PUT") != puts {
			t.Fatalf("%s: object writes %d", tc.file, s.Calls("PUT"))
		}
	}
	for i, root := range []string{filepath.Join(base, "root-alias"), p.client.Opts.Root, p.client.Opts.ExchangeRoot} {
		run := collect(grant(t, h, root, fmt.Sprintf("allowed-%d", i)), "report.txt")
		expectBytes(t, h, run, int64(len("report-file")), 3, []byte("ile"))
		if puts++; s.Calls("PUT") != puts {
			t.Fatalf("root %d: object writes %d", i, s.Calls("PUT"))
		}
	}
	for _, file := range []string{"folder", "empty", "missing"} {
		run := collect(g, file)
		got := refreshCollection(t, h, run.ID)
		raw, _ := json.Marshal(got)
		if got.Status != execution.StatusFailed || bytes.Contains(raw, []byte(base)) || s.Calls("PUT") != puts {
			t.Fatalf("%s: status %s, object writes %d", file, got.Status, s.Calls("PUT"))
		}
	}
	t.Logf("links, hard links, writable files and node directories collected=%d; directory, empty and missing sources failed without a write", puts)
}

func TestCollectionDirectoryAuditRollbackPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	g := grant(t, h, t.TempDir(), "existing")
	_, err := h.DB.Exec(`CREATE FUNCTION reject_directory_audit() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'private-marker-audit'; END; $$;
 CREATE TRIGGER reject_directory_audit BEFORE INSERT ON audit_env_events FOR EACH ROW
 WHEN (NEW.action LIKE 'ops.file_collect.directory.%') EXECUTE FUNCTION reject_directory_audit()`)
	if err != nil {
		t.Fatal(err)
	}
	url := grantURL(h)
	path := filepath.Join(t.TempDir(), "private-marker")
	for _, raw := range [][]byte{
		collectRequest(t, h, "POST", url, collectMap{"name": "candidate", "path": path}, nil, 500, nil),
		collectRequest(t, h, "DELETE", url+"/"+g.ID, collectMap{"revision": 1}, nil, 500, nil),
	} {
		if bytes.Contains(raw, []byte(path)) || bytes.Contains(raw, []byte(g.Path)) {
			t.Fatal("physical path leaked on failure")
		}
	}
	var active struct{ Items []savedGrant }
	collectRequest(t, h, "GET", url, nil, nil, 200, &active)
	if len(active.Items) != 1 || active.Items[0] != g {
		t.Fatal("audit rejection did not roll back")
	}
	t.Log("synthetic audit failures rolled back grant and revoke, no path in either 500")
}
