package legacyagent

import (
	"context"
	"database/sql"

	"github.com/lib/pq"

	"liveops/internal/noderoleevidence"
)

// Provision receipts are bound to the current node credential and directory.
// A stale or mismatched receipt can only contribute an offline observation.
func observedRoleDirectory(table string) string {
	return roleDirectoryObservations(table, false)
}

func roleDirectoryObservations(table string, exactDirectory bool) string {
	directory := ""
	parent := ""
	filter := ""
	if exactDirectory {
		filter = " AND d.id=ANY($4)"
		directory = ` AND q.role_config=a.config
 AND a.config->>'application'=d.app_id AND a.config->>'directoryId'=d.id::text`
		if table == masters.name {
			directory += ` AND (a.config->>'parentId')::integer=coalesce(d.router_id,0)
 AND a.config->'ports'=jsonb_build_array(d.pub_port,d.rep_port)`
		} else {
			directory += ` AND (a.config->>'parentId')::integer=coalesce(d.parent_id,-1)
 AND a.config->'ports'=CASE WHEN coalesce(d.http_port,0)=0 THEN jsonb_build_array(d.tcp_port)
 ELSE jsonb_build_array(d.tcp_port,d.http_port) END`
		}
		parent = ` AND EXISTS(SELECT 1 FROM ap_router_t pd JOIN nodes pn
 ON pn.id=p.node_id AND pn.project_id=p.project_id AND pn.name=pd.host_name AND pn.address=pd.host_ip
 WHERE pd.app_id=a.app_id AND pd.id=p.directory_id AND
 (CASE WHEN strpos(pn.address,':')>0 THEN '['||pn.address||']' ELSE pn.address END)||':'||pd.tcp_port::text=p.endpoint)
 AND NOT EXISTS(SELECT 1 FROM relay_node_agent_boot_observations newer
 WHERE newer.project_id=p.project_id AND newer.node_id=p.node_id AND newer.role='router' AND newer.observed_at>p.boot_at)
 AND NOT EXISTS(SELECT 1 FROM relay_node_agent_installs parent_job
 WHERE parent_job.project_id=p.project_id AND parent_job.node_id=p.node_id AND parent_job.role='router'
 AND (parent_job.status IN ('queued','leased') OR (parent_job.status='unknown' AND parent_job.lease_until>=statement_timestamp()))
 AND ((parent_job.lifecycle_binding->>'application'=p.app_id AND parent_job.lifecycle_binding->>'directoryId'=p.directory_id::text)
 OR (parent_job.role_config->>'application'=p.app_id AND parent_job.role_config->>'directoryId'=p.directory_id::text)))`
	}
	return `SELECT d.id, CASE WHEN evidence.valid THEN 0 ELSE 1 END,
 CASE WHEN evidence.valid THEN a.version ELSE '' END,
 CASE WHEN evidence.valid THEN (a.config->>'parentId')::integer END
 FROM ` + table + ` d JOIN nodes n ON n.project_id=$2 AND n.name=d.host_name AND n.address=d.host_ip
 LEFT JOIN relay_node_role_active a ON a.project_id=$2 AND a.app_id=$1 AND a.directory_id=d.id AND a.node_id=n.id AND a.role=$3
 CROSS JOIN LATERAL (SELECT (
 n.disabled_at IS NULL AND a.stopped_at IS NULL AND a.observed_at>=statement_timestamp()-interval '2 minutes'
 AND EXISTS(SELECT 1 FROM relay_node_agent_boot_observations b WHERE b.node_id=n.id AND b.project_id=n.project_id
 AND b.role=a.role AND b.digest=a.digest AND b.token_hash=n.token_hash
 AND a.observed_at>=b.observed_at AND ` + latestDirectoryRoleBoot("b") + `)
 AND a.config->>'address'=n.address
 AND EXISTS(SELECT 1 FROM relay_node_agent_installs q WHERE q.project_id=a.project_id AND q.node_id=a.node_id
 AND q.role=a.role AND q.action IN ('install','upgrade') AND q.digest=a.digest AND q.status='succeeded' AND q.node_environment=n.environment AND q.node_address=n.address AND q.node_name=n.name` + directory + `)
 AND (((a.config->>'parentId')::integer<1 AND a.role='router') OR EXISTS(
 SELECT 1 FROM relay_node_role_events e
 JOIN relay_node_agent_boot_observations child_boot ON child_boot.node_id=e.child_node AND child_boot.nonce_hash=e.child_nonce
 JOIN (` + noderoleevidence.CurrentRouter + `) p ON p.project_id=e.project_id AND p.app_id=a.app_id
 AND p.node_id=e.parent_node AND p.directory_id=e.parent_directory AND p.endpoint=a.config->>'parentAddress'
 WHERE e.project_id=a.project_id AND e.child_node=a.node_id AND e.child_role=a.role
 AND e.parent_directory=(a.config->>'parentId')::integer AND e.received_at>=statement_timestamp()-interval '2 minutes'
 AND e.received_at>=p.boot_at AND e.received_at>=child_boot.observed_at
 AND child_boot.role=a.role AND child_boot.digest=a.digest AND child_boot.token_hash=n.token_hash
 AND ` + latestDirectoryRoleBoot("child_boot") + parent + `))
 ) AS valid) evidence WHERE d.app_id=$1` + filter + ` ORDER BY d.id,n.id LIMIT 10001 FOR SHARE OF n`
}

