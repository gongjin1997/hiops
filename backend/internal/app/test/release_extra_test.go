package app_test

import (
	"bytes"
	"context"
	"crypto/sha512"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"

	_ "github.com/lib/pq"

	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/release"
	"hiops/internal/httpx"
	"hiops/internal/testkit"
)

func TestHostSoftwareDistributionAndLeasePostgres(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	s, h := projectionServer(t, Options{SoftwarePackageRoot: root})
	admin := loginProjectionUser(t, h, "admin")
	grantProjectionUser(t, h, admin, "main", "software-viewer", "read")
	viewer := loginProjectionUser(t, h, "software-viewer")
	bundle := []byte("synthetic software repository content for transfer verification")
	sum := sha512.Sum512(bundle)
	digest := hex.EncodeToString(sum[:])
	envDB := mainEnvDB(t, s)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.DB.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	envExec := func(q string, args ...any) {
		t.Helper()
		if _, err := envDB.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	token := "isolated-owner-node"
	exec("INSERT INTO node_agents(id,environment_id,name,address,token_hash) VALUES ('sw-node','main','host','127.0.0.1',$1)", releaseHash([]byte(token)))
	body, _ := json.Marshal(map[string]string{"kind": "elasticsearch", "version": "8.19.25", "sha512": digest})
	envExec("INSERT INTO software_artifacts(id,environment_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,body) VALUES ('sw-manifest','main','release','search','1','package.json',$1,octet_length($2::bytea),'inline',$2::bytea)", releaseHash(body), body)
	envExec("INSERT INTO software_artifacts(id,environment_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,body) VALUES ('plain','main','release','readme','1','note.txt',$1,4,'inline','note')", releaseHash([]byte("note")))
	put := func(scope, id string, body []byte, user *http.Cookie, want int) {
		t.Helper()
		req := httptest.NewRequest("PUT", testNativeAPI+"/environments/"+scope+"/artifacts/"+id+"/archive", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/gzip")
		if user != nil {
			req.AddCookie(user)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("upload returned %d, want %d: %s", rec.Code, want, rec.Body.String())
		}
		if want == 200 {
			var receipt struct {
				SHA512 string
				Size   int64
			}
			if json.Unmarshal(rec.Body.Bytes(), &receipt) != nil || receipt.SHA512 != digest || receipt.Size != int64(len(bundle)) {
				t.Fatalf("archive receipt does not identify the verified file")
			}
		}
	}
	// Product-version manifests may point to a stored file instead of an inline body.
	location := filepath.Join(t.TempDir(), "package.json")
	if err := os.WriteFile(location, body, 0600); err != nil {
		t.Fatal(err)
	}
	envExec(`INSERT INTO software_artifacts(id,environment_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,storage_location)
 VALUES ('local-manifest','main','release','stored','1','package.json',$1,$2,'local',$3)`, releaseHash(body), len(body), location)
	put("main", "local-manifest", bundle, admin, 200)
	if err := os.WriteFile(location, bytes.Replace(body, []byte("8.19.25"), []byte("8.19.26"), 1), 0600); err != nil {
		t.Fatal(err)
	}
	put("main", "local-manifest", bundle, admin, 422)
	put("main", "sw-manifest", bundle, viewer, 403)
	put("unregistered", "sw-manifest", bundle, admin, 404)
	put("main", "missing", bundle, admin, 404)
	put("main", "plain", bundle, admin, 422)
	put("main", "sw-manifest", []byte("wrong bytes"), admin, 422)
	put("main", "sw-manifest", bundle, admin, 200)
	put("main", "sw-manifest", bundle, admin, 200)
	dir, err := s.ReleaseService().HostSoftwareDirectory("main", false)
	if err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 || files[0].Name() != digest+".tar.gz" {
		t.Fatal("partial or duplicate software package", err)
	}
	envExec("INSERT INTO config_files(id,file_name,current_version) VALUES ('sw-config','config',1)")
	envExec("INSERT INTO config_file_revisions(file_id,revision,version_id,contents,content_encoding) VALUES('sw-config',1,'sw-conf-v1',convert_to('node.name: host','UTF8'),'utf8')")
	input := releaseInput{Name: "host installation", Application: "search", ArtifactID: "sw-manifest", ConfigVersionID: "sw-conf-v1", NodeIDs: []string{"sw-node"}, PackageFormat: "elasticsearch-tar"}
	job, fresh, err := s.ReleaseService().CreateReleaseTransaction(t.Context(), "main", "initial-admin", "software-fixture", "software", input)
	if err != nil || !fresh {
		t.Fatal("typed installation was not admitted", err)
	}
	actual, err := s.ReleaseService().ReadReleaseDetail(t.Context(), "main", job)
	if err != nil || actual.PackageFormat != input.PackageFormat || len(actual.Nodes) != 1 {
		t.Fatal("release lost required package format", err)
	}
	claim := func(support bool) *agentproto.ReleaseWork {
		t.Helper()
		req := httptest.NewRequest("POST", agentAPIPrefix+"/claim", nil)
		req.Header.Set("X-Node-ID", "sw-node")
		req.Header.Set("Authorization", "Bearer "+token)
		if support {
			req.Header.Set("X-HiOPS-Software-Install", "1")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var reply agentproto.ClaimReply
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &reply) != nil {
			t.Fatalf("claim: %d %s", rec.Code, rec.Body.String())
		}
		return reply.Work
	}
	if claim(false) != nil {
		t.Fatal("old agent was offered software install as ordinary file delivery")
	}
	current := claim(true)
	if current == nil || current.PackageFormat != "elasticsearch-tar" {
		t.Fatal("software capable node was not offered required installation")
	}
	download := func(lease, credential string, want int) {
		t.Helper()
		req := httptest.NewRequest("GET", agentAPIPrefix+"/tasks/"+current.TaskID+"/software-package", nil)
		req.Header.Set("Authorization", "Bearer "+credential)
		req.Header.Set("X-Node-ID", "sw-node")
		req.Header.Set("X-Lease-Token", lease)
		resp := httptest.NewRecorder()
		h.ServeHTTP(resp, req)
		if resp.Code != want {
			t.Errorf("download = %d, want %d", resp.Code, want)
		}
		if resp.Code == 200 {
			received, err := io.ReadAll(resp.Body)
			if err != nil || !bytes.Equal(received, bundle) {
				t.Fatal("downloaded bytes did not match immutable content")
			}
		}
	}
	download(strings.Repeat("0", 64), token, 409)
	download(current.LeaseToken, "wrong-node-key", 401)
	download(current.LeaseToken, token, 200)
	exec("UPDATE release_records SET cancel_requested=true WHERE id=$1", job)
	download(current.LeaseToken, token, 409)
	if _, err := os.Stat(filepath.Join(root, releaseHash([]byte("unregistered")))); !os.IsNotExist(err) {
		t.Fatal("outside-environment archive created")
	}
}

// Each run uses an isolated schema in the test database.
func TestReleaseTransactionsPostgres(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_RELEASE_DSN")
	if dsn == "" {
		t.Skip("HIOPS_TEST_RELEASE_DSN not set")
	}
	db := freshIntegrationDB(t, dsn)
	ctx := context.Background()
	s, err := New(ctx, db, Options{AdminPassword: "release-fixture-password", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Envs.Close()
	envDB := mainEnvDB(t, s)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	envExec := func(query string, args ...any) {
		t.Helper()
		if _, err := envDB.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO node_agents(id,environment_id,name,address,token_hash) VALUES ('r-n1','main','node one','fixture',$1),('r-n2','main','node two','fixture',$2)`, releaseHash([]byte("n1")), releaseHash([]byte("n2")))
	envExec(`INSERT INTO config_files(id,file_name,current_version) VALUES ('r-cfg','settings',1)`)
	envExec(`INSERT INTO config_file_revisions(file_id,revision,version_id,contents,content_encoding) VALUES ('r-cfg',1,'r-config',convert_to('x=1','UTF8'),'utf8')`)
	for _, version := range []string{"one", "two"} {
		body := []byte("test payload " + version)
		envExec(`INSERT INTO software_artifacts(id,environment_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,body) VALUES ($1,'main','release','fixture artifact',$2,'fixture',$3,octet_length($4::bytea),'inline',$4::bytea)`, "r-"+version, version, releaseHash(body), body)
	}
	agent := release.ReleaseAgentIdentity{ID: "r-n1", Project: "main"}
	create := func(version, key string) (string, bool) {
		t.Helper()
		input := releaseInput{Name: "fixture", Application: "demo", ArtifactID: "r-" + version, ConfigVersionID: "r-config", NodeIDs: []string{agent.ID}}
		id, fresh, err := s.ReleaseService().CreateReleaseTransaction(ctx, agent.Project, "initial-admin", key, version, input)
		if err != nil {
			t.Fatal(err)
		}
		return id, fresh
	}
	claim := func() *agentproto.ReleaseWork {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := lockReleaseProject(ctx, tx, agent.Project); err != nil {
			t.Fatal(err)
		}
		w, err := s.ReleaseService().TakeReleaseTask(ctx, tx, agent, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		return w
	}
	report := func(identity release.ReleaseAgentIdentity, work *agentproto.ReleaseWork, status string, progress int) error {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := lockReleaseProject(ctx, tx, identity.Project); err != nil {
			t.Fatal(err)
		}
		result, err := s.ReleaseService().UpdateReleaseReport(ctx, tx, identity, work.TaskID, agentproto.ReleaseTaskReport{LeaseToken: work.LeaseToken, Status: status, Progress: progress, Message: "fixture"})
		if err != nil {
			return err
		}
		if !result.Accepted {
			t.Fatal("valid report rejected")
		}
		return tx.Commit()
	}
	requireReport := func(w *agentproto.ReleaseWork, state string, percent int) {
		t.Helper()
		if err := report(agent, w, state, percent); err != nil {
			t.Fatal(err)
		}
	}
	expectConflict := func(err error) {
		t.Helper()
		var result *releaseError
		if !errors.As(err, &result) || result.Status != 409 {
			t.Fatalf("wanted conflict, got %v", err)
		}
	}

	first, fresh := create("one", "k-one")
	repeated, repeatedFresh := create("one", "k-one")
	if !fresh || repeatedFresh || first != repeated {
		t.Fatalf("inconsistent idempotent submission %s / %s", first, repeated)
	}
	a := claim()
	if a == nil || a.ReleaseID != first || claim() != nil {
		t.Fatal("node obtained unexpected work")
	}
	expectConflict(report(release.ReleaseAgentIdentity{ID: "r-n2", Project: "main"}, a, "succeeded", 100))
	requireReport(a, "running", 90)
	// A task queued behind running work on a node that keeps polling is only waiting for its
	// turn, so its expiry moves with the polls instead of failing 45 minutes after creation.
	waiting, _ := create("two", "k-two")
	exec(`UPDATE release_tasks SET expires_at=clock_timestamp()+interval '1 minute' WHERE release_id=$1`, waiting)
	if claim() != nil {
		t.Fatal("queued work handed out while the node is still running a release")
	}
	var extended bool
	if err := db.QueryRowContext(ctx, `SELECT expires_at>clock_timestamp()+interval '40 minutes' FROM release_tasks WHERE release_id=$1`, waiting).Scan(&extended); err != nil || !extended {
		t.Fatalf("queued task on a polling node kept its old expiry: %v %v", extended, err)
	}
	// D-19: a finished release on a host tracked in the delivery inventory is
	// recorded through the inventory's single entry point, once per report.
	exec(`INSERT INTO delivery_live_inventory(environment_id,service_name,target_key) VALUES('main','demo','node one')`)
	requireReport(a, "succeeded", 100)
	requireReport(a, "succeeded", 100)
	var recorded int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM delivery_live_inventory_events WHERE environment_id='main' AND target_key='node one' AND source_kind='release' AND run_id=$1`, first).Scan(&recorded); err != nil || recorded != 1 {
		t.Fatalf("release inventory event: %d %v", recorded, err)
	}
	view, err := s.ReleaseService().ReadReleaseDetail(ctx, "main", first)
	if err != nil || view.Status != "succeeded" || view.ArtifactName != "fixture artifact" || view.ArtifactVersion != "one" || view.NodeCount != 1 || view.Nodes[0].NodeName != "node one" {
		t.Fatalf("unexpected detail: %+v, %v", view, err)
	}

	second, _ := create("two", "k-two")
	b := claim()
	if b == nil || b.ReleaseID != second {
		t.Fatal("second release not available")
	}
	requireReport(b, "running", 90)
	exec(`UPDATE release_tasks SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1`, b.TaskID)
	if err := s.ReleaseService().SweepReleaseProject(ctx, "main"); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE release_tasks SET available_at=clock_timestamp()-interval '1 second' WHERE id=$1`, b.TaskID)
	if err := s.ReleaseService().CancelReleaseTransaction(ctx, "main", second, "initial-admin"); err != nil {
		t.Fatal(err)
	}
	recovered := claim()
	if recovered == nil || recovered.TaskID != b.TaskID || recovered.Attempt != b.Attempt+1 || !recovered.Cancel || !recovered.Reconcile {
		t.Fatalf("wrong recovered work: %+v", recovered)
	}
	expectConflict(report(agent, b, "succeeded", 100))
	requireReport(recovered, "succeeded", 100)

	back, fresh, err := s.ReleaseService().DeriveReleaseTransaction(ctx, "main", second, "initial-admin", "rollback", "k-back", release.ReleaseActionConfirmRequest{})
	if err != nil || !fresh {
		t.Fatalf("rollback failed: %s %v", back, err)
	}
	rb := claim()
	if rb == nil || rb.ReleaseID != back || rb.ArtifactID != "r-one" {
		t.Fatalf("rollback did not restore previous artifact: %+v", rb)
	}
	requireReport(rb, "failed", 90)
	retry, fresh, err := s.ReleaseService().DeriveReleaseTransaction(ctx, "main", back, "initial-admin", "retry", "k-retry", release.ReleaseActionConfirmRequest{})
	if err != nil || !fresh {
		t.Fatalf("retry failed: %s %v", retry, err)
	}
	rt := claim()
	if rt == nil || rt.ReleaseID != retry || rt.ArtifactID != "r-one" {
		t.Fatalf("retry did not preserve artifact: %+v", rt)
	}
	requireReport(rt, "succeeded", 100)
}

// TestReleaseRetrySkipsBlockedNodesPostgres covers retry target selection:
// a newer release that was cancelled before installing no longer blocks a retry,
// and a disabled node is skipped (and named in the
// release events) instead of failing the whole retry.
func TestReleaseRetrySkipsBlockedNodesPostgres(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_RELEASE_DSN")
	if dsn == "" {
		t.Skip("HIOPS_TEST_RELEASE_DSN not set")
	}
	db := freshIntegrationDB(t, dsn)
	ctx := context.Background()
	s, err := New(ctx, db, Options{AdminPassword: "release-fixture-password", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Envs.Close()
	envDB := mainEnvDB(t, s)
	run := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	envRun := func(query string, args ...any) {
		t.Helper()
		if _, err := envDB.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	run(`INSERT INTO node_agents(id,environment_id,name,address,token_hash) VALUES ('d-n1','main','node one','fixture',$1),('d-n2','main','node two','fixture',$2)`, releaseHash([]byte("d1")), releaseHash([]byte("d2")))
	envRun(`INSERT INTO config_files(id,file_name,current_version) VALUES ('d-cfg','settings',1)`)
	envRun(`INSERT INTO config_file_revisions(file_id,revision,version_id,contents,content_encoding) VALUES ('d-cfg',1,'d-config',convert_to('x=1','UTF8'),'utf8')`)
	for _, version := range []string{"one", "two"} {
		body := []byte("derive payload " + version)
		envRun(`INSERT INTO software_artifacts(id,environment_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,body) VALUES ($1,'main','release','fixture artifact',$2,'fixture',$3,octet_length($4::bytea),'inline',$4::bytea)`, "d-"+version, version, releaseHash(body), body)
	}
	n1 := release.ReleaseAgentIdentity{ID: "d-n1", Project: "main"}
	n2 := release.ReleaseAgentIdentity{ID: "d-n2", Project: "main"}
	create := func(version, key string, nodes ...string) string {
		t.Helper()
		input := releaseInput{Name: "fixture", Application: "demo", ArtifactID: "d-" + version, ConfigVersionID: "d-config", NodeIDs: nodes}
		id, _, err := s.ReleaseService().CreateReleaseTransaction(ctx, "main", "initial-admin", key, key, input)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	claim := func(agent release.ReleaseAgentIdentity) *agentproto.ReleaseWork {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := lockReleaseProject(ctx, tx, agent.Project); err != nil {
			t.Fatal(err)
		}
		w, err := s.ReleaseService().TakeReleaseTask(ctx, tx, agent, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		return w
	}
	fail := func(agent release.ReleaseAgentIdentity, w *agentproto.ReleaseWork) {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := lockReleaseProject(ctx, tx, agent.Project); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ReleaseService().UpdateReleaseReport(ctx, tx, agent, w.TaskID, agentproto.ReleaseTaskReport{LeaseToken: w.LeaseToken, Status: "failed", Progress: 10, Message: "fixture"}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}

	first := create("one", "d-first", n1.ID, n2.ID)
	for _, agent := range []release.ReleaseAgentIdentity{n1, n2} {
		w := claim(agent)
		if w == nil || w.ReleaseID != first {
			t.Fatalf("node %s did not get the first release: %+v", agent.ID, w)
		}
		fail(agent, w)
	}
	// A newer release of the same application, cancelled before any node installed it.
	newer := create("two", "d-newer", n2.ID)
	if err := s.ReleaseService().CancelReleaseTransaction(ctx, "main", newer, "initial-admin"); err != nil {
		t.Fatal(err)
	}
	// node one is taken out of service.
	run(`UPDATE node_agents SET disabled_at=now() WHERE id=$1`, n1.ID)

	retry, fresh, err := s.ReleaseService().DeriveReleaseTransaction(ctx, "main", first, "initial-admin", "retry", "d-retry", release.ReleaseActionConfirmRequest{})
	if err != nil || !fresh {
		t.Fatalf("retry should skip the disabled node and keep node two: %s %v", retry, err)
	}
	view, err := s.ReleaseService().ReadReleaseDetail(ctx, "main", retry)
	if err != nil || view.NodeCount != 1 || view.Nodes[0].NodeName != "node two" {
		t.Fatalf("retry targets wrong: %+v %v", view, err)
	}
	var skippedMessage string
	if err := db.QueryRowContext(ctx, `SELECT message FROM release_events WHERE release_id=$1 AND kind='release.targets_skipped'`, retry).Scan(&skippedMessage); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(skippedMessage, "node one（已停用）") {
		t.Fatalf("skipped node not named: %q", skippedMessage)
	}

	// The queued retry is now a newer release for node two, so a second retry has nothing left.
	_, _, err = s.ReleaseService().DeriveReleaseTransaction(ctx, "main", first, "initial-admin", "retry", "d-retry-2", release.ReleaseActionConfirmRequest{})
	var conflict *releaseError
	if !errors.As(err, &conflict) || conflict.Status != 409 || !strings.Contains(conflict.Message, "node two（节点已有更新的同应用发布）") {
		t.Fatalf("expected a conflict that names the blocked nodes, got %v", err)
	}
}

// TestReleaseTargetsNameRejectedNodesPostgres checks that a release naming nodes that cannot
// take part reports each node and why, instead of one generic rejection.
func TestReleaseTargetsNameRejectedNodesPostgres(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_RELEASE_DSN")
	if dsn == "" {
		t.Skip("HIOPS_TEST_RELEASE_DSN not set")
	}
	db := freshIntegrationDB(t, dsn)
	ctx := context.Background()
	s, err := New(ctx, db, Options{AdminPassword: "release-fixture-password", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Envs.Close()
	if _, err := db.ExecContext(ctx, `INSERT INTO node_agents(id,environment_id,name,address,token_hash) VALUES
 ('t-ok','main','good node','fixture',$1),('t-off','main','off node','fixture',$2)`,
		releaseHash([]byte("t1")), releaseHash([]byte("t3"))); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE node_agents SET disabled_at=clock_timestamp() WHERE id='t-off'`); err != nil {
		t.Fatal(err)
	}
	// A-03: maintenance is an advisory. A disabled node remains blocked.
	if _, err := db.ExecContext(ctx, `INSERT INTO node_agents(id,environment_id,name,address,token_hash) VALUES ('t-maint','main','maint node','fixture',$1)`, releaseHash([]byte("t4"))); err != nil {
		t.Fatal(err)
	}
	envDB := mainEnvDB(t, s)
	asset := testkit.SeedHost(t, envDB, "maint", "10.0.0.9")
	for _, statement := range []string{`UPDATE cmdb_hosts SET lifecycle='maintenance' WHERE id=$1`, `UPDATE node_agents SET host_asset_id=$1 WHERE id='t-maint'`} {
		if _, err := envDB.ExecContext(ctx, statement, asset); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	targets, err := release.ReadReleaseTargets(ctx, tx, "main", []string{"t-ok", "t-maint"})
	if err != nil || len(targets) != 2 || targets[0].Name != "good node" || targets[0].Maintenance || !targets[1].Maintenance {
		t.Fatalf("valid node rejected: %+v %v", targets, err)
	}
	_, err = release.ReadReleaseTargets(ctx, tx, "main", []string{"t-ok", "t-off", "t-missing", "t-maint"})
	var rejected *releaseError
	if !errors.As(err, &rejected) || rejected.Status != 422 || rejected.Code != httpx.ErrCodeValidationFailed {
		t.Fatalf("expected a 422 VALIDATION_FAILED rejection, got %v", err)
	}
	for _, want := range []string{"off node（已停用）", "t-missing（节点不存在）"} {
		if !strings.Contains(rejected.Message, want) {
			t.Errorf("rejection %q does not mention %q", rejected.Message, want)
		}
	}
	if strings.Contains(rejected.Message, "good node") || strings.Contains(rejected.Message, "maint node") {
		t.Errorf("rejection names a valid node: %q", rejected.Message)
	}
}

// Catalog uploads above 64 KiB are streamed to software.package_root instead of the
// database, served back from the file with range support, and listed with their
// package format; small files and rows stored before stay inline and keep working.
func TestReleaseArtifactsStoredAsFilesPostgres(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	s, h := projectionServer(t, Options{SoftwarePackageRoot: root})
	admin := loginProjectionUser(t, h, "admin")
	upload := func(name, filename string, content []byte, want int) map[string]any {
		t.Helper()
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		part, err := mw.CreateFormFile("file", filename)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write(content)
		_ = mw.WriteField("name", name)
		_ = mw.WriteField("version", "1.0.0")
		_ = mw.Close()
		req := httptest.NewRequest(http.MethodPost, testNativeAPI+"/environments/main/artifacts", &buf)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.AddCookie(admin)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("upload %s returned %d, want %d: %s", name, rec.Code, want, rec.Body.String())
		}
		out := map[string]any{}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	// A temporary file left by a stopped process is swept on the next upload.
	envDir := filepath.Join(root, "release-artifacts", releaseHash([]byte("main")))
	if err := os.MkdirAll(envDir, 0700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(envDir, ".incoming-stale")
	if err := os.WriteFile(stale, []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	large := append([]byte("\x7fELF"), bytes.Repeat([]byte("release-payload-"), 20<<10)...)
	small := []byte("#!/bin/sh\necho small\n")
	big := upload("big-app", "big.bin", large, http.StatusCreated)
	little := upload("small-app", "small.sh", small, http.StatusCreated)
	if big["packageFormat"] != "executable" || big["size"] != float64(len(large)) {
		t.Fatalf("large upload metadata: %v", big)
	}
	upload("big-app", "again.bin", large, http.StatusConflict)

	envDB := mainEnvDB(t, s)
	var kind, location string
	var hasBody bool
	if err := envDB.QueryRow(`SELECT storage_kind,storage_location,body IS NOT NULL FROM software_artifacts WHERE id=$1`, big["id"]).Scan(&kind, &location, &hasBody); err != nil {
		t.Fatal(err)
	}
	stored, err := os.ReadFile(location)
	if kind != "local" || hasBody || err != nil || !bytes.Equal(stored, large) || !strings.HasPrefix(location, filepath.Join(root, "release-artifacts")+string(os.PathSeparator)) {
		t.Fatalf("large artifact storage kind=%s location=%s body=%v err=%v", kind, location, hasBody, err)
	}
	files, _ := filepath.Glob(filepath.Join(filepath.Dir(location), "*"))
	hidden, _ := filepath.Glob(filepath.Join(filepath.Dir(location), ".incoming-*"))
	if len(files) != 1 || len(hidden) != 0 {
		t.Fatalf("release artifact directory holds %v and temporary files %v", files, hidden)
	}
	var inlineLocation string
	if err := envDB.QueryRow(`SELECT storage_kind,storage_location,body IS NOT NULL FROM software_artifacts WHERE id=$1`, little["id"]).Scan(&kind, &inlineLocation, &hasBody); err != nil || kind != "inline" || inlineLocation != "" || !hasBody {
		t.Fatalf("small artifact should stay inline: kind=%s body=%v err=%v", kind, hasBody, err)
	}

	download := func(id, rangeHeader string, wantStatus int) []byte {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, testNativeAPI+"/environments/main/artifacts/"+id+"/download", nil)
		if rangeHeader != "" {
			req.Header.Set("Range", rangeHeader)
		}
		req.AddCookie(admin)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != wantStatus {
			t.Fatalf("download %s returned %d, want %d: %s", id, rec.Code, wantStatus, rec.Body.String())
		}
		return rec.Body.Bytes()
	}
	if got := download(big["id"].(string), "", http.StatusOK); !bytes.Equal(got, large) {
		t.Fatalf("large download returned %d bytes, want %d", len(got), len(large))
	}
	if got := download(big["id"].(string), "bytes=0-3", http.StatusPartialContent); string(got) != "\x7fELF" {
		t.Fatalf("range download returned %q", got)
	}
	if got := download(little["id"].(string), "", http.StatusOK); !bytes.Equal(got, small) {
		t.Fatalf("inline download returned %q", got)
	}

	req := httptest.NewRequest(http.MethodGet, testNativeAPI+"/environments/main/artifacts", nil)
	req.AddCookie(admin)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var listed struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil || len(listed.Items) != 2 {
		t.Fatalf("artifact list: %v %s", err, rec.Body.String())
	}
	for _, item := range listed.Items {
		if item["id"] == big["id"] && (item["packageFormat"] != "executable" || item["size"] != float64(len(large))) {
			t.Fatalf("listed large artifact lost its metadata: %v", item)
		}
	}

	if err := os.Remove(location); err != nil {
		t.Fatal(err)
	}
	download(big["id"].(string), "", http.StatusConflict)
}

// TestReleaseOptionalNameConfigAndPickedNodesPostgres checks R-10 and R-11: a release
// may leave out its name (named after the application and version) and its config
// version (the config of the latest successful release is kept; a first release still
// has to choose one), and a retry can be limited to chosen nodes.
func TestReleaseOptionalNameConfigAndPickedNodesPostgres(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_RELEASE_DSN")
	if dsn == "" {
		t.Skip("HIOPS_TEST_RELEASE_DSN not set")
	}
	db := freshIntegrationDB(t, dsn)
	ctx := context.Background()
	s, err := New(ctx, db, Options{AdminPassword: "release-fixture-password", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Envs.Close()
	envDB := mainEnvDB(t, s)
	run := func(target *sql.DB, query string, args ...any) {
		t.Helper()
		if _, err := target.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	run(db, `INSERT INTO node_agents(id,environment_id,name,address,token_hash) VALUES ('o-n1','main','node one','fixture',$1),('o-n2','main','node two','fixture',$2)`, releaseHash([]byte("o1")), releaseHash([]byte("o2")))
	run(envDB, `INSERT INTO config_files(id,file_name,current_version) VALUES ('o-cfg','settings',1)`)
	run(envDB, `INSERT INTO config_file_revisions(file_id,revision,version_id,contents,content_encoding) VALUES ('o-cfg',1,'o-config',convert_to('x=1','UTF8'),'utf8')`)
	for _, version := range []string{"one", "two"} {
		body := []byte("optional payload " + version)
		run(envDB, `INSERT INTO software_artifacts(id,environment_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,body) VALUES ($1,'main','release','fixture artifact',$2,'fixture',$3,octet_length($4::bytea),'inline',$4::bytea)`, "o-"+version, version, releaseHash(body), body)
	}
	n1 := release.ReleaseAgentIdentity{ID: "o-n1", Project: "main"}
	n2 := release.ReleaseAgentIdentity{ID: "o-n2", Project: "main"}
	create := func(version, config, key string, nodes ...string) (string, error) {
		input := releaseInput{Application: "demo", ArtifactID: "o-" + version, ConfigVersionID: config, NodeIDs: nodes}
		if err := release.NormalizeReleaseInput(&input); err != nil {
			return "", err
		}
		id, _, err := s.ReleaseService().CreateReleaseTransaction(ctx, "main", "initial-admin", key, key, input)
		return id, err
	}
	claim := func(agent release.ReleaseAgentIdentity) *agentproto.ReleaseWork {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := lockReleaseProject(ctx, tx, agent.Project); err != nil {
			t.Fatal(err)
		}
		w, err := s.ReleaseService().TakeReleaseTask(ctx, tx, agent, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		return w
	}
	finish := func(agent release.ReleaseAgentIdentity, w *agentproto.ReleaseWork, status string) {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := lockReleaseProject(ctx, tx, agent.Project); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ReleaseService().UpdateReleaseReport(ctx, tx, agent, w.TaskID, agentproto.ReleaseTaskReport{LeaseToken: w.LeaseToken, Status: status, Progress: 100, Message: "fixture"}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}

	// A first release with no config version to inherit still asks for one.
	_, err = create("one", "", "o-none", n1.ID)
	var rejected *releaseError
	if !errors.As(err, &rejected) || rejected.Status != 422 || !strings.Contains(rejected.Message, "首次发布请选择配置版本") {
		t.Fatalf("first release without config should name the missing config, got %v", err)
	}

	// No name: the release is named after the application and version.
	first, err := create("one", "o-config", "o-first", n1.ID, n2.ID)
	if err != nil {
		t.Fatal(err)
	}
	view, err := s.ReleaseService().ReadReleaseDetail(ctx, "main", first)
	if err != nil || view.Name != "demo one" {
		t.Fatalf("unnamed release got name %q: %v", view.Name, err)
	}
	for _, agent := range []release.ReleaseAgentIdentity{n1, n2} {
		w := claim(agent)
		if w == nil || w.ReleaseID != first {
			t.Fatalf("node %s did not get the first release: %+v", agent.ID, w)
		}
		finish(agent, w, "failed")
	}

	// R-11: a node outside the release is rejected; a picked node limits the retry.
	_, _, err = s.ReleaseService().DeriveReleaseTransaction(ctx, "main", first, "initial-admin", "retry", "o-retry-bad", release.ReleaseActionConfirmRequest{NodeIDs: []string{"o-missing"}})
	if !errors.As(err, &rejected) || rejected.Status != 422 {
		t.Fatalf("retry with a node outside the release should be rejected, got %v", err)
	}
	retry, fresh, err := s.ReleaseService().DeriveReleaseTransaction(ctx, "main", first, "initial-admin", "retry", "o-retry", release.ReleaseActionConfirmRequest{NodeIDs: []string{n2.ID}})
	if err != nil || !fresh {
		t.Fatalf("retry of node two failed: %s %v", retry, err)
	}
	view, err = s.ReleaseService().ReadReleaseDetail(ctx, "main", retry)
	if err != nil || view.NodeCount != 1 || view.Nodes[0].NodeName != "node two" {
		t.Fatalf("retry should only take node two: %+v %v", view, err)
	}
	w := claim(n2)
	if w == nil || w.ReleaseID != retry {
		t.Fatalf("node two did not get the retry: %+v", w)
	}
	finish(n2, w, "succeeded")

	// No config version: the config of the latest successful release is kept.
	next, err := create("two", "", "o-next", n2.ID)
	if err != nil {
		t.Fatalf("release without config after a success should keep the last config: %v", err)
	}
	var config, digest string
	if err := db.QueryRowContext(ctx, `SELECT config_version_id,config_sha256 FROM release_records WHERE id=$1`, next).Scan(&config, &digest); err != nil {
		t.Fatal(err)
	}
	if config != "o-config" || digest != releaseHash([]byte("x=1")) {
		t.Fatalf("inherited config %q or digest is wrong", config)
	}

	// 两批互不重叠的节点允许并行。先发起的批次最后成功，下一批应沿用该次成功时的配置。
	run(envDB, `INSERT INTO config_file_revisions(file_id,revision,version_id,contents,content_encoding)
 VALUES ('o-cfg',2,'o-config-2',convert_to('x=2','UTF8'),'utf8'); UPDATE config_files SET current_version=2 WHERE id='o-cfg'`)
	slow := claim(n2)
	if slow == nil || slow.ReleaseID != next {
		t.Fatal("missing first batch")
	}
	later, err := create("two", "o-config-2", "o-later", n1.ID)
	if err != nil {
		t.Fatal(err)
	}
	fast := claim(n1)
	if fast == nil || fast.ReleaseID != later || fast.Config != "x=2" {
		t.Fatal("missing concurrent batch")
	}
	finish(n1, fast, "succeeded")
	finish(n2, slow, "succeeded")
	after, err := create("two", "", "o-after", n1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if work := claim(n1); work == nil || work.ReleaseID != after || work.Config != "x=1" || work.ConfigSHA256 != releaseHash([]byte("x=1")) {
		t.Fatal("inherited configuration did not come from the most recently completed successful batch")
	}
}
