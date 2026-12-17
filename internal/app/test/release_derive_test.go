package app_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"hiops/internal/release"

	_ "github.com/lib/pq"
)

// TestReleaseRetrySkipsBlockedNodesPostgres covers retry target selection:
// a newer release that was cancelled before installing no longer blocks a retry,
// and a node that moved to another environment is skipped (and named in the
// release events) instead of failing the whole retry.
func TestReleaseRetrySkipsBlockedNodesPostgres(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_RELEASE_DSN")
	if dsn == "" {
		t.Skip("HIOPS_TEST_RELEASE_DSN not set")
	}
	db := freshIntegrationDB(t, dsn)
	ctx := context.Background()
	s, err := New(ctx, db, Options{AdminPassword: "release-fixture-password", EnvironmentDSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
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
	run(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash) VALUES ('d-n1','main','node one','staging','fixture',$1),('d-n2','main','node two','staging','fixture',$2)`, releaseHash([]byte("d1")), releaseHash([]byte("d2")))
	envRun(`INSERT INTO config_files(id,appid,project_id,group_name,environment,file_name,file_kind,current_version) VALUES ('d-cfg','main','main','staging','staging','settings','release',1)`)
	envRun(`INSERT INTO config_file_revisions(file_id,revision,version_id,contents,content_encoding) VALUES ('d-cfg',1,'d-config',convert_to('x=1','UTF8'),'utf8')`)
	for _, version := range []string{"one", "two"} {
		body := []byte("derive payload " + version)
		envRun(`INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,storage_location,source,body) VALUES ($1,'main','main','release','fixture artifact',$2,'fixture',$3,octet_length($4::bytea),'inline','inline://'||$1,'Release',$4::bytea)`, "d-"+version, version, releaseHash(body), body)
	}
	n1 := releaseAgentIdentity{ID: "d-n1", Project: "main", Environment: "staging"}
	n2 := releaseAgentIdentity{ID: "d-n2", Project: "main", Environment: "staging"}
	create := func(version, key string, nodes ...string) string {
		t.Helper()
		input := releaseInput{Name: "fixture", Application: "demo", Environment: "staging", ArtifactID: "d-" + version, ConfigVersionID: "d-config", NodeIDs: nodes}
		id, _, err := s.ReleaseService().CreateReleaseTransaction(ctx, "main", "initial-admin", key, key, input)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	claim := func(agent releaseAgentIdentity) *releaseWork {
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
	fail := func(agent releaseAgentIdentity, w *releaseWork) {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := lockReleaseProject(ctx, tx, agent.Project); err != nil {
			t.Fatal(err)
		}
		if _, err := updateReleaseReport(ctx, tx, agent, w.TaskID, releaseTaskReport{LeaseToken: w.LeaseToken, Status: "failed", Progress: 10, Message: "fixture"}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}

	first := create("one", "d-first", n1.ID, n2.ID)
	for _, agent := range []releaseAgentIdentity{n1, n2} {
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
	// node one moves to another environment.
	run(`UPDATE node_agents SET environment='development' WHERE id=$1`, n1.ID)

	retry, fresh, err := s.ReleaseService().DeriveReleaseTransaction(ctx, "main", first, "initial-admin", "retry", "d-retry")
	if err != nil || !fresh {
		t.Fatalf("retry should skip the moved node and keep node two: %s %v", retry, err)
	}
	view, err := s.ReleaseService().ReadReleaseDetail(ctx, "main", retry)
	if err != nil || view.NodeCount != 1 || view.Nodes[0].NodeName != "node two" {
		t.Fatalf("retry targets wrong: %+v %v", view, err)
	}
	var skippedMessage string
	if err := db.QueryRowContext(ctx, `SELECT message FROM release_events WHERE release_id=$1 AND kind='release.targets_skipped'`, retry).Scan(&skippedMessage); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(skippedMessage, "node one（节点环境已改变）") {
		t.Fatalf("skipped node not named: %q", skippedMessage)
	}

	// The queued retry is now a newer release for node two, so a second retry has nothing left.
	_, _, err = s.ReleaseService().DeriveReleaseTransaction(ctx, "main", first, "initial-admin", "retry", "d-retry-2")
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
	s, err := New(ctx, db, Options{AdminPassword: "release-fixture-password", EnvironmentDSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := db.ExecContext(ctx, `INSERT INTO node_agents(id,project_id,name,environment,address,token_hash) VALUES
 ('t-ok','main','good node','staging','fixture',$1),('t-dev','main','dev node','development','fixture',$2),('t-off','main','off node','staging','fixture',$3)`,
		releaseHash([]byte("t1")), releaseHash([]byte("t2")), releaseHash([]byte("t3"))); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE node_agents SET disabled_at=clock_timestamp() WHERE id='t-off'`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	targets, err := release.ReadReleaseTargets(ctx, tx, "main", "staging", []string{"t-ok"})
	if err != nil || len(targets) != 1 || targets[0].Name != "good node" {
		t.Fatalf("valid node rejected: %+v %v", targets, err)
	}
	_, err = release.ReadReleaseTargets(ctx, tx, "main", "staging", []string{"t-ok", "t-dev", "t-off", "t-missing"})
	var rejected *releaseError
	if !errors.As(err, &rejected) || rejected.Status != 400 {
		t.Fatalf("expected a 400 rejection, got %v", err)
	}
	for _, want := range []string{"dev node（属于 development 环境）", "off node（已停用）", "t-missing（节点不存在）"} {
		if !strings.Contains(rejected.Message, want) {
			t.Errorf("rejection %q does not mention %q", rejected.Message, want)
		}
	}
	if strings.Contains(rejected.Message, "good node") {
		t.Errorf("rejection names a valid node: %q", rejected.Message)
	}
}
