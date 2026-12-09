package app

import (
	"context"
	"errors"
	"os"
	"testing"

	_ "github.com/lib/pq"
	"hiops/internal/store"
)

// Each run uses an isolated schema in the test database.
func TestReleaseTransactionsPostgres(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_RELEASE_DSN")
	if dsn == "" {
		t.Skip("HIOPS_TEST_RELEASE_DSN not set")
	}
	db := freshIntegrationDB(t, dsn)
	ctx := context.Background()
	s, err := New(ctx, db, Options{AdminPassword: "release-fixture-password"})
	if err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO nodes(id,project_id,name,environment,address,token_hash) VALUES ('r-n1','main','node one','staging','fixture',$1),('r-n2','main','node two','staging','fixture',$2)`, releaseHash([]byte("n1")), releaseHash([]byte("n2")))
	exec(`INSERT INTO `+store.LegacyTablePrefix+`config_file(id,appid,project_id,group_name,environment,file_name,file_kind,current_version) VALUES ('r-cfg','main','main','staging','staging','settings','release',1)`)
	exec(`INSERT INTO `+store.LegacyTablePrefix+`config_revision(file_id,revision,version_id,contents,content_encoding) VALUES ('r-cfg',1,'r-config',convert_to('x=1','UTF8'),'utf8')`)
	for _, version := range []string{"one", "two"} {
		body := []byte("test payload " + version)
		exec(`INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,storage_location,source,body) VALUES ($1,'main','main','release','fixture artifact',$2,'fixture',$3,octet_length($4::bytea),'inline','inline://'||$1,'Release',$4::bytea)`, "r-"+version, version, releaseHash(body), body)
	}
	agent := releaseAgentIdentity{ID: "r-n1", Project: "main", Environment: "staging"}
	create := func(version, key string) (string, bool) {
		t.Helper()
		input := releaseInput{Name: "fixture", Application: "demo", Environment: "staging", ArtifactID: "r-" + version, ConfigVersionID: "r-config", NodeIDs: []string{agent.ID}}
		id, fresh, err := s.createReleaseTransaction(ctx, agent.Project, "initial-admin", key, version, input)
		if err != nil {
			t.Fatal(err)
		}
		return id, fresh
	}
	claim := func() *releaseWork {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := lockReleaseProject(ctx, tx, agent.Project); err != nil {
			t.Fatal(err)
		}
		w, err := s.releaseService().TakeReleaseTask(ctx, tx, agent, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		return w
	}
	report := func(identity releaseAgentIdentity, work *releaseWork, status string, progress int) error {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := lockReleaseProject(ctx, tx, identity.Project); err != nil {
			t.Fatal(err)
		}
		result, err := updateReleaseReport(ctx, tx, identity, work.TaskID, releaseTaskReport{LeaseToken: work.LeaseToken, Status: status, Progress: progress, Message: "fixture"})
		if err != nil {
			return err
		}
		if !result.Accepted {
			t.Fatal("valid report rejected")
		}
		return tx.Commit()
	}
	requireReport := func(w *releaseWork, state string, percent int) {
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
	expectConflict(report(releaseAgentIdentity{ID: "r-n2", Project: "main", Environment: "staging"}, a, "succeeded", 100))
	requireReport(a, "running", 90)
	requireReport(a, "succeeded", 100)
	requireReport(a, "succeeded", 100)
	view, err := s.readReleaseDetail(ctx, "main", first)
	if err != nil || view.Status != "succeeded" || view.ArtifactName != "fixture artifact" || view.ArtifactVersion != "one" || view.NodeCount != 1 || view.Nodes[0].NodeName != "node one" {
		t.Fatalf("unexpected detail: %+v, %v", view, err)
	}

	second, _ := create("two", "k-two")
	b := claim()
	if b == nil || b.ReleaseID != second {
		t.Fatal("second release not available")
	}
	requireReport(b, "running", 90)
	exec(`UPDATE relay_release_tasks SET lease_until=clock_timestamp()-interval '1 second' WHERE id=$1`, b.TaskID)
	if err := s.sweepReleaseProject(ctx, "main"); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE relay_release_tasks SET available_at=clock_timestamp()-interval '1 second' WHERE id=$1`, b.TaskID)
	if err := s.cancelReleaseTransaction(ctx, "main", second, "initial-admin"); err != nil {
		t.Fatal(err)
	}
	recovered := claim()
	if recovered == nil || recovered.TaskID != b.TaskID || recovered.Attempt != b.Attempt+1 || !recovered.Cancel || !recovered.Reconcile {
		t.Fatalf("wrong recovered work: %+v", recovered)
	}
	expectConflict(report(agent, b, "succeeded", 100))
	requireReport(recovered, "succeeded", 100)

	back, fresh, err := s.deriveReleaseTransaction(ctx, "main", second, "initial-admin", "rollback", "k-back")
	if err != nil || !fresh {
		t.Fatalf("rollback failed: %s %v", back, err)
	}
	rb := claim()
	if rb == nil || rb.ReleaseID != back || rb.ArtifactID != "r-one" {
		t.Fatalf("rollback did not restore previous artifact: %+v", rb)
	}
	requireReport(rb, "failed", 90)
	retry, fresh, err := s.deriveReleaseTransaction(ctx, "main", back, "initial-admin", "retry", "k-retry")
	if err != nil || !fresh {
		t.Fatalf("retry failed: %s %v", retry, err)
	}
	rt := claim()
	if rt == nil || rt.ReleaseID != retry || rt.ArtifactID != "r-one" {
		t.Fatalf("retry did not preserve artifact: %+v", rt)
	}
	requireReport(rt, "succeeded", 100)
}
