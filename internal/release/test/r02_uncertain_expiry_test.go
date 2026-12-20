package release_test

import (
	"crypto/rand"
	"os"
	"testing"

	"hiops/internal/app"
	"hiops/internal/testkit"
)

// TestUncertainQueuedTaskExpiresWhenNodeGonePostgres checks R-02: a queued task whose
// result is uncertain keeps waiting while its node still polls, but fails once its expiry
// passed and the node has stopped polling, so the release (and its cancel) can finish.
func TestUncertainQueuedTaskExpiresWhenNodeGonePostgres(t *testing.T) {
	dsn := os.Getenv(testkit.DatabaseEnv)
	if dsn == "" {
		t.Skip("requires isolated Postgres")
	}
	db := testkit.FreshDB(t, dsn)
	srv, err := app.New(t.Context(), db, app.Options{EnvironmentDSN: dsn, AdminPassword: rand.Text() + "-Aa2"})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	if _, err = db.Exec(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash,last_seen) VALUES
 ('gone','main','gone','staging','192.0.2.1','t-gone',now()-interval '2 hours'),
 ('never','main','never','staging','192.0.2.2','t-never',NULL),
 ('polling','main','polling','staging','192.0.2.3','t-polling',now());
 INSERT INTO release_records(id,project_id,name,application,environment,artifact_id,artifact_name,artifact_version,
 artifact_filename,artifact_sha256,artifact_size,config_version_id,config_content,config_sha256,status,operation,package_format,requested_by,cancel_requested)
 VALUES ('rel','main','rel','app','staging','pkg-1','pkg','1','file',repeat('a',64),1,'cfg','',repeat('b',64),'running','deploy','generic-tar','initial-admin',true);
 INSERT INTO release_tasks(id,release_id,node_id,node_name,status,result_uncertain,attempt,expires_at) VALUES
 ('t-gone','rel','gone','gone','queued',true,1,now()-interval '1 minute'),
 ('t-never','rel','never','never','queued',true,1,now()-interval '1 minute'),
 ('t-polling','rel','polling','polling','queued',true,1,now()-interval '1 minute')`); err != nil {
		t.Fatal(err)
	}
	if err := srv.ReleaseService().SweepReleaseProject(t.Context(), "main"); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"t-gone": "failed", "t-never": "failed", "t-polling": "queued"}
	for id, status := range want {
		var got, msg string
		if err := db.QueryRow(`SELECT status,message FROM release_tasks WHERE id=$1`, id).Scan(&got, &msg); err != nil {
			t.Fatal(err)
		}
		if got != status {
			t.Fatalf("%s status %q (%s), want %q", id, got, msg, status)
		}
		if status == "failed" && msg != "节点回报超时，安装结果尚待核对" {
			t.Fatalf("%s message %q", id, msg)
		}
	}
	// Once the last node also stops polling, the release finishes instead of staying running.
	if _, err := db.Exec(`UPDATE node_agents SET last_seen=now()-interval '2 hours' WHERE id='polling'`); err != nil {
		t.Fatal(err)
	}
	if err := srv.ReleaseService().SweepReleaseProject(t.Context(), "main"); err != nil {
		t.Fatal(err)
	}
	var release string
	if err := db.QueryRow(`SELECT status FROM release_records WHERE id='rel'`).Scan(&release); err != nil {
		t.Fatal(err)
	}
	if release == "running" || release == "queued" {
		t.Fatalf("release still %s after every node stopped polling", release)
	}
}
