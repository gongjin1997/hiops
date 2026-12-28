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

func queueWork(t *testing.T, tx *sql.Tx, app string) string {
	t.Helper()
	targets, err := exec.ResolveTargetsTx(t.Context(), tx, "main", []exec.Target{{HostName: "work-host"}})
	if err != nil {
		t.Fatal(err)
	}
	n := targets[0]
	id, err := ops.QueueNodeCheckTx(t.Context(), tx, ops.NodeCheck{
		App: app, Name: "在途检查", Actor: "initial-admin", Origin: "inspect/" + uid(), Deadline: time.Minute,
		NodeID: n.NodeID, HostName: n.HostName, Address: "192.0.2.63", KeyHash: n.CredentialHash,
		Work: agentproto.OperationWork{Timeout: 60},
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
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
	id := queueWork(t, tx, s.EnvironmentID())
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	blocked("运维作业")
	for _, status := range []string{"running", "success"} {
		if _, err = env.Exec("UPDATE ops_basic_targets SET status=$1 WHERE id=$2", status, id); err != nil {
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
			queueWork(t, tx, s.EnvironmentID())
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
