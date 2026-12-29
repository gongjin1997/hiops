package app_test

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/cmdb/host"
	"hiops/internal/exec"
	"hiops/internal/node/enroll"
	"hiops/internal/ops"
)

const workNode = "/api/v1/environments/main/nodes/work-node"
const workHosts = "/api/v1/environments/main/hosts"

func nodeWorkFixture(t *testing.T) (*Server, http.Handler, *http.Cookie, string) {
	t.Helper()
	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	var asset host.HostAssetView
	identityRequest(t, h, "POST", workHosts, map[string]string{"hostName": "work-host", "address": "192.0.2.63", "lifecycleStatus": "active"}, admin, 201, &asset)
	if _, err := s.DB.Exec(`INSERT INTO node_agents(id,environment_id,name,address,token_hash,host_asset_id) VALUES
 ('work-node','main','work-host','192.0.2.63','work-hash',$1),
 ('peer','main','peer-host','192.0.2.64','peer-hash','')`, asset.ID); err != nil {
		t.Fatal(err)
	}
	return s, h, admin, asset.ID
}

func queueWork(t *testing.T, tx *sql.Tx) string {
	t.Helper()
	targets, err := exec.ResolveTargetsTx(t.Context(), tx, "main", []exec.Target{{HostName: "work-host"}})
	if err != nil {
		t.Fatal(err)
	}
	n := targets[0]
	id, err := ops.QueueNodeCheckTx(t.Context(), tx, ops.NodeCheck{
		Name: "在途检查", Actor: "initial-admin", Origin: "inspect/" + uid(), Deadline: time.Minute,
		NodeID: n.NodeID, HostName: n.HostName, Address: "192.0.2.63", KeyHash: n.CredentialHash,
		Work: agentproto.OperationWork{Timeout: 60},
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestNodeProvisionDeadlinePostgres(t *testing.T) {
	s, h, admin, _ := nodeWorkFixture(t)
	const path = workNode + "/provision"
	submit := func(status string) string {
		t.Helper()
		var out struct{ ID, Status string }
		identityRequest(t, h, "POST", path, map[string]string{"action": "uninstall"}, admin, 202, &out)
		if out.ID == "" || out.Status != status {
			t.Errorf("submit got %v want status %s", out, status)
		}
		return out.ID
	}
	check := func(id, status string, end *time.Time) {
		t.Helper()
		var detail struct{ Status string }
		identityRequest(t, h, "GET", path+"/"+id, nil, admin, 200, &detail)
		if detail.Status != status {
			t.Errorf("detail status=%q want %q", detail.Status, status)
		}
		var history enroll.NodeAgentMaintenance
		identityRequest(t, h, "GET", path, nil, admin, 200, &history)
		if history.Candidates == nil {
			t.Fatal("missing candidate list")
		}
		for _, v := range history.Items {
			if v.ID == id {
				if v.Status != status || (end == nil) != (v.FinishedAt == nil) || (end != nil && !end.Equal(*v.FinishedAt)) {
					t.Fatalf("history status=%s finished=%v want %s %v", v.Status, v.FinishedAt, status, end)
				}
				return
			}
		}
		t.Fatal("missing maintenance history")
	}
	id := submit("queued")
	check(id, "queued", nil)
	for _, stmt := range []string{
		`UPDATE node_agent_installs SET created_at=now()-interval '16 minutes' WHERE id=$1 RETURNING created_at+interval '15 minutes'`,
		`UPDATE node_agent_installs SET status='leased',lease_until=now()-interval '30 seconds' WHERE id=$1 RETURNING lease_until`,
	} {
		var end time.Time
		if err := s.DB.QueryRow(stmt, id).Scan(&end); err != nil {
			t.Fatal(err)
		}
		check(id, "expired", &end)
		next := submit("queued")
		if next == id {
			t.Fatal("an expired request was reused")
		}
		check(id, "expired", &end)
		check(next, "queued", nil)
		id = next
		if _, err := s.DB.Exec(`UPDATE node_agent_installs SET status='leased',lease_until=now()+interval '1 minute' WHERE id=$1`, id); err != nil {
			t.Fatal(err)
		}
		check(id, "leased", nil)
		if submit("leased") != id {
			t.Fatal("repeated request lost the active lease")
		}
	}
}

func TestNodeProvisionConflictingVersionsPostgres(t *testing.T) {
	s, h, admin, _ := nodeWorkFixture(t)
	if _, err := s.DB.Exec(`INSERT INTO node_agent_candidates(node_id,environment_id,token_hash,version,digest)
 SELECT 'work-node','main','work-hash',v,repeat('a',64) FROM unnest(ARRAY['1.0','2.0']) v`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		version string
		want    int
	}{{"1.0", 202}, {"1.0", 202}, {"2.0", 409}} {
		identityRequest(t, h, "POST", workNode+"/provision", map[string]string{"action": "upgrade", "version": tc.version}, admin, tc.want, nil)
	}
}

func TestNodeWorkBlocksOfflineAndRetirementPostgres(t *testing.T) {
	s, h, admin, asset := nodeWorkFixture(t)
	env := mainEnvDB(t, s)
	run := func(query string) {
		t.Helper()
		if _, err := s.DB.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	blocked := func(kind string) {
		t.Helper()
		response := identityRequest(t, h, "POST", workNode+"/offline", nil, admin, 409, nil)
		if !strings.Contains(response.Body.String(), kind) {
			t.Fatalf("expected %s in conflict: %s", kind, response.Body)
		}
		identityRequest(t, h, "POST", workHosts+"/batch-lifecycle", map[string]any{"hosts": []host.HostRevision{{ID: asset, Revision: 1}}, "status": "retired"}, admin, 409, nil)
		identityRequest(t, h, "POST", workHosts+"/batch-delete", map[string]any{"hosts": []host.HostRevision{{ID: asset, Revision: 1}}}, admin, 409, nil)
	}
	// An offline node can no longer claim work. Expired queues must not lock it forever.
	run(`INSERT INTO node_service_operations(id,environment_id,node_id,application,target_name,target_address,target_token_hash,actor,action,status)
 VALUES ('service','main','work-node','test','work-host','192.0.2.63','work-hash','initial-admin','status','queued')`)
	blocked("服务操作")
	run(`UPDATE node_service_operations SET status='leased',lease_until=now()+interval '1 minute' WHERE id='service'`)
	blocked("服务操作")
	run(`UPDATE node_service_operations SET lease_until=now()-interval '1 second' WHERE id='service';
 INSERT INTO node_agent_installs(id,node_id,environment_id,actor,node_name,node_address,node_token_hash,action,status)
 VALUES ('install','work-node','main','initial-admin','work-host','192.0.2.63','work-hash','uninstall','queued')`)
	blocked("节点维护")
	run(`UPDATE node_agent_installs SET created_at=now()-interval '16 minutes' WHERE id='install';
 INSERT INTO node_peer_probes(id,environment_id,actor,source_node,source_token_hash,source_address,target_node,target_address,target_port,status)
 VALUES ('probe','main','initial-admin','peer','peer-hash','192.0.2.64','work-node','192.0.2.63',443,'queued')`)
	blocked("节点互通检查")
	identityRequest(t, h, "POST", "/api/v1/environments/main/nodes/peer/offline", nil, admin, 409, nil)
	run(`UPDATE node_peer_probes SET status='expired' WHERE id='probe'`)
	tx, err := env.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	id := queueWork(t, tx)
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	blocked("运维作业")
	for _, status := range []string{"running", "success"} {
		if _, err = env.Exec("UPDATE ops_job_targets SET status=$1 WHERE id=$2", status, id); err != nil {
			t.Fatal(err)
		}
		if status == "running" {
			blocked("运维作业")
		}
	}
	identityRequest(t, h, "POST", "/api/v1/environments/main/nodes/missing/offline", nil, admin, 404, nil)
	identityRequest(t, h, "POST", workNode+"/offline", nil, admin, 200, nil)
	identityRequest(t, h, "POST", workHosts+"/batch-lifecycle", map[string]any{"hosts": []host.HostRevision{{ID: asset, Revision: 1}}, "status": "retired"}, admin, 200, nil)
}

// A dispatch holds a shared node lock until the target is committed. The other
// transaction must check the queue after waiting for this lock.
func TestNodeWorkConcurrentDispatchPostgres(t *testing.T) {
	for _, action := range []string{"offline", "retire"} {
		t.Run(action, func(t *testing.T) {
			s, h, admin, asset := nodeWorkFixture(t)
			tx, err := mainEnvDB(t, s).BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			var pid int
			if err = tx.QueryRow("SELECT pg_backend_pid()").Scan(&pid); err != nil {
				t.Fatal(err)
			}
			queueWork(t, tx)
			req := httptest.NewRequest(http.MethodPost, workNode+"/offline", nil)
			if action == "retire" {
				req = httptest.NewRequest(http.MethodPost, workHosts+"/batch-lifecycle", strings.NewReader(`{"hosts":[{"id":"`+asset+`","revision":1}],"status":"retired"}`))
				req.Header.Set("Content-Type", "application/json")
			}
			req.AddCookie(admin)
			w := httptest.NewRecorder()
			done := make(chan struct{})
			go func() { defer close(done); h.ServeHTTP(w, req) }()
			deadline := time.Now().Add(4 * time.Second)
			for {
				var waiting bool
				if err = s.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid)))`, pid).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting {
					break
				}
				select {
				case <-done:
					t.Fatalf("did not wait for dispatch: HTTP %d %s", w.Code, w.Body.String())
				default:
				}
				if time.Now().After(deadline) {
					t.Fatal("timed out waiting for the node lock")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if err = tx.Commit(); err != nil {
				t.Fatal(err)
			}
			<-done
			if w.Code != 409 {
				t.Fatalf("dispatch committed first: got HTTP %d %s", w.Code, w.Body.String())
			}
		})
	}
}
