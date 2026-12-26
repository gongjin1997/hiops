package observe_test

import (
	"strings"
	"testing"

	"hiops/internal/testkit/sampleproduct"
)

func TestNodeMaintenanceIncidentEpisodesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env, db := u01CreateEnv(t, h, "maintenance-notices")
	ctx := t.Context()
	svc := h.Server.ObserveService()
	u01Exec(t, h.DB, `INSERT INTO node_agents(id,project_id,name,address,environment,token_hash,last_seen,host_asset_id)
 SELECT n,$1,n,CASE WHEN n='legacy' THEN '192.0.2.12' ELSE '192.0.2.11' END,'staging','test-'||n,now()-interval '1 hour',
 CASE WHEN n IN ('first','second') THEN 'asset' ELSE '' END FROM unnest(ARRAY['first','second','linked','legacy','same-name','new']) n`, env)
	u01Exec(t, h.DB, `INSERT INTO node_agents(id,project_id,name,address,environment,token_hash,last_seen,host_asset_id)
 VALUES ('unrelated',$1,'foreign','192.0.2.11','staging','test-unrelated',now()-interval '1 hour','asset')`, h.EnvID)
	u01Exec(t, db, `INSERT INTO cmdb_instances(kind,id,payload) VALUES
 ('cmdb_host_t','asset','{"id":"asset","host_name":"host","lifecycle_status":"active"}'),
 ('cmdb_host_t','direct','{"id":"direct","go_node_id":"linked","lifecycle_status":"maintenance"}'),
 ('cmdb_host_t','older','{"id":"older","host_name":"LEGACY","host_innerip":"192.0.2.12","lifecycle_status":"maintenance"}'),
 ('cmdb_host_t','different','{"id":"different","host_name":"same-name","host_innerip":"192.0.2.99","lifecycle_status":"maintenance"}'),
 ('cmdb_host_t','replacement','{"id":"replacement","go_node_id":"old","host_name":"new","host_innerip":"192.0.2.11","lifecycle_status":"maintenance"}')`)
	u01Exec(t, h.DB, `INSERT INTO observe_api_minute_stats(project_id,minute,route,calls,client_errors,server_errors,elapsed_us,max_us)
 VALUES ($1,now(),'fixture',5,0,3,12,4)`, env)
	syncEnv := func(env string) {
		t.Helper()
		if err := svc.SyncIncidents(ctx, env); err != nil {
			t.Fatal(err)
		}
	}
	check := func(env, id string, total, active int) {
		t.Helper()
		var found, open int
		if err := h.DB.QueryRow(`SELECT count(*),count(*) FILTER(WHERE source_resolved_at IS NULL) FROM observe_incidents
 WHERE project_id=$1 AND kind='node' AND source_id=$2`, env, id).Scan(&found, &open); err != nil || found != total || open != active {
			t.Errorf("node %s: episodes=%d active=%d want %d/%d: %v", id, found, open, total, active, err)
		}
	}
	syncEnv(env)
	syncEnv(h.EnvID)
	check(h.EnvID, "unrelated", 1, 1)
	for _, id := range []string{"first", "second", "same-name", "new"} {
		check(env, id, 1, 1)
	}
	for _, id := range []string{"linked", "legacy"} {
		check(env, id, 0, 0)
	}
	u01Exec(t, db, `UPDATE cmdb_instances SET payload=payload||'{"lifecycle_status":"maintenance"}'::jsonb WHERE id='asset'`)
	syncEnv(env)
	syncEnv(env)
	for _, id := range []string{"first", "second"} {
		check(env, id, 1, 0)
	}
	var reason string
	if err := h.DB.QueryRow(`SELECT h.reason FROM observe_incident_histories h JOIN observe_incidents i ON i.id=h.incident
 WHERE i.project_id=$1 AND i.kind='node' AND i.source_id='first' AND h.action='resolve'`, env).Scan(&reason); err != nil || !strings.Contains(reason, "维护") {
		t.Errorf("must explain suppression without claiming recovery: %q %v", reason, err)
	}
	var count int
	if err := h.DB.QueryRow(`SELECT count(*) FROM observe_incidents WHERE project_id=$1 AND kind='api' AND source_resolved_at IS NULL`, env).Scan(&count); err != nil || count != 1 {
		t.Errorf("other incident changed: %d %v", count, err)
	}
	u01Exec(t, h.DB, `UPDATE node_agents SET last_seen=now() WHERE id='second'`)
	u01Exec(t, db, `UPDATE cmdb_instances SET payload=payload||'{"lifecycle_status":"active"}'::jsonb`)
	syncEnv(env)
	syncEnv(env)
	check(env, "first", 2, 1)
	check(env, "second", 1, 0)
	check(env, "linked", 1, 1)
	check(env, "legacy", 1, 1)
}
