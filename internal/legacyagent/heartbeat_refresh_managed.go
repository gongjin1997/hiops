package legacyagent

import (
	"context"
	"database/sql"
	"strings"
)

type heartbeatManagedRows struct {
	ids       map[int]bool
	addresses map[string]bool
	names     map[string]bool
}

const sameHeartbeatAgent = `q.node_id=n.id AND q.project_id=n.project_id AND q.role='agent'
 AND q.node_environment=n.environment AND q.node_name=n.name AND q.node_address=n.address`

// Only the local role's own evidence protects a row. A registered node may
// host multiple roles, and a completed uninstall leaves its directory eligible
// for the legacy discovery rules again.
func readHeartbeatManagedRows(ctx context.Context, tx *sql.Tx, project, scope, kind string, target table) (heartbeatManagedRows, error) {
	const bound = `((q.lifecycle_binding->>'application'=d.app_id AND q.lifecycle_binding->>'directoryId'=d.id::text)
 OR (q.role_config->>'application'=d.app_id AND q.role_config->>'directoryId'=d.id::text))`
	const sameAgent = sameHeartbeatAgent + ` AND q.node_token_hash=n.token_hash`
	predicate := `EXISTS(SELECT 1 FROM relay_node_agent_installs q WHERE q.project_id=$2 AND q.role=$3 AND ` +
		bound + ` AND ` + pendingHeartbeatJob + `)`
	if kind == "router" {
		predicate += ` OR EXISTS(SELECT 1 FROM relay_node_role_active a
 WHERE a.project_id=$2 AND a.app_id=d.app_id AND a.role=$3 AND a.directory_id=d.id)`
	} else {
		predicate += ` OR EXISTS(SELECT 1 FROM nodes n
 LEFT JOIN LATERAL (
 SELECT q.action FROM relay_node_agent_installs q WHERE ` + sameAgent + `
 AND q.status IN ('succeeded','rolled_back')
 AND (q.action IN ('install','upgrade','uninstall') OR (q.action IN ('start','stop') AND ` + bound + `))
 ORDER BY q.finished_at DESC NULLS LAST,q.id DESC LIMIT 1
 ) latest ON true
 WHERE n.project_id=$2 AND n.name=d.host_name AND n.address=d.host_ip AND n.address<>''
 AND (EXISTS(SELECT 1 FROM relay_node_agent_installs q WHERE ` + sameAgent + `
 AND q.action IN ('install','upgrade','uninstall') AND ` + pendingHeartbeatJob + `)
 OR latest.action<>'uninstall'
 OR (latest.action IS NULL AND (EXISTS(
 SELECT 1 FROM relay_node_agent_boot_observations b
 JOIN relay_node_agent_candidates c ON c.project_id=b.project_id AND c.node_id=b.node_id
  AND c.token_hash=b.token_hash AND c.role=b.role AND c.digest=b.digest
 WHERE b.project_id=n.project_id AND b.node_id=n.id AND b.token_hash=n.token_hash AND b.role='agent'
 AND NOT EXISTS(SELECT 1 FROM relay_node_agent_boot_observations newer
  WHERE newer.node_id=b.node_id AND newer.project_id=b.project_id AND newer.token_hash=b.token_hash
  AND newer.role=b.role AND (newer.observed_at,newer.nonce_hash)>(b.observed_at,b.nonce_hash))
 ) OR (SELECT q.action='stop' FROM relay_node_agent_installs q WHERE ` + sameHeartbeatAgent + `
 AND q.status IN ('succeeded','rolled_back')
 AND (q.action IN ('install','upgrade','uninstall') OR (q.action IN ('start','stop') AND ` + bound + `))
 ORDER BY q.finished_at DESC NULLS LAST,q.id DESC LIMIT 1)))))`
	}
	rows, err := tx.QueryContext(ctx, "SELECT d.id,coalesce(d.host_ip,'') FROM "+target.name+
		" d WHERE d.app_id=$1 AND ("+predicate+")", scope, project, kind)
	out := heartbeatManagedRows{ids: map[int]bool{}, addresses: map[string]bool{}}
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int
		var address string
		if err := rows.Scan(&id, &address); err != nil {
			return out, err
		}
		out.ids[id] = true
		if address != "" {
			out.addresses[address] = true
		}
	}
	return out, rows.Err()
}

// A local authorization can predate its directory row. Reserve the identity
// as soon as a bound role or explicitly assigned Agent is known in this app.
func (h *heartbeatManagedRows) reserveManagedHosts(ctx context.Context, tx *sql.Tx, project, scope, kind string) error {
	query := `SELECT n.name,n.address,a.directory_id FROM relay_node_role_active a JOIN nodes n
 ON n.project_id=a.project_id AND n.id=a.node_id AND n.address=a.config->>'address'
 WHERE a.project_id=$1 AND a.app_id=$2 AND a.role='router'`
	if kind == "agent" {
		query = `SELECT n.name,n.address,d.id FROM nodes n LEFT JOIN ap_agent_t d
 ON d.app_id=$2 AND d.host_name=n.name AND d.host_ip=n.address
 WHERE n.project_id=$1 AND n.address<>'' AND (
 EXISTS(SELECT 1 FROM relay_node_agent_topology t WHERE t.project_id=n.project_id AND t.app_id=$2 AND t.node_id=n.id
 AND t.node_name=n.name AND t.node_address=n.address AND t.node_environment=n.environment)
 OR EXISTS(SELECT 1 FROM relay_node_agent_installs q WHERE ` + sameHeartbeatAgent + ` AND q.node_token_hash=n.token_hash
 AND (q.action NOT IN ('start','stop') OR q.lifecycle_binding->>'application'=$2) AND ` + pendingHeartbeatJob + `)
 OR (d.id IS NULL AND coalesce((SELECT q.action<>'uninstall' AND (q.node_token_hash=n.token_hash OR q.action='stop')
 FROM relay_node_agent_installs q WHERE ` + sameHeartbeatAgent + ` AND q.status IN ('succeeded','rolled_back')
 AND (q.action NOT IN ('start','stop') OR q.lifecycle_binding->>'application'=$2)
 ORDER BY q.finished_at DESC NULLS LAST,q.id DESC LIMIT 1),
 EXISTS(SELECT 1 FROM relay_node_agent_boot_observations b JOIN relay_node_agent_candidates c ON c.project_id=b.project_id AND c.node_id=b.node_id
  AND c.token_hash=b.token_hash AND c.role=b.role AND c.digest=b.digest
  WHERE b.project_id=n.project_id AND b.node_id=n.id AND b.role='agent' AND b.token_hash=n.token_hash AND ` + latestDirectoryRoleBoot("b") + `))))`
	}
	rows, err := tx.QueryContext(ctx, query, project, scope)
	if err != nil {
		return err
	}
	defer rows.Close()
	h.names = map[string]bool{}
	for rows.Next() {
		var name, address string
		var id sql.NullInt32
		if err := rows.Scan(&name, &address, &id); err != nil {
			return err
		}
		if id.Valid {
			h.ids[int(id.Int32)] = true
		}
		h.names[strings.ToLower(name)] = true
		h.addresses[address] = true
	}
	return rows.Err()
}