func observedAgentDirectory(table string) string {
	return `SELECT d.id,
 CASE WHEN n.disabled_at IS NULL AND n.last_seen>=statement_timestamp()-interval '2 minutes'
 AND COALESCE(latest.action NOT IN ('stop','uninstall'),true) THEN 0 ELSE 1 END, COALESCE(release.version,''), NULL::integer
 FROM ` + table + ` d JOIN nodes n ON n.project_id=$2
 AND (coalesce(d.host_name,'')='' OR n.name=d.host_name)
 AND (coalesce(d.host_ip,'')='' OR n.address=d.host_ip)
 AND (coalesce(d.host_name,'')<>'' OR coalesce(d.host_ip,'')<>'')
 LEFT JOIN LATERAL (
 SELECT q.action,q.observed_digest FROM relay_node_agent_installs q WHERE q.node_id=n.id AND q.project_id=n.project_id
 AND q.role='agent' AND q.status IN ('succeeded','rolled_back') AND q.node_token_hash=n.token_hash
 AND (q.action IN ('install','upgrade','uninstall') OR
 (q.action IN ('start','stop') AND q.lifecycle_binding->>'application'=d.app_id AND (q.lifecycle_binding->>'directoryId')::integer=d.id))
 AND q.node_environment=n.environment AND q.node_name=n.name AND q.node_address=n.address
 ORDER BY q.finished_at DESC NULLS LAST,q.id LIMIT 1) latest ON true
 LEFT JOIN LATERAL (
 SELECT q.version FROM relay_node_agent_installs q JOIN relay_node_agent_boot_observations b
 ON b.node_id=q.node_id AND b.project_id=q.project_id AND b.role=q.role AND b.digest=q.digest
 WHERE q.node_id=n.id AND q.project_id=n.project_id AND q.role='agent' AND q.status='succeeded'
 AND q.action IN ('install','upgrade') AND q.digest=latest.observed_digest AND q.node_token_hash=n.token_hash
 AND q.node_environment=n.environment AND q.node_name=n.name AND q.node_address=n.address
 AND b.token_hash=n.token_hash AND b.observed_at>=q.claimed_at
 ORDER BY q.finished_at DESC NULLS LAST,q.id LIMIT 1) release ON true
 WHERE d.app_id=$1 ORDER BY d.id,n.id LIMIT 10001 FOR SHARE OF n`
}

