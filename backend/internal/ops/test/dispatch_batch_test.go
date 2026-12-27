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

// Both ordinary jobs and deployment jobs use the same tables. Parallel targets
// share one task. Serial targets must have an unbroken predecessor chain.
func TestBasicDispatchBatchPostgres(t *testing.T) {
	db := testkit.AddEnvironment(t, testkit.Platform(t), "env")
	if _, err := db.Exec(`
 INSERT INTO node_agents(id,environment_id,name,address,token_hash)
 SELECT 'node-'||i,'env','host-'||i,'addr-'||i,'hash-'||i FROM generate_series(1,32) i;
 INSERT INTO ops_jobs(job_oid,appid,status,timeout,apply_type) VALUES('job','app','running',180,0), ('script','app','running',180,0);
 INSERT INTO ops_basic_jobs(job,kind,parameters,requester,fingerprint,deadline)
 SELECT job_oid,CASE job_oid WHEN 'job' THEN 'sendfile' ELSE 'runscript' END,'{}','actor','test',now()+interval '3 min' FROM ops_jobs;`); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	t.Run("invalid whole batch leaves no tasks", func(t *testing.T) {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		for _, servers := range [][]ops.BasicServer{nil, {{HostName: "host-1"}, {HostName: "unknown"}}} {
			in := ops.BasicJobInput{Servers: servers, Timeout: 180, Type: "sendfile"}
			if _, err := (&ops.Service{}).DispatchBasicJobTx(ctx, tx, "env", "app", "actor", "job", "sendfile", in, agentproto.OperationWork{}); err == nil {
				t.Fatal("incomplete batch accepted")
			}
		}
		var count int
		if err := tx.QueryRow("SELECT count(*) FROM ops_tasks").Scan(&count); err != nil || count != 0 {
			t.Fatalf("validation left %d staged tasks: %v", count, err)
		}
	})
	t.Run("script sync bound to environment and current name", func(t *testing.T) {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		_, err = tx.Exec(`INSERT INTO ops_scripts(id,appid,script_name,script_status,approved_at,sha256,content,param_rules) VALUES('example','app','example','approved',now(),encode(sha256('example'::bytea),'hex'),'example','{}');
INSERT INTO ops_node_script_sync(node_id,environment_id,node_name,synced_digests) SELECT n.id,CASE WHEN n.id='node-2' THEN 'other' ELSE n.environment_id END,
 CASE WHEN n.id='node-3' THEN 'renamed' ELSE n.name END,jsonb_build_array(s.sha256) FROM node_agents n CROSS JOIN ops_scripts s;`)
		if err != nil {
			t.Fatal(err)
		}
		in := ops.BasicJobInput{Type: "runscript", Timeout: 180, Servers: []ops.BasicServer{{HostName: "host-3"}, {HostName: "host-1"}, {HostName: "host-2"}}}
		dispatch := func() error {
			_, e := (&ops.Service{}).DispatchBasicJobTx(ctx, tx, "env", "app", "actor", "script", "runscript", in, agentproto.OperationWork{ScriptDigest: agentproto.ScriptContentDigest("example")})
			return e
		}
		var rejected *httpx.ReleaseError
		if err := dispatch(); !errors.As(err, &rejected) || rejected.Status != 422 || !strings.Contains(rejected.Message, "[host-3, host-2]") {
			t.Fatalf("expected mismatched sync records in request order, got %v", err)
		}
		if _, err = tx.Exec(`UPDATE ops_node_script_sync s SET environment_id=n.environment_id,node_name=n.name FROM node_agents n WHERE n.id=s.node_id`); err != nil {
			t.Fatal(err)
		}
		if err := dispatch(); err != nil {
			t.Fatal(err)
		}
	})
	for _, viaDeployment := range []bool{false, true} {
		for _, mode := range []int{0, 1} {
			t.Run(fmt.Sprintf("deployment=%t/mode=%d", viaDeployment, mode), func(t *testing.T) {
				tx, err := db.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback()
				in := ops.BasicJobInput{Mode: &mode, Timeout: 180, Type: "sendfile"}
				for i := 32; i > 0; i-- {
					in.Servers = append(in.Servers, ops.BasicServer{HostName: fmt.Sprintf("host-%d", i)})
				}
				var receipts []exec.Receipt
				if viaDeployment {
					err = ops.InsertBasicTargets(ctx, tx, "env", "job", in)
				} else {
					receipts, err = (&ops.Service{}).DispatchBasicJobTx(ctx, tx, "env", "app", "actor", "job", "sendfile", in, agentproto.OperationWork{})
				}
				if err != nil {
					t.Fatal(err)
				}
				if !viaDeployment && len(receipts) != len(in.Servers) {
					t.Fatalf("wrong receipt count: %d", len(receipts))
				}
				var tasks, linked int
				err = tx.QueryRow(`WITH chain AS (SELECT *,lag(id) OVER (ORDER BY order_by_task) AS prior FROM ops_tasks WHERE job_oid='job')
 SELECT count(*),count(*) FILTER(WHERE parent_oid IS NOT DISTINCT FROM prior AND timeout_second=180 AND
 CASE task_type WHEN 'start' THEN order_by_task=0 AND status='success' WHEN 'end' THEN status='new' AND order_by_task=(SELECT max(order_by_task) FROM chain) ELSE task_type='sendfile' AND status='new' END)
 FROM chain`).Scan(&tasks, &linked)
				wantTasks := 3
				if mode == 1 {
					wantTasks = 2 + len(in.Servers)
				}
				if err != nil || tasks != wantTasks || linked != wantTasks {
					t.Fatalf("task chain %d/%d, want %d: %v", linked, tasks, wantTasks, err)
				}
				rows, err := tx.Query(`SELECT t.id,t.node_id,t.node_name,t.address,t.ordinal FROM ops_task_hosts h
 JOIN ops_tasks k ON k.id=h.task_oid AND k.task_type='sendfile'
 JOIN ops_basic_targets t ON t.task=k.id AND t.node_name=h.host_name AND t.ordinal=k.order_by_task
 JOIN node_agents n ON n.id=t.node_id AND n.token_hash=t.credential_hash AND n.address=t.address
 WHERE t.status='queued' ORDER BY h.id`)
				if err != nil {
					t.Fatal(err)
				}
				defer rows.Close()
				i, previous := 0, 0
				for rows.Next() {
					var id, node, host, address string
					var ordinal int
					if err := rows.Scan(&id, &node, &host, &address, &ordinal); err != nil {
						t.Fatal(err)
					}
					if i >= len(in.Servers) || host != in.Servers[i].HostName || node != fmt.Sprintf("node-%d", 32-i) || ordinal <= 0 || mode == 0 && ordinal != 1 || mode == 1 && ordinal <= previous {
						t.Fatalf("wrong target %d: %s %s ordinal=%d", i, node, host, ordinal)
					}
					if !viaDeployment && (receipts[i].TargetID != id || receipts[i].HostID != node || receipts[i].Address != address || receipts[i].HostName != host) {
						t.Fatalf("receipt %d does not identify its queued target", i)
					}
					previous = ordinal
					i++
				}
				if rows.Err() != nil || i != len(in.Servers) {
					t.Fatalf("claimable targets: %d want %d: %v", i, len(in.Servers), rows.Err())
				}
			})
		}
	}
}
