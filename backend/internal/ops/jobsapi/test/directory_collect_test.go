//go:build linux

package jobsapi_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hiops/internal/agent/operation"
	"hiops/internal/agentproto"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/ops/collect"
	"hiops/internal/testkit/sampleproduct"
)

type savedGrant struct {
	ID, Name, Path string
	Revision       int64
}

func grantURL(h *sampleproduct.ClusterHarness) string { return collectURL(h) + "/directories" }

func grant(t *testing.T, h *sampleproduct.ClusterHarness, dir, name string) savedGrant {
	t.Helper()
	var g savedGrant
	collectRequest(t, h, "POST", grantURL(h), collectMap{"name": name, "path": dir}, nil, 201, &g)
	if len(g.ID) != 32 || g.Revision != 1 || g.Path != dir || g.Name != name {
		t.Fatal("invalid grant")
	}
	return g
}
func revoke(t *testing.T, h *sampleproduct.ClusterHarness, g savedGrant) {
	t.Helper()
	var result struct {
		ID       string
		Revision int64
	}
	collectRequest(t, h, "DELETE", grantURL(h)+"/"+g.ID, collectMap{"revision": g.Revision}, nil, 200, &result)
	if result.ID != g.ID || result.Revision != g.Revision+1 {
		t.Fatal("incorrect revocation")
	}
}

func requestFile(p *collectionPeer, g savedGrant, file string, tail int64) collectMap {
	body := collectMap{"hosts": []string{p.host}, "executeUser": p.username, "path": file}
	if g.ID != "" {
		body["directoryId"] = g.ID
		body["directoryRevision"] = g.Revision
	}
	if tail != 0 {
		body["tailBytes"] = tail
	}
	return body
}
func admitScoped(t *testing.T, h *sampleproduct.ClusterHarness, body collectMap) execution.Run {
	t.Helper()
	var run execution.Run
	raw := collectRequest(t, h, "POST", collectURL(h), body, nil, 202, &run)
	if len(run.Steps) != 1 || len(run.Steps[0].Targets) != 1 || bytes.Contains(raw, []byte("private-marker")) {
		t.Fatal("bad scoped acceptance")
	}
	return run
}
func servePeer(t *testing.T, p *collectionPeer) {
	t.Helper()
	if err := operation.NewRunner(p.client).ServeBasicOperation(t.Context()); err != nil {
		t.Fatal("local scope operation failed")
	}
}
func expectBytes(t *testing.T, h *sampleproduct.ClusterHarness, run execution.Run, srcSize, tail int64, want []byte) string {
	t.Helper()
	run = refreshCollection(t, h, run.ID)
	if run.Status != execution.StatusSucceeded {
		t.Fatalf("receipt status %s", run.Status)
	}
	var out struct {
		Size             int64
		Download, SHA256 string
		Range            *agentproto.CollectionRange
	}
	target := run.Steps[0].Targets[0]
	if json.Unmarshal(target.Output, &out) != nil || out.Range == nil {
		t.Fatal("no byte range")
	}
	sum := sha256.Sum256(want)
	length := int64(len(want))
	mode := "full"
	if tail > 0 {
		mode = "tail"
	}
	r := out.Range
	if out.SHA256 != hex.EncodeToString(sum[:]) || out.Size != length || r.Length != length || r.Offset != srcSize-length || r.Mode != mode || r.TailBytes != tail || r.SourceSize != srcSize {
		t.Fatal("wrong authenticated interval")
	}
	if !bytes.Equal(want, collectRequest(t, h, "GET", out.Download, nil, nil, 200, nil)) {
		t.Fatal("wrong downloaded interval")
	}
	return out.Download
}

func TestCollectionDirectoryWindowsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	s := h.UseCollectionStore()
	p, workspace := streamNode(t, h, "scoped-windows", 1<<20)
	collectAccount(t, h, p.username)
	servePeer(t, p)
	root := t.TempDir()
	dir := filepath.Join(root, "private-marker-log")
	if os.Mkdir(dir, 0700) != nil {
		t.Fatal("fixture directory")
	}
	g := grant(t, h, dir, "logs")
	body := []byte("secret-prefix\x00\x01\nverified-tail")
	if os.WriteFile(filepath.Join(dir, "sample.log"), body, 0600) != nil {
		t.Fatal("fixture write")
	}
	op := collectionMember(t, h, "scope-user", "operate")
	var link string
	for _, n := range []int64{0, 1, 13, int64(len(body)), int64(len(body)) + 1, 1 << 30} {
		run := admitScoped(t, op, requestFile(p, g, "sample.log", n))
		servePeer(t, p)
		want := body
		if n > 0 && n < int64(len(body)) {
			want = body[int64(len(body))-n:]
		}
		link = expectBytes(t, op, run, int64(len(body)), n, want)
	}
	// Snapshot a small suffix of a source larger than the full-file cap.
	const huge = int64((1 << 30) + 113)
	f, err := os.OpenFile(workspace, os.O_RDWR, 0)
	if err != nil {
		t.Fatal("workspace")
	}
	if f.Truncate(huge) != nil {
		t.Fatal("sparse fixture")
	}
	if _, err = f.WriteAt(body, huge-int64(len(body))); err != nil {
		t.Fatal("tail write")
	}
	f.Close()
	run := admitScoped(t, op, requestFile(p, savedGrant{}, collectPath, 13))
	servePeer(t, p)
	expectBytes(t, op, run, huge, 13, body[len(body)-13:])
	gets := s.Calls("GET")
	collectRequest(t, h, "GET", link, nil, nil, 404, nil)
	revoke(t, h, g)
	renewed := grant(t, h, dir, "logs")
	if renewed.ID == g.ID {
		t.Fatal("grant ID reused")
	}
	collectRequest(t, op, "GET", link, nil, nil, 404, nil)
	if s.Calls("GET") != gets {
		t.Fatal("unauthorized read reached S3")
	}
	var clean bool
	if err = h.EnvDB().QueryRow(`SELECT count(*)=7 AND bool_and(payload IS NULL AND parameters->>'collectionStream'='frames-v1'
 AND parameters->'collectionRange' IS NOT NULL AND position('private-marker' in parameters::text)=0) FROM ops_basic_jobs`).Scan(&clean); err != nil || !clean {
		t.Fatal("physical root or payload in transport")
	}
	if err = collect.PurgeExpired(t.Context(), h.DB, h.Server.OpsService().CredentialKey, time.Now().Add(25*time.Hour), 10); err != nil || s.Calls("DELETE") != 7 {
		t.Fatal("expiry bypassed by revocation")
	}
	t.Log("full, final byte, short/equal/long and 1 GiB tail requests, sparse source >1 GiB returned 13 bytes; scope, owner, SHA-256, SQL NULL, post-revoke denial and cleanup verified")
}

func TestCollectionDirectoryRolesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	admin := collectionMember(t, h, "scope-admin", "manage")
	op := collectionMember(t, h, "scope-op", "operate")
	read := collectionMember(t, h, "scope-view", "read")
	var env struct{ ID string }
	h.API("POST", "/api/v1/system/environments", collectMap{"name": "scope-other", "class": "staging", "stageRoot": t.TempDir()}, 201, &env)
	other := *h
	other.EnvID = env.ID
	dir := filepath.Join(t.TempDir(), "private-marker-root")
	if os.Mkdir(dir, 0700) != nil {
		t.Fatal("temp directory")
	}
	in := collectMap{"path": dir, "name": "logs"}
	url := grantURL(h)
	for _, user := range []*sampleproduct.ClusterHarness{read, op} {
		collectRequest(t, user, "GET", url, nil, nil, 403, nil)
		collectRequest(t, user, "POST", url, in, nil, 403, nil)
	}
	collectRequest(t, read, "GET", url+"/candidates", nil, nil, 403, nil)
	g := grant(t, admin, dir, "logs")
	var full struct{ Items []savedGrant }
	collectRequest(t, admin, "GET", url, nil, nil, 200, &full)
	if len(full.Items) != 1 || full.Items[0] != g {
		t.Fatal("wrong admin view")
	}
	hdr := map[string]string{httpx.IdempotencyKeyHeader: "second-environment-fixture"}
	first := collectRequest(t, &other, "POST", grantURL(&other), in, hdr, 201, nil)
	if !bytes.Equal(first, collectRequest(t, &other, "POST", grantURL(&other), in, hdr, 201, nil)) {
		t.Fatal("grant replay changed")
	}
	var foreign savedGrant
	if json.Unmarshal(first, &foreign) != nil || foreign.ID == g.ID {
		t.Fatal("unscoped grant")
	}
	var choices struct{ Items []savedGrant }
	raw := collectRequest(t, op, "GET", url+"/candidates", nil, nil, 200, &choices)
	if len(choices.Items) != 1 || choices.Items[0].ID != g.ID || bytes.Contains(raw, []byte("path")) || bytes.Contains(raw, []byte(dir)) || bytes.Contains(raw, []byte(foreign.ID)) {
		t.Fatal("unnecessary scope data in candidates")
	}
	collectRequest(t, op, "DELETE", url+"/"+g.ID, collectMap{"revision": 1}, nil, 403, nil)
	collectRequest(t, h, "DELETE", url+"/"+foreign.ID, collectMap{"revision": 1}, nil, 404, nil)
	collectRequest(t, admin, "DELETE", url+"/"+g.ID, collectMap{"revision": 2}, nil, 409, nil)
	collectRequest(t, admin, "POST", url, collectMap{"name": "other", "path": dir}, nil, 409, nil)
	collectRequest(t, admin, "POST", url, collectMap{"name": "LOGS", "path": t.TempDir()}, nil, 409, nil)
	p := newPeer(t, h, "foreign-test")
	collectAccount(t, h, p.username)
	before := snapshotOpsDB(t, t.Context(), h.DB)
	collectRequest(t, h, "POST", collectURL(h), requestFile(p, foreign, "a.log", 0), nil, 404, nil)
	want := requestFile(p, g, "a.log", 1)
	want["directoryRevision"] = 2
	collectRequest(t, h, "POST", collectURL(h), want, nil, 409, nil)
	var e httpx.ErrorEnvelope
	collectRequest(t, h, "POST", collectURL(h), requestFile(p, g, "a.log", 1), nil, 409, &e)
	if e.Error.Code != httpx.ErrCodeGateUnsatisfied || before != snapshotOpsDB(t, t.Context(), h.DB) || p.claim(t) != nil {
		t.Fatal("legacy node received enhanced work")
	}
	start := make(chan struct{})
	results := make(chan int, 2)
	for range 2 {
		go func() {
			<-start
			res := admin.DoRaw("DELETE", url+"/"+g.ID, collectMap{"revision": 1}, nil)
			_, _ = io.Copy(io.Discard, res.Body)
			res.Body.Close()
			results <- res.StatusCode
		}()
	}
	close(start)
	x, y := <-results, <-results
	if !(x == 200 && y == 409 || x == 409 && y == 200) {
		t.Fatalf("revoke race %d %d", x, y)
	}
	collectRequest(t, h, "POST", collectURL(h), requestFile(p, g, "a.log", 0), nil, 404, nil)
	raw = collectRequest(t, op, "GET", url+"/candidates", nil, nil, 200, nil)
	if bytes.Contains(raw, []byte(g.ID)) {
		t.Fatal("revoked candidate")
	}
	var ok bool
	if err := h.DB.QueryRow(`SELECT count(*)=2 AND count(*) FILTER (WHERE action='ops.file_collect.directory.grant')=1
 AND count(*) FILTER (WHERE action='ops.file_collect.directory.revoke')=1 AND bool_and(position('private-marker' in row_to_json(a)::text)=0)
 FROM audit_env_events a WHERE environment_id=$1 AND resource_id=$2`, h.EnvID, g.ID).Scan(&ok); err != nil || !ok {
		t.Fatal("unexpected directory audit", err)
	}
	t.Log("two environments; admin-only CRUD, operation candidates masked, viewer denied, cross-env 404, stale revision and duplicate 409, revoke race 200/409, two safe audits")
}

func TestCollectionDirectoryInputPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	// Any canonical absolute directory can be registered (2026-12-15).
	for i, dir := range []string{"/", "/etc", "/root", "/home", "/var/log", "/opt/hiops/files", "/tmp/.hidden"} {
		grant(t, h, dir, fmt.Sprintf("anywhere-%d", i))
	}
	for _, dir := range []string{"", "relative", "/tmp/a/../b", "/tmp/dir/", "/tmp/a//b", "/tmp/x\n"} {
		collectRequest(t, h, "POST", grantURL(h), collectMap{"name": "bad", "path": dir}, nil, 422, nil)
	}
	g := grant(t, h, t.TempDir(), "allowed")
	p := newPeer(t, h, "invalid-request")
	before := snapshotOpsDB(t, t.Context(), h.DB)
	for _, name := range []string{"", ".", "..", "./test", "../outside", "nested/../file", "//abs", "/absolute", "one/", "a\\b", "a\u0000b", "abc//file", "foo/ .log"} {
		collectRequest(t, h, "POST", collectURL(h), requestFile(p, g, name, 0), nil, 422, nil)
	}
	for _, tail := range []any{0, -1, 1073741825, nil, "3", 1.5, true} {
		in := requestFile(p, savedGrant{}, collectPath, 0)
		in["tailBytes"] = tail
		collectRequest(t, h, "POST", collectURL(h), in, nil, 422, nil)
	}
	for _, bad := range []string{"directoryId", "directoryRevision", "root", "directoryPath", "tail_bytes", "offset", "tail"} {
		in := requestFile(p, savedGrant{}, collectPath, 0)
		in[bad] = "invalid"
		raw := collectRequest(t, h, "POST", collectURL(h), in, nil, 422, nil)
		if strings.Contains(string(raw), "private-marker") {
			t.Fatal("unsafe input echo")
		}
	}
	if before != snapshotOpsDB(t, t.Context(), h.DB) || p.claim(t) != nil {
		t.Fatal("malformed inputs admitted work")
	}
	t.Log("any absolute directory registered; unclean paths, invalid tail and ambiguous selections rejected before work")
}