// A boot for a different digest also supersedes the previous process's proof.
func latestDirectoryRoleBoot(boot string) string {
	return `NOT EXISTS(SELECT 1 FROM relay_node_agent_boot_observations newer
 WHERE newer.node_id=` + boot + `.node_id AND newer.project_id=` + boot + `.project_id
 AND newer.role=` + boot + `.role AND (newer.observed_at,newer.nonce_hash)>(` + boot + `.observed_at,` + boot + `.nonce_hash))`
}

func scanLocalStates(ctx context.Context, tx *sql.Tx, scope scanScope, catalog scanCatalog, ids []int32) (map[int]int, error) {
	states := make(map[int]int, len(ids))
	if len(ids) == 0 {
		return states, nil
	}
	query := `SELECT d.id,CASE WHEN n.disabled_at IS NULL
 AND n.last_seen>=statement_timestamp()-interval '2 minutes' THEN 0 ELSE 1 END,
 ''::text,NULL::integer FROM ` + scope.table.name + ` d
 JOIN nodes n ON n.project_id=$2 AND n.name=d.host_name AND n.address=d.host_ip
 WHERE d.app_id=$1 AND $3<>'' AND d.id=ANY($4) FOR SHARE OF n`
	if scope.kind == "agent" && catalog.installs {
		query = scanAgentEvidence(scope.table.name)
	}
	if scope.kind != "agent" {
		if !catalog.roles {
			for _, id := range ids {
				states[int(id)] = 1
			}
			return states, nil
		}
		query = roleDirectoryObservations(scope.table.name, true)
	}
	rows, err := tx.QueryContext(ctx, query, scope.app, scope.project, scope.kind, pq.Array(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, state int
		var version string
		var parent sql.NullInt32
		if err := rows.Scan(&id, &state, &version, &parent); err != nil {
			return nil, err
		}
		states[id] = state
	}
	return states, rows.Err()
}

func scanAgentEvidence(table string) string {
	return `SELECT d.id, CASE WHEN n.disabled_at IS NULL AND n.last_seen>=statement_timestamp()-interval '2 minutes'
 AND (boot.observed_at IS NULL OR (n.last_seen>=boot.observed_at AND boot.token_hash=n.token_hash))
 AND (latest.action IS NULL OR (latest.action NOT IN ('stop','uninstall')
 AND boot.digest=latest.observed_digest AND boot.observed_at>=latest.claimed_at))
 THEN 0 ELSE 1 END, ''::text,NULL::integer
 FROM ` + table + ` d JOIN nodes n ON n.project_id=$2 AND n.name=d.host_name AND n.address=d.host_ip
 LEFT JOIN LATERAL (
 SELECT q.action,q.observed_digest,q.claimed_at FROM relay_node_agent_installs q
 WHERE q.node_id=n.id AND q.project_id=n.project_id AND q.role='agent'
 AND q.status IN ('succeeded','rolled_back')
 AND (q.action IN ('install','upgrade','uninstall') OR
 (q.action IN ('start','stop') AND q.lifecycle_binding->>'application'=d.app_id AND q.lifecycle_binding->>'directoryId'=d.id::text))
 AND q.node_environment=n.environment AND q.node_name=n.name AND q.node_address=n.address
 ORDER BY q.finished_at DESC NULLS LAST,q.id DESC LIMIT 1) latest ON true
 LEFT JOIN LATERAL (
 SELECT b.digest,b.token_hash,b.observed_at FROM relay_node_agent_boot_observations b
 WHERE b.node_id=n.id AND b.project_id=n.project_id AND b.role='agent'
 ORDER BY b.observed_at DESC,b.nonce_hash DESC LIMIT 1) boot ON true
 WHERE d.app_id=$1 AND $3='agent' AND d.id=ANY($4)
 ORDER BY d.id FOR SHARE OF n`
}
