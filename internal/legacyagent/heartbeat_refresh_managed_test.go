package legacyagent

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHeartbeatDiscoveryPreservesManagedDirectoryPostgres(t *testing.T) {
	db := heartbeatTestDB(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`
CREATE TABLE nodes(id text PRIMARY KEY,project_id text,name text,address text,environment text,token_hash text);
CREATE TABLE relay_node_role_active(project_id text,role text,app_id text,directory_id integer,stopped_at timestamptz);
CREATE TABLE relay_node_agent_installs(id text PRIMARY KEY,node_id text,project_id text,role text,status text,action text,
 node_token_hash text,node_name text,node_address text,node_environment text,finished_at timestamptz,lease_until timestamptz,
 role_config jsonb,lifecycle_binding jsonb);
CREATE TABLE relay_node_agent_boot_observations(node_id text,project_id text,token_hash text,role text,digest text,observed_at timestamptz,nonce_hash text);
CREATE TABLE relay_node_agent_candidates(node_id text,project_id text,token_hash text,role text,digest text);

INSERT INTO ap_router_t(id,app_id,host_name,host_ip,parent_id,state,version) VALUES
 (70,'mixed','legacy-old-root','192.0.2.70',-1,0,'old-root'),
 (71,'mixed','legacy-new-root','192.0.2.71',-1,0,'old-root'),
 (40,'mixed','router-missing','192.0.2.40',70,0,'native-version'),
 (41,'mixed','router-stopped','192.0.2.41',70,1,'native-version'),
 (42,'mixed','router-pending','192.0.2.42',70,1,'pending-version'),
 (43,'mixed','router-legacy-missing','192.0.2.43',70,0,'legacy-version'),
 (44,'mixed','router-legacy','192.0.2.44',70,1,'legacy-version'),
 (45,'mixed','same-node-router','192.0.2.45',70,1,'legacy-version'),
 (46,'foreign','foreign-router','192.0.2.46',70,0,'other-app-version');
INSERT INTO ap_master_t(id,app_id,router_id,host_ip) VALUES
 (80,'mixed',70,'192.0.2.80'),(81,'mixed',71,'192.0.2.81');
INSERT INTO ap_agent_t(id,app_id,host_name,host_ip,master_id,router_id,state,version) VALUES
 (40,'mixed','agent-missing','192.0.2.45','80','70',0,'native-version'),
 (41,'mixed','agent-stopped','192.0.2.51','80','70',1,'native-version'),
 (42,'mixed','agent-pending','192.0.2.52','80','70',1,'pending-version'),
 (43,'mixed','agent-legacy-missing','192.0.2.53','80','70',0,'legacy-version'),
 (44,'mixed','agent-legacy','192.0.2.54','80','70',1,'legacy-version'),
 (45,'mixed','agent-bootstrap','192.0.2.55','80','70',1,'boot-version'),
 (46,'mixed','agent-other-role','192.0.2.56','80','70',1,'legacy-version'),
 (47,'mixed','agent-uninstalled','192.0.2.57','80','70',1,'uninstall-version'),
 (48,'mixed','agent-legacy-credential','192.0.2.58','80','70',1,'legacy-version'),
 (49,'foreign','foreign-agent','192.0.2.59','80','70',0,'other-app-version');
INSERT INTO nodes VALUES
 ('node-40','managed','agent-missing','192.0.2.45','staging','current'),
 ('node-41','managed','agent-stopped','192.0.2.51','staging','current'),
 ('node-45','managed','agent-bootstrap','192.0.2.55','staging','current'),
 ('node-46','managed','agent-other-role','192.0.2.56','staging','current'),
 ('node-47','managed','agent-uninstalled','192.0.2.57','staging','current'),
 ('node-48','managed','agent-legacy-credential','192.0.2.58','staging','current');
INSERT INTO relay_node_role_active VALUES
 ('managed','router','mixed',40,NULL),('managed','router','mixed',41,now()),
 ('managed','agent','mixed',44,NULL),('other-project','router','mixed',44,NULL),('managed','router','other-app',44,NULL),
 ('managed','router','mixed',46,NULL);
INSERT INTO relay_node_agent_installs VALUES
 ('agent-active','node-40','managed','agent','succeeded','install','current','agent-missing','192.0.2.45','staging',now()-interval '1h',NULL,NULL,NULL),
 ('agent-stopped','node-41','managed','agent','succeeded','stop','current','agent-stopped','192.0.2.51','staging',now(),NULL,NULL,'{"application":"mixed","directoryId":41}'),
 ('router-queued','unused','managed','router','queued','start','current','','','staging',NULL,NULL,NULL,'{"application":"mixed","directoryId":42}'),
 ('agent-unknown','unused','managed','agent','unknown','start','current','','','staging',NULL,now()+interval '1h',NULL,'{"application":"mixed","directoryId":42}'),
 ('router-scope-mismatch','unused','managed','router','leased','start','current','','','staging',NULL,NULL,NULL,'{"application":"other-app","directoryId":44}'),
 ('another-role','node-46','managed','router','succeeded','install','current','agent-other-role','192.0.2.56','staging',now(),NULL,NULL,NULL),
 ('before-uninstall','node-47','managed','agent','succeeded','install','current','agent-uninstalled','192.0.2.57','staging',now()-interval '1h',NULL,NULL,NULL),
 ('explicit-uninstall','node-47','managed','agent','succeeded','uninstall','current','agent-uninstalled','192.0.2.57','staging',now(),NULL,NULL,NULL),
 ('wrong-credential','node-48','managed','agent','succeeded','install','expired','agent-legacy-credential','192.0.2.58','staging',now(),NULL,NULL,NULL);
INSERT INTO relay_node_agent_candidates VALUES
 ('node-45','managed','current','agent','good'),('node-47','managed','current','agent','old');
INSERT INTO relay_node_agent_boot_observations VALUES
 ('node-45','managed','current','agent','good',now(),'nonce-1'),
 ('node-47','managed','current','agent','old',now()-interval '1h','nonce-2');
`)
	ctx := t.Context()
	locks := 0
	s := Service{db: db, scanLock: func(ctx context.Context, tx *sql.Tx, project string) error {
		if project != "managed" {
			t.Fatalf("unexpected protected refresh project: %s", project)
		}
		locks++
		_, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", "liveops:release:project:"+project)
		return err
	}}
	version := "old-runtime-version"
	observation := func(name, address string, chain ...string) heartbeatHost {
		return heartbeatHost{Name: name, IP: address, Version: &version, RouterChain: chain}
	}
	refresh := func(kind string, tab table, hosts ...heartbeatHost) {
		t.Helper()
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/refresh", nil)
		r.SetPathValue("project", "managed")
		r.Header.Set("ops-appid", "mixed")
		r.Header.Set("userid", "fixture")
		receipt, err := s.claimHeartbeatRefresh(r, kind)
		if err != nil || receipt == 0 {
			t.Fatalf("heartbeat claim: %d %v", receipt, err)
		}
		data := map[string]heartbeatHost{}
		for _, host := range hosts {
			data[host.Name] = host
		}
		if _, err := s.applyHeartbeatSnapshot(r, tab, kind, receipt, data); err != nil {
			t.Fatal(err)
		}
	}
	knownRoot := []heartbeatHost{
		observation("legacy-old-root", "192.0.2.70", "192.0.2.70:4500"),
		observation("legacy-new-root", "192.0.2.71", "192.0.2.71:4501"),
	}
	refresh("router", routers, append(knownRoot,
		observation("router-stopped", "192.0.2.41", "192.0.2.71:4501", "192.0.2.41:4502"),
		observation("router-pending", "192.0.2.42", "192.0.2.71:4501", "192.0.2.42:4502"),
		observation("router-legacy", "192.0.2.44", "192.0.2.71:4501", "192.0.2.44:4502"),
		observation("same-node-router", "192.0.2.45", "192.0.2.71:4501", "192.0.2.45:4502"),
		observation("native-router-alias", "192.0.2.41", "192.0.2.71:4501", "192.0.2.41:4502"),
	)...)
	assertHeartbeatCount(t, db, 2, `SELECT count(*) FROM ap_router_t WHERE app_id='mixed' AND id IN (40,41)
 AND state=CASE id WHEN 40 THEN 0 ELSE 1 END AND version='native-version' AND parent_id=70`)
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_router_t WHERE id=42 AND state=1 AND version='pending-version' AND parent_id=70`)
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_router_t WHERE id=43 AND state=1 AND version='legacy-version'`)
	assertHeartbeatCount(t, db, 2, `SELECT count(*) FROM ap_router_t WHERE id IN (44,45) AND state=0 AND version=$1 AND parent_id=71`, version)
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_router_t WHERE id=46 AND state=0 AND version='other-app-version'`)
	assertHeartbeatCount(t, db, 0, `SELECT count(*) FROM ap_router_t WHERE host_name='native-router-alias'`)

	refresh("agent", agentTable,
		observation("agent-stopped", "192.0.2.51", "192.0.2.81:4500"),
		observation("agent-pending", "192.0.2.52", "192.0.2.81:4500"),
		observation("agent-legacy", "192.0.2.54", "192.0.2.81:4500"),
		observation("agent-bootstrap", "192.0.2.55", "192.0.2.81:4500"),
		observation("agent-other-role", "192.0.2.56", "192.0.2.81:4500"),
		observation("agent-uninstalled", "192.0.2.57", "192.0.2.81:4500"),
		observation("agent-legacy-credential", "192.0.2.58", "192.0.2.81:4500"),
		observation("native-agent-alias", "192.0.2.51", "192.0.2.81:4500"),
	)
	assertHeartbeatCount(t, db, 2, `SELECT count(*) FROM ap_agent_t WHERE app_id='mixed' AND id IN (40,41)
 AND state=CASE id WHEN 40 THEN 0 ELSE 1 END AND version='native-version' AND master_id='80' AND router_id='70'`)
	assertHeartbeatCount(t, db, 2, `SELECT count(*) FROM ap_agent_t WHERE id IN (42,45) AND state=1
 AND version=CASE id WHEN 42 THEN 'pending-version' ELSE 'boot-version' END AND master_id='80' AND router_id='70'`)
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_agent_t WHERE id=43 AND state=1 AND version='legacy-version'`)
	assertHeartbeatCount(t, db, 4, `SELECT count(*) FROM ap_agent_t WHERE id IN (44,46,47,48) AND state=0 AND version=$1 AND master_id='81' AND router_id='71'`, version)
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_agent_t WHERE id=49 AND state=0 AND version='other-app-version'`)
	assertHeartbeatCount(t, db, 0, `SELECT count(*) FROM ap_agent_t WHERE host_name='native-agent-alias'`)

	// Successful Router uninstall removes the active record. Its old history
	// no longer reserves the directory against a subsequent site observation.
	exec(`DELETE FROM relay_node_role_active WHERE project_id='managed' AND role='router' AND app_id='mixed' AND directory_id=41`)
	refresh("router", routers, append(knownRoot,
		observation("router-stopped", "192.0.2.41", "192.0.2.71:4501", "192.0.2.41:4502"),
	)...)
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_router_t WHERE id=41 AND state=0 AND version=$1 AND parent_id=71`, version)
	if locks != 3 {
		t.Fatalf("expected native project lock in each snapshot apply, got %d", locks)
	}
}
