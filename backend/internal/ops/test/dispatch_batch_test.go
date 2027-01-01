package ops_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/exec"
	"hiops/internal/httpx"
	"hiops/internal/ops"
	"hiops/internal/testkit"
)

func TestBasicDispatchBatchPostgres(t *testing.T) {
	db := testkit.Platform(t)
	testkit.AddEnvironment(t, db, "env")
	testkit.AddEnvironment(t, db, "other")
	statusSQL(t, db, `INSERT INTO ops_scripts(environment_id,id,script_name,type,script_status,approved_at,sha256,file_id) VALUES('env','example','example','shell','approved',now(),encode(sha256('example'::bytea),'hex'),$1);`, testkit.ScriptFile(t, db, "env", "example"))
	if _, err := db.Exec(`
 INSERT INTO node_agents(id,environment_id,name,address,token_hash)
 SELECT 'node-'||i,'env','host-'||i,'addr-'||i,'hash-'||i FROM generate_series(1,32) i;
INSERT INTO ops_jobs(environment_id,id,name,kind,parameters,requester,fingerprint,deadline)
VALUES('env','job','test','runscript','{}','actor','test',now()+interval '3 min');
INSERT INTO ops_node_script_sync(node_id,environment_id,node_name,synced_revision,synced_digests)
SELECT n.id,n.environment_id,n.name,1,jsonb_build_array(s.sha256) FROM node_agents n CROSS JOIN ops_scripts s;`); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	work := agentproto.OperationWork{ScriptBinding: agentproto.BindScript("example", 1, "shell", agentproto.ScriptContentDigest("example"))}
	t.Run("invalid batch leaves no targets", func(t *testing.T) {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		for _, servers := range [][]exec.Target{nil, {{HostName: "host-1"}, {HostName: "unknown"}}} {
			if _, err := ops.DispatchScriptTargets(ctx, tx, "env", "job", "example", servers, work); err == nil {
				t.Fatal("incomplete batch accepted")
			}
		}
		if _, err := ops.DispatchScriptTargets(ctx, tx, "env", "job", "example", []exec.Target{{HostName: "host-1"}}, agentproto.OperationWork{}); err == nil {
			t.Fatal("missing script digest accepted")
		}
		var count int
		if err := tx.QueryRow("SELECT count(*) FROM ops_job_targets").Scan(&count); err != nil || count != 0 {
			t.Fatalf("validation left %d staged targets: %v", count, err)
		}
	})
	t.Run("script sync bound to environment and current name", func(t *testing.T) {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		_, err = tx.Exec(`UPDATE ops_node_script_sync SET environment_id='other' WHERE node_id='node-2';
UPDATE ops_node_script_sync SET node_name='renamed' WHERE node_id='node-3'`)
		if err != nil {
			t.Fatal(err)
		}
		targets := []exec.Target{{HostName: "host-3"}, {HostName: "host-1"}, {HostName: "host-2"}}
		dispatch := func() error {
			_, e := ops.DispatchScriptTargets(ctx, tx, "env", "job", "example", targets, work)
			return e
		}
		var rejected *httpx.ReleaseError
		if err := dispatch(); !errors.As(err, &rejected) || rejected.Status != 422 || !strings.Contains(rejected.Message, "[host-3, host-2]") {
			t.Fatalf("expected mismatched sync records in request order, got %v", err)
		}
		if _, err = tx.Exec(`UPDATE ops_node_script_sync s SET environment_id=n.environment_id,node_name=n.name FROM node_agents n WHERE n.id=s.node_id`); err != nil {
			t.Fatal(err)
		}
		if _, err = tx.Exec(`INSERT INTO ops_scripts(environment_id,id,script_name,type,script_status,sha256,file_id) SELECT 'env', 'other','same-content',type,'revoked',sha256,file_id FROM ops_scripts WHERE id='example'`); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"missing", "other"} {
			if _, err := ops.DispatchScriptTargets(ctx, tx, "env", "job", id, targets, work); err == nil {
				t.Fatalf("accepted unregistered %s by content", id)
			}
		}
		if _, err := ops.DispatchScriptTargets(ctx, tx, "env", "job", "example", targets, agentproto.OperationWork{ScriptBinding: agentproto.BindScript("example", 1, "shell", agentproto.ScriptContentDigest("different"))}); err == nil {
			t.Fatal("accepted stale digest")
		}
		if err := dispatch(); err != nil {
			t.Fatal(err)
		}
	})
	var targets []exec.Target
	for i := 32; i > 0; i-- {
		targets = append(targets, exec.Target{HostName: fmt.Sprintf("host-%d", i)})
	}
	t.Run("one claim per node in request order", func(t *testing.T) {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		receipts, err := ops.DispatchScriptTargets(ctx, tx, "env", "job", "example", targets, work)
		if err != nil || len(receipts) != len(targets) {
			t.Fatalf("receipts %d: %v", len(receipts), err)
		}
		rows, err := tx.Query(`SELECT t.id,t.node_id,t.node_name,t.address FROM ops_job_targets t
 JOIN node_agents n ON n.id=t.node_id AND n.name=t.node_name AND n.token_hash=t.credential_hash AND n.address=t.address
 WHERE t.job='job' AND t.status='queued' ORDER BY split_part(t.node_id,'-',2)::int DESC`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		i := 0
		for rows.Next() {
			var id, node, host, address string
			if err := rows.Scan(&id, &node, &host, &address); err != nil {
				t.Fatal(err)
			}
			if i >= len(targets) || host != targets[i].HostName || node != fmt.Sprintf("node-%d", 32-i) {
				t.Fatalf("unexpected target %d: %s %s", i, node, host)
			}
			r := receipts[i]
			if r.Status != "queued" || r.JobID != "job" || r.TargetID != id || r.HostID != node || r.Address != address || r.HostName != host {
				t.Fatalf("receipt %d does not identify its queued target", i)
			}
			i++
		}
		if rows.Err() != nil || i != len(targets) {
			t.Fatalf("claimable targets: %d want %d: %v", i, len(targets), rows.Err())
		}
	})
	t.Run("partial insert returns no receipts", func(t *testing.T) {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if _, err = tx.Exec(`CREATE FUNCTION pg_temp.skip_target() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RETURN NULL; END$$;
 CREATE TRIGGER skip_target BEFORE INSERT ON ops_job_targets FOR EACH ROW WHEN(NEW.node_id='node-2') EXECUTE FUNCTION pg_temp.skip_target()`); err != nil {
			t.Fatal(err)
		}
		if got, err := ops.DispatchScriptTargets(ctx, tx, "env", "job", "example", targets, work); err == nil || len(got) != 0 {
			t.Fatalf("partial insert: %v %v", got, err)
		}
		var staged int
		if err := tx.QueryRow("SELECT count(*) FROM ops_job_targets WHERE job='job'").Scan(&staged); err != nil || staged != len(targets)-1 {
			t.Fatalf("expected the trigger to skip exactly one target: %d, %v", staged, err)
		}
	})
}
